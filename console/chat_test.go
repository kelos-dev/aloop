package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

func TestPrivateChat(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err = inbox.ImportNotification("seed", "Private <mail>", time.Now()); err != nil {
		t.Fatal(err)
	}
	handler := testConsole(t, inbox, Config{Password: "password"})
	request := func(method, path string, auth bool, origin string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://aloop.example"+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if auth {
			r.SetBasicAuth("aloop", "password")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	form := url.Values{"request": {"one"}, "message": {"What did it say?"}, "reply": {"note:seed"}}
	for _, method := range []string{"GET", "POST"} {
		w := request(method, "/chat", false, "", form)
		if w.Code != 401 || strings.Contains(w.Body.String(), "Private &lt;mail&gt;") {
			t.Fatalf("%s was not protected", method)
		}
	}
	if w := request("POST", "/chat", true, "https://other.example", form); w.Code != http.StatusForbidden {
		t.Fatal("allowed cross-site submission")
	}
	if w := request("GET", "/chat?reply=note:seed", true, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Private &lt;mail&gt;") || strings.Contains(w.Body.String(), "Cancel reply") || strings.Contains(w.Body.String(), "/chat?reply=") {
		t.Fatal("expected the notification in the ordinary chat view")
	}
	read := url.Values{"message": {"note:seed"}}
	if w := request("POST", "/chat/read", false, "", read); w.Code != http.StatusUnauthorized {
		t.Fatal("read position requires authentication")
	}
	if w := request("POST", "/chat/read", true, "https://other.example", read); w.Code != http.StatusForbidden {
		t.Fatal("allowed cross-site read update")
	}
	for range 2 {
		w := request("GET", "/chat", true, "", nil)
		if strings.Count(w.Body.String(), `class="unread-divider"`) != 1 || !strings.Contains(w.Body.String(), `data-message-id="note:seed" data-unread`) {
			t.Fatal("expected an unread notification across page fetches")
		}
	}
	if w := request("POST", "/chat/read", true, "", read); w.Code != http.StatusNoContent {
		t.Fatalf("mark read returned %d", w.Code)
	}
	if w := request("GET", "/chat", true, "", nil); strings.Contains(w.Body.String(), `class="unread-divider"`) || strings.Contains(w.Body.String(), "data-unread") {
		t.Fatal("read notification still shows as new")
	}
	for range 2 {
		if w := request("POST", "/chat", true, "https://aloop.example", form); w.Code != 303 {
			t.Fatalf("send returned %d", w.Code)
		}
	}
	messages, err := inbox.ChatMessages("", 10)
	if err != nil || len(messages) != 2 || !messages[1].Pending || messages[1].ReplyTo != "" {
		t.Fatalf("unexpected conversation %#v %v", messages, err)
	}
	for _, id := range []string{"missing", "user:one"} {
		if w := request("POST", "/chat/read", true, "", url.Values{"message": {id}}); w.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid read position %q", id)
		}
	}
	form.Set("reply", "missing")
	form.Set("request", "two")
	if w := request("POST", "/chat", true, "https://aloop.example", form); w.Code != 400 {
		t.Fatal("accepted a nonexistent reply target")
	}
}

func TestSendFromUnreadBacklog(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	for n := range 60 {
		if err := inbox.PublishNotification(strconv.Itoa(n), "Notification"); err != nil {
			t.Fatal(err)
		}
	}
	handler := testConsole(t, inbox, Config{Password: "password"})
	session := sessionRequest(handler, "POST", "/login", url.Values{"password": {"password"}}, nil, "").Result().Cookies()[0]
	form := url.Values{"request": {"question"}, "message": {"What is new?"}}
	send := sessionRequest(handler, "POST", "/chat", form, session, "")
	location, err := send.Result().Location()
	if err != nil || send.Code != http.StatusSeeOther {
		t.Fatalf("send returned %d, location %v: %v", send.Code, location, err)
	}
	page := sessionRequest(handler, "GET", location.RequestURI(), nil, session, "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-message-id="user:question"`) || strings.Contains(page.Body.String(), `href="/chat?after=`) {
		t.Fatal("expected the sent question on the latest page")
	}
}

type chatAnswer string

func (answer chatAnswer) Complete(context.Context, string, any) (json.RawMessage, error) {
	return json.RawMessage(answer), nil
}

func TestQueuedAnswersQuoteTheirQuestions(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	guide := "[Guide](https://example.org/" + strings.Repeat("a", 140) + ")"
	for id, q := range map[string]string{"guide": guide, "followup": "Second question"} {
		if err = inbox.SendChat(id, q, ""); err != nil {
			t.Fatal(err)
		}
	}
	worker := chatAnswer(`{"answer":"Confirmed."}`)
	a, err := aloop.New(inbox, "Answer questions", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var v view
	if err = v.loadChat(inbox, nil); err != nil {
		t.Fatal(err)
	}
	if len(v.Chat) != 4 || len(v.Quotes) != 2 {
		t.Fatalf("expected two queued questions and two quoted answers, got %d messages and %d quotes", len(v.Chat), len(v.Quotes))
	}
	for _, m := range v.Chat {
		if m.Role == "assistant" {
			parent, err := inbox.ChatMessage(m.ReplyTo)
			if err != nil || v.Quotes[m.ID] != parent.Text {
				t.Fatalf("answer %q missing parent quote", m.ID)
			}
		}
	}
}

func TestAgentPreferencesPage(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	handler := testConsole(t, inbox, Config{Password: "password"})
	render := func(path string, signedIn bool) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			r.SetBasicAuth("aloop", "password")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Body.String()
	}
	if !strings.Contains(render("/preferences", true), "No saved preferences yet") {
		t.Fatal("missing empty preferences state")
	}
	worker := chatAnswer(`{"answer":"Saved.","preference_changes":[{"op":"add","text":"Include <deadlines> in the digest."}]}`)
	agent, err := aloop.New(inbox, "Manage email", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("digest", "Remember my deadline preference.", ""); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	const rule = "Include &lt;deadlines&gt; in the digest."
	if !strings.Contains(render("/preferences", true), rule) {
		t.Fatal("missing saved rule on preferences page")
	}
	chat := render("/chat", true)
	if strings.Contains(chat, rule) || !strings.Contains(chat, `href="/preferences"`) {
		t.Fatal("expected chat to link to the preferences page without listing rules")
	}
	if strings.Contains(render("/preferences", false), rule) || strings.Contains(render("/", false), rule) {
		t.Fatal("saved rule visible without authentication")
	}
}
