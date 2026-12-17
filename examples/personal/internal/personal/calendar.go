package personal

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

const calendarEventsURL = "https://www.googleapis.com/calendar/v3/calendars/primary/events"
const calendarEventFields = "id,status,summary,start,end,htmlLink,recurringEventId,originalStartTime"
const calendarLookahead = 24 * time.Hour

type calendarTime struct {
	Date     string `json:"date,omitempty"`
	DateTime string `json:"dateTime,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

type calendarEvent struct {
	ID                string       `json:"id"`
	ETag              string       `json:"etag,omitempty"`
	Created           time.Time    `json:"created,omitzero"`
	Updated           string       `json:"updated,omitempty"`
	Status            string       `json:"status"`
	Summary           string       `json:"summary"`
	Start             calendarTime `json:"start,omitzero"`
	End               calendarTime `json:"end,omitzero"`
	OriginalStartTime calendarTime `json:"originalStartTime,omitzero"`
	RecurringEventID  string       `json:"recurringEventId,omitempty"`
	HTMLLink          string       `json:"htmlLink,omitempty"`
	Location          string       `json:"location,omitempty"`
	Transparency      string       `json:"transparency,omitempty"`
	HangoutLink       string       `json:"hangoutLink,omitempty"`
	Description       string       `json:"description,omitempty"`
	Recurrence        []string     `json:"recurrence,omitempty"`
}

type calendarPage struct {
	Items                        []calendarEvent
	TimeZone                     string
	NextPageToken, NextSyncToken string
}

func (g *Google) calendarJSON(ctx context.Context, path string, query url.Values, out any) error {
	body, err := g.get(ctx, calendarEventsURL+path, query)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(out)
}

func calendarRange(start, end time.Time) url.Values {
	return url.Values{
		"timeMin": {start.Format(time.RFC3339)}, "timeMax": {end.Format(time.RFC3339)},
		"singleEvents": {"true"}, "orderBy": {"startTime"},
	}
}

func (g *GoogleConnection) listCalendarEvents(ctx context.Context, c aloop.Call) (string, error) {
	account := g.Current()
	if account == nil || !account.calendar {
		return "", aloop.ToolError("Reconnect Google in the signal inbox with Google Calendar access enabled.")
	}
	start, startErr := time.Parse(time.RFC3339, c.Args["start"])
	end, endErr := time.Parse(time.RFC3339, c.Args["end"])
	if startErr != nil || endErr != nil || !end.After(start) {
		return "", aloop.ToolError("Supply RFC3339 start and end times with offsets, with end after start.")
	}
	const limit = 25
	query := calendarRange(start, end)
	query.Set("fields", "nextPageToken,items("+calendarEventFields+",location,transparency)")
	events := make([]calendarEvent, 0, limit)
	for {
		query.Set("maxResults", strconv.Itoa(limit-len(events)))
		var page calendarPage
		err := account.calendarJSON(ctx, "", query, &page)
		if errors.Is(err, googleStatus(http.StatusBadRequest)) {
			return "", aloop.ToolError("Google Calendar rejected the time range. Try a different range.")
		}
		if err != nil {
			return "", calendarLookupError(err)
		}
		events = append(events, page.Items...)
		if page.NextPageToken == "" || len(events) >= limit {
			data, err := json.Marshal(map[string]any{"events": events, "truncated": page.NextPageToken != ""})
			return string(data), err
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func (g *GoogleConnection) readCalendarEvent(ctx context.Context, c aloop.Call) (string, error) {
	account := g.Current()
	if account == nil || !account.calendar {
		return "", aloop.ToolError("Reconnect Google in the signal inbox with Google Calendar access enabled.")
	}
	id := c.Args["id"]
	if !googleResourceID.MatchString(id) {
		return "", aloop.ToolError("Supply an event ID from a Google Calendar signal or listing.")
	}
	var event calendarEvent
	query := url.Values{"fields": {calendarEventFields + ",location,description,hangoutLink,recurrence,updated"}}
	if err := account.calendarJSON(ctx, "/"+id, query, &event); err != nil {
		return "", calendarLookupError(err)
	}
	if len(event.Description) > 16384 {
		event.Description = strings.ToValidUTF8(event.Description[:16384], "") + "\n[Description truncated]"
	}
	data, err := json.Marshal(event)
	return string(data), err
}

func calendarLookupError(err error) error {
	switch err {
	case googleStatus(http.StatusForbidden):
		return aloop.ToolError("Google Calendar denied access. Check that the Calendar API is enabled and reconnect Google.")
	case googleStatus(http.StatusBadRequest), googleStatus(http.StatusNotFound), googleStatus(http.StatusGone):
		return aloop.ToolError("This Google Calendar event is unavailable. Check the event ID.")
	}
	return err
}

func (g *Google) collectCalendar(ctx context.Context, sink aloop.SignalSink, now time.Time) error {
	now = now.UTC().Truncate(time.Second)
	changes := g.collectCalendarChanges(ctx, sink, now)
	upcoming := g.collectUpcoming(ctx, sink, now)
	return errors.Join(changes, upcoming)
}

func (g *Google) collectCalendarChanges(ctx context.Context, sink aloop.SignalSink, now time.Time) error {
	source := "calendar:" + g.email
	cursor, err := sink.Cursor(source)
	if err != nil {
		return err
	}
	started := now.Format(time.RFC3339)
	since, token, _ := strings.Cut(cursor, " ")
	lastPoll, _ := time.Parse(time.RFC3339, since)
	query := url.Values{
		"showDeleted": {"true"}, "maxResults": {"2500"},
		"fields": {"nextPageToken,nextSyncToken,timeZone,items(" + calendarEventFields + ",etag,created,updated,recurrence)"},
	}
	if cursor == "" {
		query.Set("timeMin", started)
	} else {
		query.Set("syncToken", token)
	}
	var batch []aloop.Entry
	for {
		var page calendarPage
		err := g.calendarJSON(ctx, "", query, &page)
		if errors.Is(err, googleStatus(http.StatusGone)) {
			// Google can also expire the modification history needed for catch-up.
			switch {
			case query.Has("syncToken"):
				query.Del("syncToken")
				query.Set("updatedMin", since)
			case query.Has("updatedMin"):
				query.Del("updatedMin")
				query.Set("timeMin", started)
			default:
				return err
			}
			query.Del("pageToken")
			batch = nil
			continue
		}
		if err != nil {
			return err
		}
		if !query.Has("timeMin") {
			for _, event := range page.Items {
				kind := "Google Calendar change"
				if event.Status != "cancelled" && !event.Created.Before(lastPoll) {
					kind = "New Google Calendar event"
				}
				entry, err := event.signal(source, kind, event.upcoming(now, page.TimeZone))
				if err != nil {
					return err
				}
				batch = append(batch, entry)
			}
		}
		// Only the last page supplies a sync token. Keep the same syncToken across pages.
		if page.NextPageToken == "" {
			if page.NextSyncToken == "" {
				return errors.New("Google Calendar returned no sync token")
			}
			if page.NextSyncToken == query.Get("syncToken") && len(batch) == 0 {
				return nil
			}
			return sink.AppendWithCursor(source, started+" "+page.NextSyncToken, batch...)
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func (g *Google) collectUpcoming(ctx context.Context, sink aloop.SignalSink, now time.Time) error {
	query := calendarRange(now, now.Add(calendarLookahead))
	query.Set("fields", "nextPageToken,timeZone,items("+calendarEventFields+",etag,updated)")
	var batch []aloop.Entry
	for {
		var page calendarPage
		if err := g.calendarJSON(ctx, "", query, &page); err != nil {
			return err
		}
		for _, event := range page.Items {
			if !event.upcoming(now, page.TimeZone) {
				continue
			}
			entry, err := event.signal("calendar:"+g.email, "Upcoming Google Calendar event", true)
			if err != nil {
				return err
			}
			batch = append(batch, entry)
		}
		if page.NextPageToken == "" {
			return sink.Append(batch...)
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// Calendar's timeMin filters by end time, so the range can also contain ongoing events.
func (e calendarEvent) upcoming(now time.Time, zone string) bool {
	if e.Status == "cancelled" || len(e.Recurrence) > 0 {
		return false
	}
	if e.Start.Date != "" {
		location, err := time.LoadLocation(zone)
		if err != nil {
			location = time.UTC
		}
		day, err := time.ParseInLocation(time.DateOnly, e.Start.Date, location)
		return err == nil && e.Start.Date >= now.In(location).Format(time.DateOnly) && day.Before(now.Add(calendarLookahead))
	}
	start, err := time.Parse(time.RFC3339, e.Start.DateTime)
	return err == nil && !start.Before(now) && start.Before(now.Add(calendarLookahead))
}

func (e calendarEvent) signal(source, kind string, upcoming bool) (aloop.Entry, error) {
	version := cmp.Or(strings.Trim(e.ETag, `"`), e.Updated)
	// Deleted events can contain only an ID and cancellation status.
	if version == "" && e.Status == "cancelled" {
		version = "cancelled"
	}
	if e.ID == "" || version == "" {
		return aloop.Entry{}, errors.New("Google Calendar returned a change without an ID or version")
	}
	when := cmp.Or(e.Start, e.OriginalStartTime)
	title := cmp.Or(snippet(e.Summary, 200), e.ID)
	if upcoming {
		// Both feeds can report the same revision. A change seen farther out
		// still gets a distinct wakeup when it enters the lookahead window.
		version += ":upcoming"
	}
	summary := fmt.Sprintf("%s (%s): %s", kind, cmp.Or(e.Status, "confirmed"), title)
	if len(e.Recurrence) > 0 {
		summary += " · Recurring series, first occurrence"
	}
	if when.Date != "" {
		summary += " · All day " + when.Date
	} else if when.DateTime != "" {
		summary += " · " + when.DateTime
	}
	if e.End.Date != "" {
		summary += " until " + e.End.Date + " (exclusive)"
	} else if e.End.DateTime != "" {
		summary += " to " + e.End.DateTime
	}
	if e.HTMLLink != "" {
		summary += " · " + e.HTMLLink
	}
	return aloop.Entry{ID: source + ":" + e.ID + ":" + version, Source: "google_calendar", Ref: e.ID, Summary: summary}, nil
}
