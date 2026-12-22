package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/console"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	testToken     = "synthetic-session-token-123456789"
	testPublisher = "synthetic-artifact-publisher-123456789"
	testOrigin    = "https://aloop.example"
)

type object = map[string]any

func testInbox(t *testing.T) *aloop.Inbox {
	t.Helper()
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inbox.Close() })
	return inbox
}

type session struct {
	t      *testing.T
	client *mcp.ClientSession
}

func connectMCP(t *testing.T, inbox *aloop.Inbox, guidance string, origins map[string]string) session {
	t.Helper()
	web := console.Config{Password: "test-password", Memory: func() (aloop.MemorySnapshot, error) {
		return aloop.MemorySnapshot{Enabled: true, Facts: []aloop.Memory{{Text: "owner-private-fact"}}}, nil
	}}
	if origins != nil {
		store, err := console.OpenArtifacts(filepath.Join(t.TempDir(), "artifacts"), testPublisher, origins)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		web.Artifacts = store
	}
	handler, err := console.New(inbox, web)
	if err != nil {
		t.Fatal(err)
	}
	var publisher *artifactPublisher
	if web.Artifacts != nil {
		publisher = &artifactPublisher{handler, testPublisher, testOrigin, origins}
	}
	cfg := mcpConfig{PublicOrigin: testOrigin, SharedContext: guidance}
	server := httptest.NewServer(cfg.mount(handler, testToken, inbox, publisher))
	t.Cleanup(server.Close)
	transport := &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: googleHTTP(func(r *http.Request) (*http.Response, error) {
			req := r.Clone(r.Context())
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err == nil && resp.Header.Get("Mcp-Session-Id") != "" {
				t.Error("unexpected session state")
			}
			return resp, err
		})},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return session{t, cs}
}

