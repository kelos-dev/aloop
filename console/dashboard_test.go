package console

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

func TestDashboardViews(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	err = inbox.Append(
		aloop.Entry{ID: "mail:private", Source: "email", Ref: "private-reference", Summary: "Private <message>"},
		aloop.Entry{ID: "calendar:private", Source: "google_calendar", Ref: "meeting", Summary: "Private meeting"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.PublishNotification("digest", "Private <digest>"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path, password, supplied string
		code                     int
		want, absent             string
	}{
		{"/", "test", "", 200, "Agent overview", "Private"},
		{"/", "test", "", 200, "Google Calendar", "Other signals"},
		{"/inbox", "test", "", 401, "Sign in to aloop", "message"},
		{"/notifications", "test", "wrong", 401, "Sign in to aloop", "digest&gt;"},
		{"/inbox", "", "any", 403, "Private view", "message"},
		{"/inbox", "test", "test", 200, "Private &lt;message&gt;", "private-reference"},
		{"/inbox", "test", "test", 200, "Private meeting", "calendar:private"},
		{"/inbox?state=deferred", "test", "test", 200, "No signals in this view", "message"},
		{"/notifications", "test", "test", 200, "Private &lt;digest&gt;", "private-reference"},
		{"/assets/dashboard.css", "", "", 200, "@font-face", "private-reference"},
		{"/unknown", "", "", 404, "404", "Agent overview"},
	} {
		t.Run(tt.path+"/"+tt.supplied, func(t *testing.T) {
			handler := testConsole(t, inbox, Config{Password: tt.password})
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.supplied != "" {
				request.SetBasicAuth("aloop", tt.supplied)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request)
			body := w.Body.String()
			if w.Code != tt.code || !strings.Contains(body, tt.want) || strings.Contains(body, tt.absent) {
				t.Fatalf("response %d: want %d containing %q, excluding %q", w.Code, tt.code, tt.want, tt.absent)
			}
			if (w.Header().Get("WWW-Authenticate") != "") != (tt.code == 401) {
				t.Error("unexpected authentication challenge")
			}
		})
	}
}

func testConsole(t *testing.T, inbox *aloop.Inbox, cfg Config) http.Handler {
	t.Helper()
	handler, err := New(inbox, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestPrivateMemoryPage(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	loads := 0
	data := aloop.MemorySnapshot{Enabled: true}
	cfg := Config{Password: "test", Location: time.FixedZone("KST", 9*60*60)}
	without := testConsole(t, inbox, cfg)
	if w := sessionRequest(without, "GET", "/", nil, nil, ""); strings.Contains(w.Body.String(), `href="/memory"`) {
		t.Fatal("unconfigured memory link")
	}
	cfg.Memory = func() (aloop.MemorySnapshot, error) {
		loads++
		return data, nil
	}
	handler := testConsole(t, inbox, cfg)
	request := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.SetBasicAuth("aloop", "test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := sessionRequest(handler, "GET", "/memory", nil, nil, ""); w.Code != 303 || w.Header().Get("Location") != "/login?next=%2Fmemory" {
		t.Fatalf("expected sign-in for memory: %d %v", w.Code, w.Header())
	}
	if w := request("GET", "/"); !strings.Contains(w.Body.String(), `href="/memory"`) {
		t.Fatal("missing Memory navigation link")
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if w := request(method, "/memory"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /memory returned %d", method, w.Code)
		}
	}
	if loads != 0 {
		t.Fatal("loaded memory outside an authenticated read")
	}
	if w := request("GET", "/memory"); w.Code != 200 || !strings.Contains(w.Body.String(), "No saved facts yet") || !strings.Contains(w.Body.String(), "Memory on") {
		t.Fatal("missing empty memory state")
	}
	updated := time.Date(2026, 12, 17, 16, 42, 0, 0, time.UTC)
	data = aloop.MemorySnapshot{Facts: []aloop.Memory{
		{Text: "Leads <Indigo>", Source: "chat", UpdatedAt: updated, ConfirmedAt: updated.Add(24 * time.Hour), SourceMessageIDs: []string{"user:first", "user:two&three"}},
		{Text: "Works with Maya", Source: "user_context", UpdatedAt: updated, ConfirmedAt: updated},
		{Text: "Organizes reviews", Source: "chat", UpdatedAt: updated},
	}, LastReview: &aloop.MemoryReview{
		At:      updated.Add(48 * time.Hour),
		Changes: []aloop.MemoryChange{{Key: "team", Action: "Updated"}, {Key: "club", Action: "Removed"}},
	}}
	w := request("GET", "/memory")
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || loads != 2 {
		t.Fatalf("memory response %d, headers %v, loads %d", w.Code, w.Header(), loads)
	}
	for _, want := range []string{`href="/memory" aria-current="page"`, "Memory off", "Leads &lt;Indigo&gt;", "From chat", "Works with Maya", "Inferred from connected sources", "Updated 18 Dec 2026, 01:42 KST", "Last confirmed 19 Dec 2026, 01:42 KST", `href="/chat?source=user%3atwo%26three"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, want := range []string{"Last nightly review", "20 Dec 2026, 01:42 KST", "Updated <strong>team</strong>", "Removed <strong>club</strong>"} {
		if !strings.Contains(body, want) {
			t.Error("missing nightly review details")
		}
	}
	if strings.Count(body, "/chat?source=") != 1 || strings.Count(body, "Last confirmed 18 Dec 2026, 01:42 KST") != 2 {
		t.Fatal("missing source or confirmation fallback")
	}
	if strings.Contains(body, "<form") || strings.Contains(body, "<Indigo>") {
		t.Fatal("unexpected controls or unescaped fact")
	}
}

func TestInitialLearningProgress(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	progress := &aloop.InitialLearning{Stage: "reading", Sources: []string{"Gmail", "Google Docs"}}
	retries := 0
	handler := testConsole(t, inbox, Config{Password: "test", RetryInitialLearning: func() error {
		retries++
		return nil
	}, Memory: func() (aloop.MemorySnapshot, error) {
		return aloop.MemorySnapshot{Enabled: true, Initial: progress, Facts: []aloop.Memory{{Text: "Private fact", Source: "chat"}}}, nil
	}})
	render := func(path string, authenticated bool) string {
		r := httptest.NewRequest("GET", path, nil)
		if authenticated {
			r.SetBasicAuth("aloop", "test")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, path := range []string{"/chat", "/memory", "/inbox?google=connected"} {
		if body := render(path, false); strings.Contains(body, "Reviewing recent activity") || strings.Contains(body, "Private fact") {
			t.Errorf("unauthenticated progress at %s", path)
		}
		body := render(path, true)
		if path == "/chat" {
			if !strings.Contains(body, "Reviewing recent activity") || !strings.Contains(body, "Gmail · Google Docs") || !strings.Contains(body, "data-running") {
				t.Error("missing active review in Chat")
			}
		} else if strings.Contains(body, "Reviewing recent activity") || strings.Contains(body, "Gmail · Google Docs") {
			t.Errorf("unexpected setup at %s", path)
		}
		if path != "/memory" && strings.Contains(body, "Private fact") {
			t.Errorf("exposed saved facts at %s", path)
		}
	}
	if !strings.Contains(render("/chat?facts", true), "Private fact") || strings.Contains(render("/chat?facts", false), "Private fact") {
		t.Fatal("saved facts require an explicit private Chat request")
	}
	progress.Stage = "partial"
	progress.FinishedAt = time.Now()
	progress.Learned = 1
	progress.Unavailable = []string{"Google Docs"}
	if body := render("/chat", true); !strings.Contains(body, "Saved 1 fact") || !strings.Contains(body, "Couldn’t fully read Google Docs") || strings.Contains(body, "data-running") {
		t.Fatal("missing partial completion")
	}
	retry := func() int {
		r := httptest.NewRequest("POST", "/chat/action?message=memory&action=retry", nil)
		r.SetBasicAuth("aloop", "test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if !strings.Contains(render("/chat", true), "Try again") || retry() != http.StatusNoContent || retries != 1 {
		t.Fatal("missing retry for a partial review")
	}
	progress.FinishedAt = time.Now().Add(-time.Hour)
	if retry() != http.StatusConflict || retries != 1 || strings.Contains(render("/memory", true), "Try again") {
		t.Fatal("retry must be limited to an active Chat offer")
	}
	for _, path := range []string{"/chat", "/inbox?google=connected"} {
		if strings.Contains(render(path, true), "Saved 1 fact") {
			t.Errorf("expired result at %s", path)
		}
	}
	if !strings.Contains(render("/memory", true), "Saved 1 fact") {
		t.Fatal("missing saved result on Memory")
	}
}

func TestChatScheduleLink(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	handler := testConsole(t, inbox, Config{Password: "test", ChatSchedules: true, DailyAt: "09:00"})
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(page.Body.String(), `href="/chat#compose"`) || strings.Contains(page.Body.String(), "Daily digest") {
		t.Fatal("expected schedule management in chat without a fixed digest time")
	}
}
