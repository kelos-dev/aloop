package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/backend"
	"github.com/kelos-dev/aloop/console"
	"github.com/kelos-dev/aloop/examples/personal/internal/personal"
	"golang.org/x/oauth2"
)

type googleHTTP func(*http.Request) (*http.Response, error)

func (f googleHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDashboardGoogleConsent(t *testing.T) {
	const origin = "https://aloop.example"
	const callback = origin + personal.GoogleCallback
	const gmail = "https://www.googleapis.com/auth/gmail.readonly"
	const drive = "https://www.googleapis.com/auth/drive.readonly"
	const calendar = "https://www.googleapis.com/auth/calendar.events.readonly"
	const app = `{"web":{"client_id":"app","client_secret":"app-secret","redirect_uris":["` + callback + `"]}}`
	dir := t.TempDir()
	path := filepath.Join(dir, "grant.json")
	inbox, err := aloop.OpenInbox(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	var challenge string
	granted := gmail + " " + drive + " " + calendar
	exchanges := 0
	client := &http.Client{Transport: googleHTTP(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Host {
		case "oauth2.googleapis.com":
			if r.FormValue("code") != "fixture" || r.FormValue("client_secret") != "app-secret" || r.FormValue("redirect_uri") != callback || challenge == "" || oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != challenge {
				t.Fatal("invalid authorization code exchange")
			}
			exchanges++
			fmt.Fprintf(w, `{"access_token":"access","refresh_token":"refresh-private","token_type":"Bearer","expires_in":3600,"scope":%q}`, granted)
		case "gmail.googleapis.com":
			if r.URL.Path != "/gmail/v1/users/me/profile" || r.Header.Get("Authorization") != "Bearer access" {
				t.Fatal("invalid Gmail profile request")
			}
			fmt.Fprint(w, `{"emailAddress":"user@example.com","historyId":"100"}`)
		default:
			t.Fatalf("unexpected request host %s", r.URL.Host)
		}
		return w.Result(), nil
	})}
	open := func() *personal.GoogleConnection {
		g, err := personal.OpenGoogleConnection(t.Context(), app, callback, path, client)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	connection := open()
	worker, err := backend.NewAPI(origin, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := aloop.New(inbox, "Assist", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	agent = agent.WithMemory(connection.MemoryScope).WithUserContext(connection.UserContext)
	handler, err := console.New(inbox, console.Config{Password: "test", Google: connection, Memory: agent.MemorySnapshot})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, origin+"/login", strings.NewReader("password=test"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Accept", "text/html")
	signIn := httptest.NewRecorder()
	handler.ServeHTTP(signIn, login)
	if signIn.Code != http.StatusSeeOther || len(signIn.Result().Cookies()) != 1 {
		t.Fatal("expected a dashboard session for Google consent")
	}
	session := signIn.Result().Cookies()[0]
	request := func(method, path, from, form string, auth bool, c *http.Cookie) *http.Response {
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if auth {
			r.AddCookie(session)
		}
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result()
	}
	for _, method := range []string{"POST", "GET"} {
		path := "/oauth/google/connect"
		if method == "GET" {
			path = personal.GoogleCallback + "?code=fixture&state=expired"
		}
		r := httptest.NewRequest(method, origin+path, nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?next=%2Fchat" || exchanges != 0 {
			t.Fatalf("unauthenticated Google navigation: %d, %q", w.Code, w.Header().Get("Location"))
		}
	}
	for _, tc := range []struct {
		from string
		auth bool
		want int
	}{{origin, false, 401}, {"https://other.example", true, 403}} {
		r := request("POST", "/oauth/google/connect", tc.from, "", tc.auth, nil)
		if r.StatusCode != tc.want || len(r.Cookies()) != 0 {
			t.Fatal("untrusted consent initiation was accepted")
		}
	}
	start := func(withDrive, withCalendar bool) (string, *http.Cookie) {
		form := url.Values{}
		want := gmail
		if withDrive {
			form.Set("drive", "on")
			want += " " + drive
		}
		if withCalendar {
			form.Set("calendar", "on")
			want += " " + calendar
		}
		r := request("POST", "/oauth/google/connect", origin, form.Encode(), true, nil)
		loc, err := r.Location()
		if err != nil || r.StatusCode != 303 || loc.Host != "accounts.google.com" {
			t.Fatal("missing Google consent redirect")
		}
		q := loc.Query()
		challenge = q.Get("code_challenge")
		if q.Get("scope") != want || q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != callback {
			t.Fatal("incorrect Google consent parameters")
		}
		c := r.Cookies()[0]
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Value == "" || c.Value != q.Get("state") {
			t.Fatal("consent is not bound to browser session")
		}
		return personal.GoogleCallback + "?code=fixture&state=" + url.QueryEscape(c.Value), c
	}
	if r := request("POST", "/chat", origin, "message=%2Fconnect", true, nil); r.Header.Get("Location") != "/chat?connect=google" {
		t.Fatal("expected /connect to open the Google choices")
	}
	chat := func(path string) string {
		r := request("GET", path, "", "", true, nil)
		defer r.Body.Close()
		page, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("request to %s returned %d, %v", path, r.StatusCode, err)
		}
		return string(page)
	}
	if page := chat("/chat"); !strings.Contains(page, "Connect with Google") || !strings.Contains(page, `id="connections" open`) {
		t.Fatal("missing Google setup in empty Chat")
	}
	cancel, cookie := start(false, false)
	cancel = strings.Replace(cancel, "code=fixture", "error=access_denied", 1)
	if r := request("GET", cancel, "", "", true, cookie); r.Header.Get("Location") != "/chat?google=cancelled" || exchanges != 0 || !strings.Contains(chat(r.Header.Get("Location")), "authorization was cancelled") {
		t.Fatal("cancelled consent did not return to Chat")
	}
	pathAndQuery, c := start(true, true)
	for _, tc := range []struct {
		cookie *http.Cookie
		auth   bool
		want   int
	}{{c, false, 401}, {nil, true, 400}} {
		r := request("GET", pathAndQuery, "", "", tc.auth, tc.cookie)
		if r.StatusCode != tc.want || exchanges != 0 {
			t.Fatal("unbound callback was accepted")
		}
	}
	r := request("GET", pathAndQuery, "", "", true, c)
	if r.Header.Get("Location") != "/chat?google=connected" || exchanges != 1 {
		t.Fatal("grant was not accepted")
	}
	progress, err := agent.MemorySnapshot()
	if err != nil || progress.Initial == nil || progress.Initial.Stage != "queued" || strings.Join(progress.Initial.Sources, ",") != "Gmail,Google Docs,Google Calendar" {
		t.Fatalf("learning not queued after consent: %+v %v", progress, err)
	}
	if r = request("GET", pathAndQuery, "", "", true, c); r.StatusCode != 400 || exchanges != 1 {
		t.Fatal("callback was replayed")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("grant requires a private file")
	}
	if email, docs, events := open().Status(); email != "user@example.com" || !docs || !events {
		t.Fatal("account did not survive restart")
	}
	if cursor, err := inbox.Cursor("gmail:user@example.com"); err != nil || !strings.HasPrefix(cursor, "100/") {
		t.Fatal("mail collection did not begin at consent")
	}
	if page := chat("/inbox?google=connected"); strings.Contains(page, "user@example.com") || strings.Contains(page, "/oauth/google/connect") || strings.Contains(page, "Getting ready") {
		t.Fatal("provider setup appeared in Signal inbox")
	}
	page := chat("/chat?google=connected")
	if !strings.Contains(page, "user@example.com") || strings.Contains(page, "refresh-private") || !strings.Contains(page, "Getting ready to learn about you") {
		t.Fatal("incorrect private connection status")
	}
	if !strings.Contains(page, `name="calendar" checked`) || !strings.Contains(page, "Gmail · Google Docs · Google Calendar") {
		t.Fatal("missing Calendar access on the reconnect form")
	}
	if history, err := inbox.ChatMessages("", 1); err != nil || len(history) != 0 {
		t.Fatal("connection setup entered chat history")
	}
	granted = drive
	pathAndQuery, c = start(false, false)
	r = request("GET", pathAndQuery, "", "", true, c)
	if r.Header.Get("Location") != "/chat?google=failed" || !strings.Contains(chat(r.Header.Get("Location")), "Could not connect") {
		t.Fatal("accepted a grant without Gmail access")
	}
	if _, docs, events := connection.Status(); !docs || !events {
		t.Fatal("unsuccessful consent replaced the working grant")
	}
	granted = gmail + " " + calendar
	pathAndQuery, c = start(true, false)
	request("GET", pathAndQuery, "", "", true, c)
	if email, docs, events := open().Status(); email == "" || docs || events {
		t.Fatal("enabled ungranted Drive or unrequested Calendar access")
	}
	pathAndQuery, c = start(false, true)
	request("GET", pathAndQuery, "", "", true, c)
	progress, err = agent.MemorySnapshot()
	if err != nil || progress.Initial == nil || strings.Join(progress.Initial.Sources, ",") != "Gmail,Google Calendar" {
		t.Fatalf("unexpected sources after reconnect: %+v %v", progress, err)
	}
	if _, docs, events := open().Status(); docs || !events {
		t.Fatal("Calendar access should be independent of Drive")
	}
	granted = gmail + " " + drive
	pathAndQuery, c = start(true, true)
	request("GET", pathAndQuery, "", "", true, c)
	if _, docs, events := open().Status(); !docs || events {
		t.Fatal("enabled Calendar without user consent")
	}
}
