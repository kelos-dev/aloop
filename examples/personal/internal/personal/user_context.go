package personal

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/kelos-dev/aloop"
)

const (
	contextLimit       = 5
	contextHistoryDays = 14
)

type googleContext struct {
	Account string   `json:"account"`
	Mail    []string `json:"recent_gmail,omitempty"`
	Docs    []string `json:"recent_google_docs,omitempty"`
	Events  []string `json:"google_calendar,omitempty"`
}

// MemoryScope keeps facts derived from a broader grant out of narrower sessions.
func (g *GoogleConnection) MemoryScope() string {
	if account := g.Current(); account != nil {
		return fmt.Sprintf("google:%s:drive=%t:calendar=%t", account.email, account.drive, account.calendar)
	}
	return "local"
}

type contextSource struct {
	name  string
	fetch func(context.Context, time.Time) ([]string, error)
	dest  *[]string
}

func (g *Google) contextSources(data *googleContext) []contextSource {
	sources := []contextSource{{"Gmail", g.recentMail, &data.Mail}}
	if g.drive {
		sources = append(sources, contextSource{"Google Docs", g.recentDocs, &data.Docs})
	}
	if g.calendar {
		sources = append(sources, contextSource{"Google Calendar", g.calendarContext, &data.Events})
	}
	return sources
}

// QueueInitialLearning wakes the worker for a newly connected or restored grant.
func (g *GoogleConnection) QueueInitialLearning(inbox *aloop.Inbox) error {
	account := g.Current()
	if account == nil {
		return nil
	}
	var names []string
	for _, source := range account.contextSources(&googleContext{}) {
		names = append(names, source.name)
	}
	return inbox.QueueInitialLearning(g.MemoryScope(), names)
}

// UserContext samples the current grant independently of signal delivery.
// A slow or unavailable source should not prevent a turn from proceeding.
func (g *GoogleConnection) UserContext(ctx context.Context) aloop.ContextSample {
	account := g.Current()
	if account == nil {
		return aloop.ContextSample{}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	data := googleContext{Account: account.email}
	sources := account.contextSources(&data)
	failed := make([]bool, len(sources))
	var group sync.WaitGroup
	for i, source := range sources {
		group.Go(func() {
			items, err := source.fetch(ctx, now)
			if err != nil && ctx.Err() != context.Canceled {
				failed[i] = true
				slog.Warn("User context lookup failed", "source", source.name, "error", err)
			}
			*source.dest = items
		})
	}
	group.Wait()
	if g.Current() != account {
		return aloop.ContextSample{}
	}
	var sample aloop.ContextSample
	for i, source := range sources {
		if failed[i] {
			sample.Unavailable = append(sample.Unavailable, source.name)
		}
	}
	if len(data.Mail)+len(data.Docs)+len(data.Events) > 0 {
		sample.Data = data
	}
	return sample
}

func (g *Google) recentMail(ctx context.Context, now time.Time) ([]string, error) {
	var page gmailPage
	query := url.Values{
		"labelIds": {"INBOX"}, "q": {"after:" + strconv.FormatInt(now.AddDate(0, 0, -contextHistoryDays).Unix(), 10)},
		"maxResults": {strconv.Itoa(contextLimit)}, "fields": {"messages/id"},
	}
	if err := g.gmailJSON(ctx, "messages", query, &page); err != nil {
		return nil, err
	}
	var summaries []string
	for _, msg := range page.Messages {
		preview, err := g.preview(ctx, msg.ID, true)
		if err != nil {
			return summaries, err
		}
		if preview != nil {
			summaries = append(summaries, preview.ID+" "+preview.summary())
		}
	}
	return summaries, nil
}

func (g *Google) recentDocs(ctx context.Context, now time.Time) ([]string, error) {
	var page struct {
		Files []struct{ Name, ModifiedTime string }
	}
	since := now.AddDate(0, 0, -contextHistoryDays).Format(time.RFC3339)
	query := url.Values{
		"q":       {"trashed = false and mimeType = '" + googleDocMIME + "' and modifiedTime > '" + since + "'"},
		"orderBy": {"modifiedTime desc"}, "pageSize": {strconv.Itoa(contextLimit)},
		"includeItemsFromAllDrives": {"true"}, "supportsAllDrives": {"true"},
		"fields": {"files(name,modifiedTime)"},
	}
	if err := g.driveJSON(ctx, "files", query, &page); err != nil {
		return nil, err
	}
	var docs []string
	for _, file := range page.Files {
		docs = append(docs, file.ModifiedTime+" "+snippet(file.Name, 160))
	}
	return docs, nil
}

func (g *Google) calendarContext(ctx context.Context, now time.Time) ([]string, error) {
	query := calendarRange(now, now.AddDate(0, 0, 7))
	query.Set("maxResults", strconv.Itoa(contextLimit))
	query.Set("fields", "items(status,summary,start)")
	var page calendarPage
	if err := g.calendarJSON(ctx, "", query, &page); err != nil {
		return nil, err
	}
	var events []string
	for _, event := range page.Items {
		if event.Status != "cancelled" {
			events = append(events, cmp.Or(event.Start.Date, event.Start.DateTime)+" "+snippet(event.Summary, 160))
		}
	}
	return events, nil
}
