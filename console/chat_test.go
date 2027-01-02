package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func TestChatScriptVersion(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	handler := testConsole(t, inbox, Config{Password: "password"})
	session := sessionRequest(handler, "POST", "/login", url.Values{"password": {"password"}}, nil, "").Result().Cookies()[0]
	page := sessionRequest(handler, "GET", "/chat", nil, session, "")
	script := sessionRequest(handler, "GET", "/assets/chat.js", nil, nil, "")
	digest := sha256.Sum256(script.Body.Bytes())
	src := "/assets/chat.js?v=" + hex.EncodeToString(digest[:8])
	if !strings.Contains(page.Body.String(), `src="`+src+`"`) {
		t.Fatalf("chat page missing script URL %q", src)
	}
	versioned := sessionRequest(handler, "GET", src, nil, nil, "")
	if versioned.Code != http.StatusOK || versioned.Body.String() != script.Body.String() {
		t.Fatal("versioned URL did not serve the chat script")
	}
}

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

func TestMemorySourceInEarlierChat(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.SendChat("two&three", "I lead Indigo.", ""); err != nil {
		t.Fatal(err)
	}
	for n := range 60 {
		if err := inbox.PublishNotification(strconv.Itoa(n), "Notification"); err != nil {
			t.Fatal(err)
		}
	}
	handler := testConsole(t, inbox, Config{Password: "password"})
	session := sessionRequest(handler, "POST", "/login", url.Values{"password": {"password"}}, nil, "").Result().Cookies()[0]
	page := sessionRequest(handler, "GET", "/chat?source=user%3atwo%26three", nil, session, "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-message-id="user:two&amp;three"`) || !strings.Contains(page.Body.String(), `href="/chat?after=`) {
		t.Fatal("expected the source message and a link to later messages")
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

func TestInteractiveChat(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	var reads, calls int
	handler := testConsole(t, inbox, Config{Password: "test", InteractiveMessages: func() []aloop.InteractiveMessage {
		reads++
		if calls != 0 {
			return []aloop.InteractiveMessage{{ID: "digest", Text: "Digest started", Running: true}}
		}
		return []aloop.InteractiveMessage{{
			ID: "digest", Text: "Private <digest>", Details: []string{"Choose sources"},
			Choices: []aloop.ChatChoice{{ID: "calendar", Label: "Include <events>"}},
			Actions: []aloop.ChatAction{{ID: "send", Label: "Prepare", Run: func(ctx context.Context, choices []string) error {
				calls++
				if len(choices) != 1 || choices[0] != "calendar" {
					t.Errorf("unexpected choices %v", choices)
				}
				return nil
			}}},
		}}
	}})
	request := func(method, path string, auth bool, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://aloop.example"+path, strings.NewReader("calendar=on"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if auth {
			r.SetBasicAuth("aloop", "test")
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const action = "/chat/action?message=digest&action=send"
	request("GET", "/", true, "")
	request("GET", "/inbox", true, "")
	request("GET", "/chat", false, "")
	if request("POST", action, false, "").Code != 401 || request("POST", action, true, "https://other.example").Code != 403 || reads != 0 {
		t.Fatal("interactive messages must be private and same-origin")
	}
	body := request("GET", "/chat", true, "").Body.String()
	for _, want := range []string{"Private &lt;digest&gt;", "Choose sources", "Include &lt;events&gt;", "Prepare", "/chat/action?message=digest&amp;action=send"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if request("POST", action, true, "").Code != 204 || calls != 1 {
		t.Fatal("action did not run")
	}
	if body = request("GET", "/chat", true, "").Body.String(); !strings.Contains(body, "Digest started") || !strings.Contains(body, "data-running") || strings.Contains(body, "Prepare") {
		t.Fatal("expected the live result in place of the action")
	}
	if request("POST", action, true, "").Code != 409 || calls != 1 {
		t.Fatal("replayed a withdrawn action")
	}
	if history, err := inbox.ChatMessages("", 10); err != nil || len(history) != 0 {
		t.Fatal("interactive messages must not enter conversation history")
	}
}

func TestPrivateChatSteps(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.PublishNotification("notice", "A notification"); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("one", "When?", ""); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Password: "password"}
	handler := testConsole(t, inbox, cfg)
	session := sessionRequest(handler, "POST", "/login", url.Values{"password": {"password"}}, nil, "").Result().Cookies()[0]
	get := func(path string) *httptest.ResponseRecorder {
		return sessionRequest(handler, "GET", path, nil, session, "")
	}
	const path = "/chat/steps?question=user%3aone"
	if strings.Contains(get("/chat").Body.String(), "steps-link") || get(path).Code != http.StatusNotFound {
		t.Fatal("steps available while disabled")
	}

	inbox.EnableChatSteps()
	handler = testConsole(t, inbox, cfg)
	if body := get("/chat").Body.String(); strings.Count(body, path) != 1 || !strings.Contains(body, "Waiting for aloop") {
		t.Fatal("expected a Steps link for the pending question only")
	}
	if response := get(path); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Restarting Aloop") ||
		!strings.Contains(response.Body.String(), `class="panel steps steps-empty" data-running`) {
		t.Fatal("expected a refreshable empty state and restart notice for a pending question")
	}
	worker := chatAnswer(`{"answer":"[fake](https://example.invalid/) <script>alert(1)</script>"}`)
	a, err := aloop.New(inbox, "Secret prompt </pre><img src=x>", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithUserContext(func(context.Context) aloop.ContextSample {
		return aloop.ContextSample{Data: "</pre><script>mail & calendar</script>"}
	})
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempt := inbox.ChatSteps("user:one")
	for _, url := range []string{"/chat", "/chat?after=user%3aone"} {
		body := get(url).Body.String()
		if strings.Count(body, path) != 1 || !strings.Contains(body, `class="steps-link" aria-expanded="false"`) ||
			attempt.ID == "" || !strings.Contains(body, attempt.ID) || strings.Contains(body, "Secret prompt") ||
			strings.Contains(body, "mail &amp; calendar") || strings.Contains(body, "Waiting for aloop") {
			t.Fatal("expected a Steps link and an opaque ID without step content")
		}
	}
	signedOut := sessionRequest(handler, "GET", path, nil, nil, "")
	if signedOut.Code != http.StatusSeeOther || !strings.HasPrefix(signedOut.Header().Get("Location"), "/login?next=") || strings.Contains(signedOut.Body.String(), "Secret prompt") {
		t.Fatal("expected dashboard sign-in before serving steps")
	}
	response := get(path)
	body := response.Body.String()
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, "Secret prompt &lt;/pre&gt;&lt;img src=x&gt;") ||
		!strings.Contains(body, "&lt;/pre&gt;&lt;script&gt;mail &amp; calendar&lt;/script&gt;") ||
		!strings.Contains(body, "[fake](https://example.invalid/) &lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, `href="https://example.invalid/`) ||
		strings.Contains(body, "<script>") || strings.Contains(body, "data-running") || strings.Contains(body, "<details open") || !strings.Contains(body, "<details>") {
		t.Fatal("expected uncached, collapsed steps with escaped text")
	}
}
