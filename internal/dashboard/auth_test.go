package dashboard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

func sessionRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://dashboard.example"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Accept", "text/html")
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestRememberedSignIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	open := func() *aloop.Inbox {
		inbox, err := aloop.OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		return inbox
	}
	inbox := open()
	defer func() { inbox.Close() }()
	if err := inbox.ImportNotification("sample", "Original notification", time.Now()); err != nil {
		t.Fatal(err)
	}
	handler := Handler(inbox, nil, time.UTC, "09:00", "my password", nil, nil)
	target := "/chat?reply=note%3Asample"
	start := sessionRequest(handler, "GET", target, nil, nil, "")
	if start.Code != 303 || start.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("browser navigation: %d %v", start.Code, start.Header())
	}
	login := sessionRequest(handler, "GET", start.Header().Get("Location"), nil, nil, "")
	if login.Code != 200 || !strings.Contains(login.Body.String(), "Keep me signed in on this device") || strings.Contains(login.Body.String(), "Original notification") {
		t.Fatal("missing private sign-in form")
	}
	form := url.Values{"password": {"wrong"}, "remember": {"on"}, "next": {target}}
	wrong := sessionRequest(handler, "POST", "/login", form, nil, "")
	retry := sessionRequest(handler, "GET", wrong.Header().Get("Location"), nil, nil, "")
	if len(wrong.Result().Cookies()) != 0 || !strings.Contains(retry.Body.String(), "Incorrect dashboard password") {
		t.Fatal("invalid password did not return to the sign-in form")
	}
	form.Set("password", "my password")
	signIn := func() *http.Cookie {
		t.Helper()
		w := sessionRequest(handler, "POST", "/login", form, nil, "")
		cookies := w.Result().Cookies()
		if w.Code != 303 || w.Header().Get("Location") != target+"#compose" || len(cookies) != 1 {
			t.Fatalf("login response: %d, %q, %d cookies", w.Code, w.Header().Get("Location"), len(cookies))
		}
		c := cookies[0]
		if c.Name != "__Host-aloop-session" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
			t.Fatal("invalid proxied HTTPS cookie settings")
		}
		return c
	}
	remembered := signIn()
	if remembered.MaxAge != 30*24*3600 || time.Until(remembered.Expires) < 29*24*time.Hour {
		t.Fatal("incorrect persistent lifetime")
	}
	form.Del("remember")
	temporary := signIn()
	if temporary.MaxAge != 0 || !temporary.Expires.IsZero() || temporary.Value == remembered.Value {
		t.Fatal("expected an independent browser-session cookie")
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox = open()
	handler = Handler(inbox, nil, time.UTC, "09:00", "my password", nil, nil)
	page := sessionRequest(handler, "GET", target, nil, remembered, "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Original notification") || !strings.Contains(page.Body.String(), "Sign out") {
		t.Fatal("did not restore the notification after restart")
	}
	chat := url.Values{"request": {"test"}, "message": {"What changed?"}, "reply": {"note:sample"}}
	post := sessionRequest(handler, "POST", "/chat", chat, remembered, "https://dashboard.example")
	if post.Code != 303 {
		t.Fatalf("session-authenticated chat returned %d", post.Code)
	}
	for _, path := range []string{"/login", "/logout"} {
		w := sessionRequest(handler, "POST", path, form, remembered, "https://another.example")
		if w.Code != 403 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("cross-site %s returned %d", path, w.Code)
		}
	}
	logout := sessionRequest(handler, "POST", "/logout", nil, remembered, "")
	if logout.Code != 303 || len(logout.Result().Cookies()) != 1 || logout.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout did not clear the device cookie")
	}
	if w := sessionRequest(handler, "GET", target, nil, remembered, ""); w.Code != 303 {
		t.Fatal("server accepted revoked token")
	}
	if w := sessionRequest(handler, "GET", target, nil, temporary, ""); w.Code != 200 {
		t.Fatal("revoked another device")
	}
	for _, password := range []string{"replacement", ""} {
		h := Handler(inbox, nil, time.UTC, "09:00", password, nil, nil)
		w := sessionRequest(h, "GET", target, nil, temporary, "")
		if w.Code == 200 || strings.Contains(w.Body.String(), "Original notification") {
			t.Fatal("session survived password rotation or disabling the dashboard")
		}
	}
}

func TestSignInDestinationsAndLocalCookie(t *testing.T) {
	for _, raw := range []string{"https://elsewhere.example/chat", "//elsewhere.example/chat", "/logout", "/chat/anything", "/\\elsewhere.example"} {
		if got := signInTarget(raw).String(); got != "/chat" {
			t.Fatalf("unexpected destination %q for %q", got, raw)
		}
	}
	for _, tc := range []struct {
		address string
		secure  bool
	}{
		{"http://localhost:8080/chat", false}, {"http://127.0.0.1:8080/chat", false}, {"http://[::1]:8080/chat", false},
		{"http://dashboard.example/chat", true}, {"https://localhost:8080/chat", true},
	} {
		r := httptest.NewRequest("GET", tc.address, nil)
		if got := sessionCookie(r).Secure; got != tc.secure {
			t.Errorf("Secure on %s: %v", tc.address, got)
		}
	}
}

func TestSignInAndSendAfterRevocation(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	const original = "Private notification content"
	if err := inbox.ImportNotification("original", original, time.Now()); err != nil {
		t.Fatal(err)
	}
	handler := Handler(inbox, nil, time.UTC, "09:00", "password", nil, nil)
	session := sessionRequest(handler, "POST", "/login", url.Values{"password": {"password"}}, nil, "").Result().Cookies()[0]
	sessionRequest(handler, "POST", "/logout", nil, session, "")
	draft := url.Values{"request": {"saved-turn"}, "reply": {"note:original"}, "message": {"Please explain <this>."}}
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://dashboard.example/chat", strings.NewReader(draft.Encode()))
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(session)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, password := range []string{"", "wrong"} {
		if password != "" {
			draft.Set("password", password)
		}
		w := post()
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "Please explain &lt;this&gt;.") || !strings.Contains(body, `value="note:original"`) || !strings.Contains(body, `value="saved-turn"`) || strings.Contains(body, original) || len(w.Result().Cookies()) != 0 {
			t.Fatalf("draft was not preserved privately; status %d", w.Code)
		}
		if (password != "") != strings.Contains(body, "Incorrect dashboard password") {
			t.Fatal("unexpected sign-in error")
		}
		if _, err := inbox.ChatMessage("user:saved-turn"); err != aloop.ErrChatMessage {
			t.Fatalf("unauthenticated draft lookup: %v", err)
		}
	}
	draft.Set("password", "password")
	draft.Set("remember", "on")
	w := post()
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/chat#compose" || len(cookies) != 1 || cookies[0].MaxAge != int(rememberedLifetime.Seconds()) {
		t.Fatalf("sign in and send: %d", w.Code)
	}
	session = cookies[0]
	if w := post(); w.Code != http.StatusSeeOther {
		t.Fatalf("repeated form: %d", w.Code)
	}
	messages, err := inbox.ChatMessages("", 10)
	if err != nil || len(messages) != 2 || messages[1].Text != draft.Get("message") || messages[1].ReplyTo != "note:original" || !messages[1].Pending {
		t.Fatalf("unexpected queued reply: %v, %v", messages, err)
	}
}
