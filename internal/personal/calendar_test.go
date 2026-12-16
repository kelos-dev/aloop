package personal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

const calendarPath = "/calendar/v3/calendars/primary/events"

func TestCalendarChanges(t *testing.T) {
	const meeting = `{"id":"meeting","etag":"\"100\"","summary":"Review","status":"confirmed","start":{"dateTime":"2026-08-01T16:00:00+09:00"},"end":{"dateTime":"2026-08-01T17:00:00+09:00"}}`
	failPage := false
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/profile":
			fmt.Fprint(w, `{"emailAddress":"me@example.org","historyId":"10"}`)
			return
		case "/drive/v3/changes/startPageToken":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case calendarPath:
		default:
			t.Fatalf("unexpected request: %s", r.URL)
		}
		q := r.URL.Query()
		if q.Get("singleEvents") == "true" {
			fmt.Fprint(w, `{"items":[]}`)
			return
		}
		if r.URL.Host != "www.googleapis.com" || q.Get("showDeleted") != "true" || q.Has("orderBy") {
			t.Fatalf("unexpected sync query: %v", r.URL)
		}
		if q.Has("syncToken") && (q.Has("timeMin") || q.Has("updatedMin")) {
			t.Fatalf("filtered incremental sync: %v", q)
		}
		switch q.Get("syncToken") + "/" + q.Get("pageToken") {
		case "/":
			fmt.Fprint(w, `{"nextPageToken":"more","items":[{"id":"existing"}]}`)
		case "/more":
			fmt.Fprint(w, `{"nextSyncToken":"start"}`)
		case "start/":
			fmt.Fprintf(w, `{"nextPageToken":"second","items":[%s]}`, meeting)
		case "start/second":
			if failPage {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			fmt.Fprintf(w, `{"nextSyncToken":"end","items":[%s,{"id":"off","etag":"1","status":"confirmed","summary":"Holiday","start":{"date":"2026-08-01"},"end":{"date":"2026-08-02"}},{"id":"removed","status":"cancelled"}]}`, meeting)
		case "end/":
			fmt.Fprintf(w, `{"nextSyncToken":"end","items":[%s]}`, strings.Replace(meeting, "100", "101", 1))
		default:
			t.Fatalf("unexpected page: %v", q)
		}
	})
	g.Current().calendar = true
	path := filepath.Join(t.TempDir(), "db")
	poll := func(token string, count int) []aloop.PendingSignal {
		t.Helper()
		inbox, err := aloop.OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		defer inbox.Close()
		err = g.Collect(t.Context(), inbox)
		if !errors.Is(err, googleStatus(503)) || errors.Is(err, googleStatus(502)) != failPage {
			t.Fatalf("collection errors: %v", err)
		}
		cursor, err := inbox.Cursor("calendar:me@example.org")
		if err != nil || !strings.HasSuffix(cursor, " "+token) {
			t.Fatalf("cursor %q, %v", cursor, err)
		}
		status, err := inbox.Status()
		if err != nil || len(status.Pending) != count {
			t.Fatalf("pending signals: %+v, %v", status.Pending, err)
		}
		return status.Pending
	}
	poll("start", 0)
	failPage = true
	poll("start", 0)
	failPage = false
	want := map[string]string{"meeting": "16:00:00+09:00", "off": "All day 2026-08-01", "removed": "cancelled): removed"}
	for _, entry := range poll("end", 3) {
		if entry.Source != "google_calendar" || want[entry.Ref] == "" || !strings.Contains(entry.Summary, want[entry.Ref]) {
			t.Fatalf("unexpected signal: %+v", entry)
		}
		delete(want, entry.Ref)
	}
	poll("end", 4)
	poll("end", 4)
}