func (s session) tools() []string {
	s.t.Helper()
	list, err := s.client.ListTools(s.t.Context(), nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.noPrivateData(list)
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func (s session) call(name string, args object, want string) string {
	s.t.Helper()
	if args == nil {
		args = object{}
	}
	result, err := s.client.CallTool(s.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError != (want == "error") || (!result.IsError && !strings.Contains(text, want)) {
		s.t.Fatalf("%s: got %q, want %q", name, text, want)
	}
	s.noPrivateData(result)
	return text
}

func (s session) noPrivateData(value any) {
	s.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, secret := range []string{testToken, testPublisher, "test-password", "owner-private", "upstream.example.com"} {
		if strings.Contains(string(data), secret) {
			s.t.Fatal("private data exposed")
		}
	}
}

func (s session) unavailable(name string, args object) {
	s.t.Helper()
	_, err := s.client.CallTool(s.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		s.t.Fatalf("%s should be unregistered, got %v", name, err)
	}
	s.noPrivateData(err.Error())
}

func TestMCPAuth(t *testing.T) {
	cfg := mcpConfig{PublicOrigin: testOrigin}
	if err := cfg.validate(":8080", testToken, "password", testPublisher); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "short", testPublisher, testToken + "\n", testToken + " space"} {
		if cfg.validate(":8080", bad, "password", testPublisher) == nil {
			t.Fatal("accepted invalid bearer")
		}
	}
	if cfg.validate("", testToken, "password", "") == nil || cfg.validate(":8080", testToken, testToken, "") == nil || cfg.validate(":8080", testToken, "", "") == nil {
		t.Fatal("missing listener or independent password")
	}
	for _, origin := range []string{"", "http://example.com", "https://user@example.com", testOrigin + "/", testOrigin + "?key=abc"} {
		if (mcpConfig{PublicOrigin: origin}).validate(":8080", testToken, "password", "") == nil {
			t.Fatal("accepted invalid origin")
		}
	}
	if (mcpConfig{PublicOrigin: testOrigin, SharedContext: strings.Repeat("x", 8193)}).validate(":8080", testToken, "password", "") == nil {
		t.Fatal("accepted oversized context")
	}
	handler := cfg.mount(http.NotFoundHandler(), testToken, testInbox(t), nil)
	for _, tc := range []struct {
		auth, origin, query string
		code                int
	}{
		{"", "", "", 401}, {"Basic YWJj", "", "", 401}, {"Bearer " + testPublisher, "", "", 401}, {"Bearer test-password", "", "", 401},
		{"Bearer " + testToken, "null", "", 403}, {"Bearer " + testToken, testOrigin, "", 403}, {"Bearer " + testToken, "", "?token=bad", 403},
		{"duplicate", "", "", 401},
	} {
		r := httptest.NewRequest("POST", "/mcp"+tc.query, strings.NewReader("invalid"))
		r.Header.Set("Authorization", tc.auth)
		if tc.auth == "duplicate" {
			r.Header["Authorization"] = []string{"Bearer " + testToken, "other"}
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("status %d, want %d", w.Code, tc.code)
		}
	}
}

func TestMCPSessionContext(t *testing.T) {
	i := testInbox(t)
	if err := i.Append(aloop.Entry{ID: "owner-private-mail", Ref: "owner-private-ref", Source: "email", Summary: "owner-private-summary"}); err != nil {
		t.Fatal(err)
	}
	if err := i.SendChat("private", "owner-private-chat", ""); err != nil {
		t.Fatal(err)
	}
	if err := i.PublishNotification("private", "owner-private-update"); err != nil {
		t.Fatal(err)
	}
	const guidance = "Project guide at https://guide.example.com"
	s := connectMCP(t, i, guidance, map[string]string{"docs": "https://upstream.example.com"})
	if names := s.tools(); !slices.Equal(names, []string{"notify_owner", "publish_proxy", "publish_site", "session_context"}) {
		t.Fatal(names)
	}
	var out map[string]string
	text := s.call("session_context", nil, guidance)
	if json.Unmarshal([]byte(text), &out) != nil || len(out) != 1 || out["guidance"] != guidance {
		t.Fatal(text)
	}
	s.call("session_context", object{"source": "memory"}, "error")
	for _, name := range []string{"status", "inbox", "notifications", "chat_history", "chat_send", "chat_actions", "chat_respond", "memory", "preferences", "schedules", "read_email", "search_gmail", "read_google_doc", "list_google_calendar_events", "create_task", "agora_send", "invoke_tool", "kelos_sessions"} {
		s.unavailable(name, object{})
	}
	s.unavailable("delete_artifact", object{"id": strings.Repeat("a", 32)})
}

func TestMCPOptionalTools(t *testing.T) {
	i := testInbox(t)
	s := connectMCP(t, i, "", nil)
	if names := s.tools(); !slices.Equal(names, []string{"notify_owner"}) {
		t.Fatal(names)
	}
	s.unavailable("session_context", object{})
	s.unavailable("publish_site", object{"request_id": "site", "files": []object{{"path": "index.html", "text": "hello"}}})
	s.unavailable("publish_proxy", object{"request_id": "proxy", "origin": "docs"})
	static := connectMCP(t, i, " ", map[string]string{})
	if names := static.tools(); !slices.Equal(names, []string{"notify_owner", "publish_site"}) {
		t.Fatal(names)
	}
	static.unavailable("publish_proxy", object{"request_id": "proxy", "origin": "docs"})
}

func TestMCPNotifyOwner(t *testing.T) {
	i := testInbox(t)
	s := connectMCP(t, i, "", nil)
	for range 2 {
		text := s.call("notify_owner", object{"request_id": "job-42", "message": "report ready"}, "delivered")
		if text != `{"delivered":true}` {
			t.Fatalf("unexpected acknowledgement %s", text)
		}
	}
	for _, args := range []object{
		{"request_id": "job-42", "message": "changed"},
		{"request_id": "another", "message": "send", "recipient": "other"},
		{"request_id": "another", "message": "send", "sources": []string{"private"}},
		{"request_id": "another", "message": strings.Repeat("x", 4097)},
		{"request_id": "another", "message": " "},
		{"request_id": "../bad", "message": "send"},
	} {
		s.call("notify_owner", args, "error")
	}
	history, err := i.ChatMessages("", 10)
	if err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}
	m := history[0]
	if m.Role != "notification" || m.Text != "Kelos Session (MCP)\n\nreport ready" || m.Pending || len(m.Sources) != 0 {
		t.Fatal(m)
	}
}

func TestMCPArtifacts(t *testing.T) {
	s := connectMCP(t, testInbox(t), "", map[string]string{"docs": "https://upstream.example.com"})
	site := object{"request_id": "site", "files": []object{{"path": "index.html", "text": "hello"}, {"path": "assets/logo.png", "base64": "AP8="}}}
	var result struct{ ID, URL string }
	text := s.call("publish_site", site, testOrigin+"/artifacts/")
	if json.Unmarshal([]byte(text), &result) != nil || result.URL != testOrigin+"/artifacts/"+result.ID {
		t.Fatal(text)
	}
	s.call("publish_site", site, result.ID)
	conflict := s.call("publish_site", object{"request_id": "site", "files": []object{{"path": "index.html", "text": "changed"}}}, "error")
	if !strings.Contains(conflict, "already used") {
		t.Fatal(conflict)
	}
	for j, file := range []object{{"path": "../index.html", "text": "bad"}, {"path": "index.html", "base64": "bad!"}, {"path": "index.html", "text": "a", "base64": "YQ=="}, {"path": "other", "text": "missing index"}} {
		s.call("publish_site", object{"request_id": fmt.Sprint(j), "files": []object{file}}, "error")
	}
	s.call("publish_proxy", object{"origin": "https://docs.example.com", "request_id": "bad"}, "error")
	s.call("publish_proxy", object{"origin": "docs", "request_id": "proxy"}, testOrigin+"/artifacts/")
	for j := range 30 {
		s.call("publish_proxy", object{"origin": "docs", "request_id": fmt.Sprintf("fill-%d", j)}, testOrigin+"/artifacts/")
	}
	retry := object{"origin": "docs", "request_id": "retry"}
	if got := s.call("publish_proxy", retry, "error"); !strings.Contains(got, "full") {
		t.Fatal(got)
	}
	s.unavailable("delete_artifact", object{"id": result.ID})
	s.call("publish_site", site, result.ID)
}
