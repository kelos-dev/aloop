package dashboard

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/internal/personal"
)

const calendarPayload = `{"kind":"calendar","at":"2026-11-30T08:45:00+09:00","summary":"09:30 Design review\nAll day · Book return"}`
const notificationPayload = `{"kind":"notification","at":"2026-11-30T08:51:23.421+09:00","app":"Airline","summary":"Gate changed"}`

func submitShortcut(h http.Handler, token, payload string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/shortcuts/signals", strings.NewReader(payload))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestShortcutsPairingAndDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	open := func() (*aloop.Inbox, http.Handler) {
		t.Helper()
		inbox, err := aloop.OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		return inbox, Handler(inbox, nil, time.UTC, "09:00", "password", nil, nil)
	}
	inbox, h := open()
	defer func() { inbox.Close() }()
	form := url.Values{"shortcuts": {"connect"}}
	if w := sessionRequest(h, "POST", "/inbox", form, nil, ""); w.Code != 303 || w.Header().Get("Location") != "/login?next=%2Finbox" {
		t.Fatal("pairing requires dashboard sign-in")
	}
	login := sessionRequest(h, "POST", "/login", url.Values{"password": {"password"}}, nil, "")
	cookie := login.Result().Cookies()[0]
	manage := func(action, origin string) *httptest.ResponseRecorder {
		return sessionRequest(h, "POST", "/inbox", url.Values{"shortcuts": {action}}, cookie, origin)
	}
	if w := manage("connect", "https://another.example"); w.Code != 403 {
		t.Fatalf("cross-origin pairing returned %d", w.Code)
	}
	issued := manage("connect", "https://dashboard.example")
	match := regexp.MustCompile(`id="shortcuts-token"[^>]*value="([^"]+)"`).FindStringSubmatch(issued.Body.String())
	if issued.Code != 200 || len(match) != 2 || issued.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing one-time token")
	}
	token := match[1]
	if w := manage("connect", ""); w.Code != 303 {
		t.Fatal("repeated pairing should preserve the active token")
	}
	if w := submitShortcut(h, "password", calendarPayload); w.Code != 401 {
		t.Fatal("dashboard password accepted as a submission token")
	}
	if w := submitShortcut(h, token, calendarPayload); w.Code != 202 {
		t.Fatalf("calendar returned %d", w.Code)
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, h = open()
	for _, data := range []string{calendarPayload, notificationPayload, notificationPayload, strings.Replace(notificationPayload, ".421", ".422", 1)} {
		if w := submitShortcut(h, token, data); w.Code != 202 || w.Body.String() != `{"status":"accepted"}` {
			t.Fatalf("submission returned %d", w.Code)
		}
	}
	status, err := inbox.Status()
	if err != nil || status.Received != 3 || len(status.Pending) != 3 {
		t.Fatalf("expected three distinct occurrences: %+v, %v", status, err)
	}
	if w := sessionRequest(h, "GET", "/inbox", nil, cookie, ""); !strings.Contains(w.Body.String(), "Design review") || !strings.Contains(html.UnescapeString(w.Body.String()), "Airline at 30 Nov 2026, 08:51 (UTC+09:00)") || strings.Contains(w.Body.String(), token) {
		t.Fatal("private inbox should show both sources and keep the token hidden")
	}
	public := sessionRequest(h, "GET", "/", nil, nil, "").Body.String()
	if strings.Contains(public, "Design review") || strings.Contains(public, "Airline") || strings.Contains(public, token) {
		t.Fatal("public overview disclosed private content")
	}
	if w := manage("disconnect", "https://dashboard.example"); w.Code != 303 || submitShortcut(h, token, calendarPayload).Code != 401 {
		t.Fatal("revoked token should no longer accept submissions")
	}
}

func TestShortcutSignalValidation(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	h := Handler(inbox, nil, time.UTC, "09:00", "password", nil, nil)
	token, err := inbox.ConnectShortcuts()
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{
		"{}", calendarPayload + "{}", strings.Replace(calendarPayload, "calendar", "email", 1),
		strings.Replace(calendarPayload, "2026-11-30T08:45:00+09:00", "08:45", 1),
		strings.Replace(calendarPayload, "summary", "ref", 1),
		strings.Replace(calendarPayload, "09:30 Design review", strings.Repeat("a", 4097), 1),
		strings.Replace(notificationPayload, "Airline", "", 1),
		strings.Replace(notificationPayload, "Gate changed", " ", 1),
		strings.Replace(notificationPayload, "notification", "calendar", 1),
	} {
		if w := submitShortcut(h, token, payload); w.Code != 400 {
			t.Fatalf("unexpected response %d to invalid signal", w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/api/shortcuts/signals", strings.NewReader(calendarPayload))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 415 {
		t.Fatal("expected JSON content type to be required")
	}
	r = httptest.NewRequest("GET", "/inbox", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("submission token should not grant dashboard access")
	}
	status, err := inbox.Status()
	if err != nil || status.Received != 0 {
		t.Fatal("invalid submissions changed inbox state")
	}
}

type shortcutWorker struct{ called bool }

func (m *shortcutWorker) Complete(_ context.Context, _ string, input any) (json.RawMessage, error) {
	batch := input.(map[string]any)["inbox"].([]aloop.Entry)
	var ids, summaries []string
	var alertID string
	for _, e := range batch {
		ids = append(ids, e.ID)
		summaries = append(summaries, e.Summary)
		if e.Source == "app_notification" {
			alertID = e.ID
		}
	}
	if !m.called {
		m.called = true
		return json.Marshal(map[string]any{"tool": "notify", "entry": alertID, "args": map[string]string{"message": strings.Join(summaries, "\n")}})
	}
	return json.Marshal(map[string]any{"done": ids})
}

func TestE2EShortcutsAlertUsesDeferredCalendar(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	notes, err := personal.OpenNotifications(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := inbox.ConnectShortcuts()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(inbox, notes, time.UTC, "09:00", "password", nil, nil)
	triage := func(_ context.Context, _ string, _ time.Time, batch []aloop.Entry) (aloop.Plan, error) {
		if len(batch) == 1 && batch[0].Source == "iphone_calendar" {
			return aloop.Plan{Defer: []aloop.Deferral{{ID: batch[0].ID}}}, nil
		}
		if len(batch) != 2 {
			t.Fatalf("unexpected triage snapshot: %+v", batch)
		}
		return aloop.Plan{Run: []string{batch[0].ID, batch[1].ID}}, nil
	}
	agent, err := aloop.New(inbox, "Notify me about urgent travel changes.", time.UTC, triage, &shortcutWorker{}, personal.Tools(personal.MailSources{}, nil, notes)...)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{calendarPayload, notificationPayload, notificationPayload} {
		if w := submitShortcut(h, token, payload); w.Code != 202 {
			t.Fatalf("delivery returned %d", w.Code)
		}
		if err := agent.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	status, err := inbox.Status()
	if err != nil || status.Received != 2 || len(status.Pending) != 0 || status.Effects["notify"] != 1 {
		t.Fatalf("unexpected final state: %+v, %v", status, err)
	}
	messages, err := notes.Recent(10)
	if err != nil || len(messages) != 1 || !strings.Contains(messages[0].Message, "Gate changed") || !strings.Contains(messages[0].Message, "Design review") {
		t.Fatalf("notification delivery: %+v, %v", messages, err)
	}
}