func TestCalendarExpiredSyncToken(t *testing.T) {
	const since = "2026-01-15T15:04:05Z"
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("syncToken") == "expired" {
			w.WriteHeader(http.StatusGone)
			return
		}
		if q.Has("syncToken") || q.Get("updatedMin") != since {
			t.Fatalf("unexpected recovery query: %v", q)
		}
		fmt.Fprint(w, `{"nextSyncToken":"resumed","items":[{"id":"weekly_20260116","status":"cancelled","recurringEventId":"weekly","originalStartTime":{"date":"2026-01-16"}}]}`)
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	const source = "calendar:me@example.org"
	if err := inbox.AppendWithCursor(source, since+" expired"); err != nil {
		t.Fatal(err)
	}
	if err := g.Current().collectCalendarChanges(t.Context(), inbox, time.Now()); err != nil {
		t.Fatal(err)
	}
	if cursor, err := inbox.Cursor(source); err != nil || !strings.HasSuffix(cursor, " resumed") {
		t.Fatalf("cursor %q, %v", cursor, err)
	}
	if s, err := inbox.Status(); err != nil || len(s.Pending) != 1 || !strings.Contains(s.Pending[0].Summary, "2026-01-16") {
		t.Fatalf("missing cancellation: %+v, %v", s, err)
	}
}

func TestCalendarExpiredChangeHistory(t *testing.T) {
	const source = "calendar:me@example.org"
	const since = "2026-01-01T00:00:00Z"
	now := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Get("syncToken") == "expired":
			w.WriteHeader(http.StatusGone)
		case q.Get("updatedMin") == since && !q.Has("pageToken"):
			fmt.Fprint(w, `{"nextPageToken":"partial","items":[{"id":"partial","etag":"1"}]}`)
		case q.Get("updatedMin") == since && q.Get("pageToken") == "partial":
			w.WriteHeader(http.StatusGone)
		case q.Get("timeMin") == now.Format(time.RFC3339) && !q.Has("pageToken") && !q.Has("updatedMin"):
			fmt.Fprint(w, `{"nextSyncToken":"fresh","items":[{"id":"existing","etag":"1"}]}`)
		case q.Get("syncToken") == "fresh" && strings.Contains(q.Get("fields"), "recurrence"):
			fmt.Fprint(w, `{"nextSyncToken":"next","items":[{"id":"weekly","etag":"2","start":{"dateTime":"2026-08-01T12:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY"]}]}`)
		default:
			t.Fatalf("unexpected sync query: %v", q)
		}
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.AppendWithCursor(source, since+" expired"); err != nil {
		t.Fatal(err)
	}
	for _, poll := range []time.Time{now, now.Add(time.Minute)} {
		if err := g.Current().collectCalendarChanges(t.Context(), inbox, poll); err != nil {
			t.Fatal(err)
		}
	}
	status, err := inbox.Status()
	if err != nil || len(status.Pending) != 1 {
		t.Fatalf("expected only the change after recovery: %+v, %v", status, err)
	}
	event := status.Pending[0]
	if event.Ref != "weekly" || !strings.Contains(event.Summary, "Recurring series") || strings.HasSuffix(event.ID, ":upcoming") {
		t.Fatalf("expected a series-wide change: %+v", event)
	}
}

