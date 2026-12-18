package personal

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-message/mail"
	"github.com/kelos-dev/aloop"
)

type gmailProfile struct {
	EmailAddress string
	HistoryID    string `json:"historyId"`
}

func (g *Google) profile(ctx context.Context) (gmailProfile, error) {
	var p gmailProfile
	err := g.gmailJSON(ctx, "profile", url.Values{"fields": {"emailAddress,historyId"}}, &p)
	if err == nil && (p.EmailAddress == "" || p.HistoryID == "") {
		err = errors.New("Google returned an incomplete Gmail profile")
	}
	return p, err
}

type gmailID struct{ ID string }
type gmailPage struct {
	History []struct {
		MessagesAdded []struct{ Message gmailID }
	}
	Messages      []gmailID
	NextPageToken string
}

func gmailCursor(history string, since int64) string {
	return history + "/" + strconv.FormatInt(since, 10)
}

// Collect starts at the current inbox position. An expired history ID is recovered
// by listing inbox mail received since the last successful poll that advanced it.
func (g *Google) Collect(ctx context.Context, inbox aloop.SignalSink) error {
	started := time.Now().Unix()
	profile, err := g.profile(ctx)
	if err != nil {
		return err
	}
	source := "gmail:" + profile.EmailAddress
	cursor, err := inbox.Cursor(source)
	if err != nil {
		return err
	}
	history, since, _ := strings.Cut(cursor, "/")
	if history == profile.HistoryID {
		return nil
	}
	var batch []aloop.Entry
	if cursor != "" {
		batch, err = g.collectPages(ctx, inbox, source, "history", url.Values{
			"startHistoryId": {history}, "historyTypes": {"messageAdded"}, "labelId": {"INBOX"},
			// Request historyId so Gmail returns JSON even when no inbox additions match.
			"fields": {"history/messagesAdded/message/id,nextPageToken,historyId"},
		})
		if errors.Is(err, googleStatus(http.StatusNotFound)) {
			batch, err = g.collectPages(ctx, inbox, source, "messages", url.Values{
				"labelIds": {"INBOX"}, "q": {"after:" + since}, "fields": {"messages/id,nextPageToken"},
			})
		}
		if err != nil {
			return err
		}
	}
	return inbox.AppendWithCursor(source, gmailCursor(profile.HistoryID, started), batch...)
}

