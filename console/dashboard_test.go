package console

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