func TestChatReadsCalendar(t *testing.T) {
	const start, end = "2026-08-01T00:00:00+09:00", "2026-08-02T00:00:00+09:00"
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case calendarPath:
			if q.Get("timeMin") != start || q.Get("timeMax") != end || q.Get("singleEvents") != "true" || q.Get("orderBy") != "startTime" || q.Has("syncToken") {
				t.Fatalf("unexpected range lookup: %v", q)
			}
			if q.Get("pageToken") == "" {
				fmt.Fprint(w, `{"nextPageToken":"more","items":[{"id":"holiday","start":{"date":"2026-08-01"}}]}`)
				return
			}
			if q.Get("pageToken") != "more" || q.Get("maxResults") != "24" {
				t.Fatalf("unexpected second page: %v", q)
			}
			fmt.Fprint(w, `{"items":[{"id":"meeting_20260801","summary":"Review","start":{"dateTime":"2026-08-01T16:00:00+09:00"}}]}`)
		case calendarPath + "/meeting_20260801":
			fmt.Fprint(w, `{"id":"meeting_20260801","description":"Review the Q3 plan","location":"Room 5"}`)
		default:
			t.Fatalf("unexpected request: %s", r.URL)
		}
	})
	g.Current().calendar = true
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		data, err := json.Marshal(input.(map[string]any)["read_results"])
		if err != nil {
			t.Fatal(err)
		}
		var results []struct{ Result string }
		if err := json.Unmarshal(data, &results); err != nil {
			t.Fatal(err)
		}
		switch len(results) {
		case 0:
			return fmt.Appendf(nil, `{"tool":"list_google_calendar_events","args":{"start":%q,"end":%q}}`, start, end), nil
		case 1:
			var list struct {
				Events    []calendarEvent
				Truncated bool
			}
			if err := json.Unmarshal([]byte(results[0].Result), &list); err != nil || list.Truncated || len(list.Events) != 2 || list.Events[0].Start.Date != "2026-08-01" {
				t.Fatalf("event listing: %s", data)
			}
			return fmt.Appendf(nil, `{"tool":"read_google_calendar_event","args":{"id":%q}}`, list.Events[1].ID), nil
		default:
			return json.Marshal(map[string]string{"answer": results[1].Result})
		}
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	agent, err := aloop.New(inbox, "Help with meetings", time.UTC, aloop.PromptTriage(worker), worker, Tools(MailSources{Google: g}, nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("agenda", "What is the agenda for the August 1 review?", ""); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if msg, err := inbox.ChatMessage("answer:user:agenda"); err != nil || !strings.Contains(msg.Text, "Review the Q3 plan") {
		t.Fatalf("unexpected answer: %+v, %v", msg, err)
	}
}

func TestCalendarToolErrors(t *testing.T) {
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != calendarPath+"/missing" {
			t.Fatalf("unexpected request: %s", r.URL)
		}
		w.WriteHeader(http.StatusNotFound)
	})
	for _, tc := range []struct {
		access     bool
		id         string
		start, end string
	}{
		{false, "meeting", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"},
		{true, "../private", "2026-01-02T00:00:00Z", "2026-01-01T00:00:00Z"},
		{true, "missing", "2026-01-01", "2026-01-02"},
	} {
		g.Current().calendar = tc.access
		_, readErr := g.readCalendarEvent(t.Context(), aloop.Call{Args: map[string]string{"id": tc.id}})
		_, listErr := g.listCalendarEvents(t.Context(), aloop.Call{Args: map[string]string{"start": tc.start, "end": tc.end}})
		var problem aloop.ToolError
		if !errors.As(readErr, &problem) || !errors.As(listErr, &problem) {
			t.Fatalf("expected recoverable errors: %v, %v", readErr, listErr)
		}
	}
}