func (g *Google) collectPages(ctx context.Context, inbox aloop.SignalSink, source, path string, query url.Values) ([]aloop.Entry, error) {
	var batch []aloop.Entry
	seen := make(map[string]bool)
	for {
		var page gmailPage
		if err := g.gmailJSON(ctx, path, query, &page); err != nil {
			return nil, err
		}
		messages := page.Messages
		for _, change := range page.History {
			for _, added := range change.MessagesAdded {
				messages = append(messages, added.Message)
			}
		}
		for _, msg := range messages {
			if seen[msg.ID] {
				continue
			}
			seen[msg.ID] = true
			entryID := source + ":" + msg.ID
			received, err := inbox.Received(entryID)
			if err != nil {
				return nil, err
			}
			if received {
				continue
			}
			preview, err := g.preview(ctx, msg.ID, true)
			if err != nil {
				return nil, err
			}
			if preview != nil {
				batch = append(batch, aloop.Entry{ID: entryID, Source: "email", Ref: msg.ID, Summary: preview.summary()})
			}
		}
		if page.NextPageToken == "" {
			return batch, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

type gmailPreview struct {
	ID      string `json:"id"`
	Date    string `json:"date"`
	From    string `json:"from"`
	To      string `json:"to,omitempty"`
	Subject string `json:"subject"`
	Snippet string `json:"snippet,omitempty"`
	Unread  bool   `json:"unread"`
}

func (g *Google) preview(ctx context.Context, id string, inboxOnly bool) (*gmailPreview, error) {
	var msg struct {
		LabelIDs []string `json:"labelIds"`
		Snippet  string
		Payload  struct {
			Headers []struct{ Name, Value string }
		}
	}
	err := g.gmailJSON(ctx, "messages/"+url.PathEscape(id), url.Values{
		"format": {"metadata"}, "metadataHeaders": {"From", "To", "Subject", "Date"}, "fields": {"labelIds,snippet,payload/headers"},
	}, &msg)
	if errors.Is(err, googleStatus(http.StatusNotFound)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if inboxOnly && !slices.Contains(msg.LabelIDs, "INBOX") {
		return nil, nil
	}
	var header mail.Header
	for _, h := range msg.Payload.Headers {
		header.Set(h.Name, h.Value)
	}
	from, _ := header.Text("From")
	to, _ := header.Text("To")
	subject, _ := header.Subject()
	return &gmailPreview{
		ID: "gmail:" + g.email + ":" + id, Date: snippet(header.Get("Date"), 64),
		From: snippet(from, 100), To: snippet(to, 160),
		Subject: snippet(subject, 160), Snippet: snippet(msg.Snippet, 200),
		Unread: slices.Contains(msg.LabelIDs, "UNREAD"),
	}, nil
}

func (msg gmailPreview) summary() string {
	return fmt.Sprintf("Date %s. From %s. Subject %s. %s", msg.Date, msg.From, msg.Subject, msg.Snippet)
}

func (g *GoogleConnection) listGmail(ctx context.Context, c aloop.Call) (string, error) {
	account := g.Current()
	if account == nil {
		return "", aloop.ToolError("Connect Google in Chat to read Gmail.")
	}
	term := c.Args["query"]
	query := url.Values{"fields": {"messages/id,nextPageToken"}}
	inboxOnly := term == "" || term == "in:inbox"
	if inboxOnly {
		term = "in:inbox"
		query.Set("labelIds", "INBOX")
	} else {
		query.Set("q", term)
		for _, word := range strings.Fields(strings.ToLower(term)) {
			if word == "in:anywhere" || word == "in:spam" || word == "in:trash" {
				query.Set("includeSpamTrash", "true")
			}
		}
	}
	if token := c.Args["page_token"]; token != "" {
		query.Set("pageToken", token)
	}
	const limit = 10
	messages := make([]gmailPreview, 0, limit)
	for {
		query.Set("maxResults", strconv.Itoa(limit-len(messages)))
		var page gmailPage
		if err := account.gmailJSON(ctx, "messages", query, &page); err != nil {
			if errors.Is(err, googleStatus(http.StatusBadRequest)) {
				return "", aloop.ToolError("Gmail rejected the search or page token. Try a fresh search.")
			}
			return "", gmailLookupError(err)
		}
		for _, item := range page.Messages {
			msg, err := account.preview(ctx, item.ID, inboxOnly)
			if err != nil {
				return "", gmailLookupError(err)
			}
			if msg != nil {
				messages = append(messages, *msg)
			}
		}
		if page.NextPageToken == "" || len(messages) >= limit {
			data, err := json.Marshal(map[string]any{"messages": messages, "query": term, "nextPageToken": page.NextPageToken})
			return string(data), err
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func (g *GoogleConnection) readGmailMessage(ctx context.Context, c aloop.Call) (string, error) {
	account := g.Current()
	if account == nil {
		return "", aloop.ToolError("Connect Google in Chat to read Gmail.")
	}
	id, ok := strings.CutPrefix(c.Args["id"], "gmail:"+account.email+":")
	if !ok || !googleResourceID.MatchString(id) {
		return "", aloop.ToolError("Supply the full Gmail message ID from the connected account's results.")
	}
	offset, err := strconv.ParseUint(c.Args["offset"], 10, 30)
	if err != nil {
		return "", aloop.ToolError("Supply offset 0 or the byte offset returned by the previous read.")
	}
	return account.readGmail(ctx, id, int(offset))
}

func gmailLookupError(err error) error {
	switch err {
	case googleStatus(http.StatusForbidden), googleStatus(http.StatusUnauthorized):
		return aloop.ToolError("Gmail denied access. Check that the Gmail API is enabled and reconnect Google.")
	case googleStatus(http.StatusNotFound), googleStatus(http.StatusBadRequest):
		return aloop.ToolError("This Gmail message is unavailable. Check the message ID.")
	}
	return err
}

func (g *Google) readGmail(ctx context.Context, id string, offset int) (string, error) {
	var msg struct{ Raw string }
	err := g.gmailJSON(ctx, "messages/"+url.PathEscape(id), url.Values{"format": {"raw"}, "fields": {"raw"}}, &msg)
	if err != nil {
		return "", gmailLookupError(err)
	}
	reader := base64.NewDecoder(base64.RawURLEncoding, strings.NewReader(strings.TrimRight(msg.Raw, "=")))
	message, err := parseMail(reader, offset)
	if err != nil {
		return "", aloop.ToolError("Could not decode this Gmail message.")
	}
	if offset > 0 && message.body == "" {
		return "", aloop.ToolError("This offset is past the end of the message.")
	}
	body := message.text()
	if message.nextOffset != 0 {
		body += fmt.Sprintf("\n[Message continues. Use read_gmail_message with id gmail:%s:%s and offset %d.]", g.email, id, message.nextOffset)
	}
	return body, nil
}