func TestCalendarUpcomingWindow(t *testing.T) {
	now := time.Date(2026, 8, 1, 16, 0, 0, 0, time.UTC)
	const soon = `{"id":"soon","etag":"v1","created":"2026-08-01T15:55:00Z","summary":"Planning","start":{"dateTime":"2026-08-02T03:00:00+09:00"}}`
	const later = `{"id":"later","etag":"v2","created":"2026-08-01T15:58:00Z","summary":"Roadmap","start":{"dateTime":"2026-08-02T17:00:00Z"}}`
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("syncToken") {
		case "before":
			fmt.Fprintf(w, `{"nextSyncToken":"next","items":[%s,%s]}`, soon, later)
		case "next":
			fmt.Fprint(w, `{"nextSyncToken":"next"}`)
		case "":
			if q.Get("timeMin") != now.Format(time.RFC3339) || q.Get("timeMax") != now.Add(24*time.Hour).Format(time.RFC3339) || q.Get("singleEvents") != "true" {
				t.Fatalf("unexpected schedule request: %v", q)
			}
			if q.Get("pageToken") == "" {
				fmt.Fprintf(w, `{"nextPageToken":"more","items":[%s,{"id":"ongoing","etag":"1","start":{"dateTime":"2026-08-01T15:00:00Z"}},{"id":"cancelled","status":"cancelled","start":{"dateTime":"2026-08-02T09:00:00Z"}}]}`, soon)
				return
			}
			fmt.Fprintf(w, `{"timeZone":"Asia/Tokyo","items":[{"id":"holiday","etag":"1","start":{"date":"2026-08-02"}},{"id":"yesterday","etag":"2","start":{"date":"2026-08-01"}},%s]}`, later)
		default:
			t.Fatalf("unexpected token: %v", q)
		}
	})
	path := filepath.Join(t.TempDir(), "db")
	poll := func(first bool, count int) []aloop.PendingSignal {
		t.Helper()
		inbox, err := aloop.OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		defer inbox.Close()
		if first {
			if err := inbox.AppendWithCursor("calendar:me@example.org", "2026-08-01T15:50:00Z before"); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.Current().collectCalendar(t.Context(), inbox, now); err != nil {
			t.Fatal(err)
		}
		status, err := inbox.Status()
		if err != nil || len(status.Pending) != count {
			t.Fatalf("expected %d events, got %+v, %v", count, status.Pending, err)
		}
		return status.Pending
	}
	want := map[string]string{"soon": "New Google Calendar event", "later": "New Google Calendar event", "holiday": "Upcoming Google Calendar event"}
	for _, event := range poll(true, 3) {
		if want[event.Ref] == "" || !strings.Contains(event.Summary, want[event.Ref]) {
			t.Fatalf("unexpected signal: %+v", event)
		}
		delete(want, event.Ref)
	}
	now = now.Add(time.Hour)
	poll(false, 3)
	now = now.Add(time.Minute)
	for _, event := range poll(false, 4) {
		if event.Ref == "later" && strings.Contains(event.Summary, "Upcoming") {
			return
		}
	}
	t.Fatal("missing wakeup for the unchanged event entering the next 24 hours")
}

func TestE2EUpcomingCalendarSchedule(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(2 * time.Hour).Format(time.RFC3339)
	end := now.Add(3 * time.Hour).Format(time.RFC3339)
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/profile":
			fmt.Fprint(w, `{"emailAddress":"me@example.org","historyId":"10"}`)
		case calendarPath:
			q := r.URL.Query()
			switch {
			case q.Get("singleEvents") != "true":
				fmt.Fprint(w, `{"nextSyncToken":"baseline"}`)
			case q.Get("timeMin") == start && q.Get("timeMax") == end:
				fmt.Fprint(w, `{"items":[{"id":"other","summary":"Scheduling conflict"}]}`)
			default:
				fmt.Fprintf(w, `{"items":[{"id":"weekly_1","recurringEventId":"weekly","etag":"v1","summary":"Team review","start":{"dateTime":%q},"end":{"dateTime":%q}}]}`, start, end)
			}
		default:
			t.Fatalf("unexpected request: %s", r.URL)
		}
	})
	g.Current().calendar = true
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	var entry string
	triage := func(_ context.Context, _ string, _ time.Time, batch []aloop.Entry) (aloop.Plan, error) {
		if len(batch) != 1 || batch[0].Ref != "weekly_1" || !strings.Contains(batch[0].Summary, "Team review") || !strings.Contains(batch[0].Summary, start) {
			t.Fatalf("unexpected schedule: %+v", batch)
		}
		entry = batch[0].ID
		return aloop.Plan{Run: []string{entry}}, nil
	}
	steps := 0
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		steps++
		if steps == 1 {
			return fmt.Appendf(nil, `{"tool":"list_google_calendar_events","entry":%q,"args":{"start":%q,"end":%q}}`, entry, start, end), nil
		}
		history, err := json.Marshal(input.(map[string]any)["history"])
		if err != nil || !strings.Contains(string(history), "Scheduling conflict") {
			t.Fatalf("missing schedule: %s, %v", history, err)
		}
		return fmt.Appendf(nil, `{"done":[%q]}`, entry), nil
	})
	agent, err := aloop.New(inbox, "Check upcoming meetings for conflicts", time.UTC, triage, worker, Tools(MailSources{Google: g}, nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := agent.RunOnce(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	}
	if steps != 2 {
		t.Fatalf("expected one schedule lookup and one completion, got %d steps", steps)
	}
}
