package console

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

const kelosList = `[
 {"name":"review","namespace":"sample","uid":"a","phase":"Ready","active":true,"pullRequest":{"url":"https://github.com/example/project/pull/12"}},
 {"name":"editor","displayName":"Editing","namespace":"sample","uid":"b","credentialName":"private","message":"private","phase":"Ready","active":true,"waitingForInput":true,"pullRequest":{"url":"https://github.com/example/project/pull/12","state":"Open"}},
 {"name":"docs","namespace":"sample","uid":"c","phase":"Suspended","pullRequest":{"url":"javascript:alert(1)"}},
 {"name":"editor-child","namespace":"sample","uid":"d","phase":"Ready","active":false,"pullRequest":{"url":"https://github.com/example/other/pull/12"}}
]`

func kelosDashboard(t *testing.T, cfg KelosConfig, upstream http.HandlerFunc) http.Handler {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer console-secret" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected upstream credentials")
		}
		upstream(w, r)
	}))
	t.Cleanup(server.Close)
	cfg.Origin, cfg.PublicOrigin, cfg.Namespace = server.URL, "https://kelos.example", "sample"
	k, err := NewKelos(cfg, "console-secret")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inbox.Close() })
	return testConsole(t, inbox, Config{Kelos: k, Password: "password"})
}

func TestKelosConfiguration(t *testing.T) {
	for _, cfg := range []struct{ origin, ns, token string }{
		{"http://example.org", "ns", "token"},
		{"https://user:pass@example.org", "ns", "token"},
		{"https://example.org/path", "ns", "token"},
		{"https://example.org?query", "ns", "token"},
		{"https://example.org", "../ns", "token"},
		{"https://example.org", "ns", ""},
		{"https://example.org", "ns", "a\nb"},
	} {
		if _, err := NewKelos(KelosConfig{Origin: cfg.origin, PublicOrigin: "https://kelos.example", Namespace: cfg.ns}, cfg.token); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
	for _, origin := range []string{"", "//example.org", "http://127.0.0.1", "https://user:pass@example.org", "https://example.org/path", "https://example.org?query", "https://example.org#fragment"} {
		if _, err := NewKelos(KelosConfig{Origin: "https://example.org", PublicOrigin: origin, Namespace: "ns"}, "token"); err == nil {
			t.Errorf("accepted browser origin %q", origin)
		}
	}
	k, err := NewKelos(KelosConfig{Origin: "https://example.org", PublicOrigin: "https://kelos.example", Namespace: "ns"}, "token")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if _, err := New(inbox, Config{Kelos: k}); err == nil {
		t.Fatal("enabled without a password")
	}
	h := testConsole(t, inbox, Config{Password: "password"})
	if sessionRequest(h, "GET", "/kelos", nil, nil, "").Code != 404 || strings.Contains(sessionRequest(h, "GET", "/", nil, nil, "").Body.String(), `href="/kelos"`) {
		t.Fatal("enabled by default")
	}
}

func TestKelosPrivateSnapshot(t *testing.T) {
	var lists, histories atomic.Int32
	h := kelosDashboard(t, KelosConfig{}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected %s", r.Method)
		}
		switch r.URL.RequestURI() {
		case "/api/sessions?namespace=sample":
			lists.Add(1)
			io.WriteString(w, kelosList)
		case "/api/sessions/sample/editor/history":
			histories.Add(1)
			if r.Header.Get("Upgrade") != "" || r.ContentLength != 0 {
				t.Error("unexpected history request")
			}
			const delivery = `<agora-message from="peer" from-name="Kelos Pod docs-0" id="m1" conversation="c1" participants="peer,editor" sequence="1" created-at="2026-01-12T11:10:15.000Z" truncated="false">Read &amp; review&#xA;&lt;script&gt;</agora-message>`
			json.NewEncoder(w).Encode(map[string]any{
				"events": []map[string]string{
					{"type": "user.message.steered", "text": "Earlier"},
					{"type": "user.message", "text": delivery},
					{"type": "tool.completed", "text": "private", "output": "private"},
					{"type": "assistant.delta", "text": "Looking <now>"},
				},
				"limited":      true,
				"historyState": map[string]any{"pendingTurn": map[string]string{"text": "Later"}, "activeTurnStarted": "2026-01-12T11:11:00Z"},
			})
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	target := "/kelos?session=editor"
	redirect := sessionRequest(h, "GET", target, nil, nil, "")
	if redirect.Code != 303 || lists.Load() != 0 {
		t.Fatal("unauthenticated access")
	}
	login := sessionRequest(h, "POST", "/login", url.Values{"password": {"password"}, "next": {target}}, nil, "")
	if login.Header().Get("Location") != target {
		t.Fatal("lost selection during sign-in")
	}
	cookie := login.Result().Cookies()[0]
	overview := sessionRequest(h, "GET", "/kelos?namespace=other", nil, cookie, "")
	if lists.Load() != 1 || histories.Load() != 0 || strings.Contains(overview.Body.String(), "Recent messages") || !strings.Contains(overview.Body.String(), "4 Sessions") {
		t.Fatal("overview must only load summaries")
	}
	resp := sessionRequest(h, "GET", target, nil, cookie, "")
	if resp.Code != 200 || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("dashboard status %d", resp.Code)
	}
	body := resp.Body.String()
	for _, want := range []string{"Waiting for input", "Working", "Idle", "Suspended", "Shared PR #12", "https://github.com/example/project/pull/12", "Kelos Pod docs-0", "Agora · unverified", "Recent history only", "Read &amp; review\n&lt;script&gt;", "12 Jan, 11:10 UTC", "Looking &lt;now&gt;", "Earlier", "Later", "Turn started"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(body, "Shared PR #12") != 1 || strings.Index(body, "Looking") > strings.Index(body, "Earlier") {
		t.Error("wrong association or page order")
	}
	for _, bad := range []string{"console-secret", "private", "agora-message", "javascript:", "<script>", "k-compose", "data-uid", `data-action="suspend"`} {
		if strings.Contains(body, bad) {
			t.Errorf("exposed %q", bad)
		}
	}
	for _, name := range []string{"docs", "missing", "..%2Fadmin"} {
		sessionRequest(h, "GET", "/kelos?session="+name, nil, cookie, "")
	}
	if histories.Load() != 1 {
		t.Fatal("unexpected control or connection")
	}
}

func TestKelosSessionLinks(t *testing.T) {
	h := kelosDashboard(t, KelosConfig{}, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[
			{"name":"edit.v1","displayName":"Draft","namespace":"sample","phase":"Suspended","consoleURL":"https://untrusted.example","pullRequest":{"url":"https://github.com/example/project/pull/42/"}},
			{"name":"review","namespace":"sample","phase":"Pending","pullRequest":{"url":"https://github.com.untrusted.example/example/project/pull/42"}},
			{"name":"docs","namespace":"sample","phase":"Pending"}
		]`)
	})
	req := httptest.NewRequest("GET", "/kelos?session=edit.v1&namespace=ignored&public_origin=https://untrusted.example", nil)
	req.SetBasicAuth("aloop", "password")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	body := res.Body.String()
	for link, count := range map[string]int{
		"/kelos?session=review#detail":                             1,
		"https://kelos.example/namespaces/sample/sessions/edit.v1": 2,
		"https://kelos.example/namespaces/sample/sessions/review":  1,
		"https://kelos.example/namespaces/sample/sessions/docs":    1,
		"https://github.com/example/project/pull/42":               2,
	} {
		if got := strings.Count(body, `href="`+link+`"`); got != count {
			t.Errorf("got %d links to %s, want %d", got, link, count)
		}
	}
	if strings.Count(body, `data-pr=`) != 1 || !strings.Contains(body, `data-pr="#42"`) {
		t.Error("expected only the validated PR number in the Session filter")
	}
	if strings.Contains(body, "untrusted.example") || strings.Contains(body, "console-secret") || strings.Contains(body, "127.0.0.1") {
		t.Error("exposed untrusted link or private Console configuration")
	}
}

func TestKelosReadOnly(t *testing.T) {
	for _, value := range []string{"false", "true"} {
		dec := json.NewDecoder(strings.NewReader(`{"origin":"https://console.example","public_origin":"https://public.example","namespace":"sample","manage":` + value + `}`))
		dec.DisallowUnknownFields()
		var cfg KelosConfig
		if err := dec.Decode(&cfg); err != nil {
			t.Fatal(err)
		}
		if _, err := NewKelos(cfg, "console-secret"); (err != nil) != (value == "true") {
			t.Errorf("manage=%s: %v", value, err)
		}
	}
	h := kelosDashboard(t, KelosConfig{}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/api/sessions?namespace=sample" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		io.WriteString(w, kelosList)
	})
	for _, path := range []string{"editor/messages", "editor/suspend", "docs/resume", "editor/read"} {
		r := httptest.NewRequest("POST", "/kelos/"+path, strings.NewReader(`{"uid":"b","text":"Hello"}`))
		r.SetBasicAuth("aloop", "password")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s got %d", path, w.Code)
		}
	}
	for _, target := range []string{"/kelos?manage=true", "/kelos?session=docs&manage=true", "/assets/kelos.js"} {
		r := httptest.NewRequest("GET", target, nil)
		r.SetBasicAuth("aloop", "password")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s status %d", target, w.Code)
		}
		for _, bad := range []string{"data-action=", "k-compose", "fetch(", "Resume</button>", "Suspend</button>", "Send</button>"} {
			if strings.Contains(w.Body.String(), bad) {
				t.Errorf("%s contains %q", target, bad)
			}
		}
	}
}

func TestKelosMessages(t *testing.T) {
	input := "[Message from console]\nFirst\n\nSecond\n\n" +
		`<agora-message from="team" id="1" conversation="c" truncated="true">A &amp; B</agora-message>` + "\n\n" +
		"<agora-message from=\"peer\" id=\"2\" conversation=\"c\">A &a\n… history item truncated …\np;</agora-message>"
	messages := kelosUserMessages(input, time.Time{}, true)
	if len(messages) != 3 || messages[0].Sender != "console · unverified" || messages[0].Body != "First\n\nSecond" ||
		messages[1].Sender != "team" || !messages[1].Truncated || !messages[1].Queued || messages[1].Body != "A & B" ||
		messages[2].Handle != "" || strings.Contains(messages[2].Body, "conversation") {
		t.Fatalf("unexpected messages %+v", messages)
	}
}

func TestKelosUpstreamFailures(t *testing.T) {
	for _, tc := range []struct{ list, want string }{
		{`[]`, "No sessions"},
		{`[{"namespace":"other","name":"secret"}]`, "Sessions unavailable"},
		{`[{"namespace":"sample","name":"../secret"}]`, "Sessions unavailable"},
		{"redirect", "Sessions unavailable"},
		{kelosList, "Messages unavailable"},
	} {
		h := kelosDashboard(t, KelosConfig{}, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sessions":
				if tc.list == "redirect" {
					http.Redirect(w, r, "/secret", 302)
					return
				}
				io.WriteString(w, tc.list)
			case "/api/sessions/sample/editor/history":
				http.Error(w, "secret", 404)
			default:
				t.Errorf("unexpected request %s", r.URL)
			}
		})
		req := httptest.NewRequest("GET", "/kelos?session=editor", nil)
		req.SetBasicAuth("aloop", "password")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if body := w.Body.String(); !strings.Contains(body, tc.want) || strings.Contains(body, "secret") {
			t.Errorf("expected %q without upstream details", tc.want)
		}
	}
}

func TestKelosQueuedSenders(t *testing.T) {
	messages := kelosUserMessages("Prompt\n\n[Message from console]\nA\n\nB\n\n[Message from agent:bot]\nC", time.Time{}, true)
	if len(messages) != 3 || messages[0].Body != "Prompt" || messages[0].Sender != "User" ||
		messages[1].Sender != "console · unverified" || messages[1].Body != "A\n\nB" ||
		messages[2].Sender != "agent:bot · unverified" || messages[2].Body != "C" {
		t.Fatalf("unexpected messages %+v", messages)
	}
}

func TestKelosReportingLines(t *testing.T) {
	var v kelosView
	err := json.Unmarshal([]byte(`[
		{"name":"worker","uid":"w","section":"code"},
		{"name":"second","uid":"s2","section":"design"},
		{"name":"lead","uid":"l","section":"planning"},
		{"name":"first","uid":"s1","section":"docs"},
		{"name":"peer","uid":"p"},
		{"name":"other","uid":"o"},
		{"name":"independent","uid":"i"},
		{"name":"lead-worker","uid":"standalone"},
		{"name":"missing","uid":"m"},
		{"name":"self","uid":"self"},
		{"name":"left","uid":"a"},
		{"name":"right","uid":"b"},
		{"name":"child","uid":"c"}
	]`), &v.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	v.reportingLines("second", map[string]string{
		"w": "s2", "s2": "s1", "s1": "l", "p": "l", "i": "o", "m": "gone", "self": "self", "a": "b", "b": "a", "c": "b",
	})
	if !v.Reporting || len(v.Roots) != 7 || v.Selected == nil {
		t.Fatalf("unexpected roots or selection: %v", v.Roots)
	}
	managers := v.Selected.Managers()
	if len(managers) != 2 || managers[0].Name != "lead" || managers[1].Name != "first" ||
		len(managers[0].Workers) != 2 || len(v.Selected.Workers) != 1 || v.Selected.Workers[0].Name != "worker" {
		t.Fatal("lost the immediate reporting chain")
	}
	seen := map[string]bool{}
	var visit func(*kelosNode)
	visit = func(n *kelosNode) {
		if seen[n.Name] {
			t.Fatalf("duplicate node %s", n.Name)
		}
		seen[n.Name] = true
		switch n.Name {
		case "missing":
			if n.Manager != nil || n.Issue != "Manager not shown" {
				t.Error("missing manager")
			}
		case "self", "left", "right":
			if n.Manager != nil || n.Issue != "Circular reporting line" {
				t.Errorf("cyclic node %s", n.Name)
			}
		case "lead-worker":
			if n.Manager != nil {
				t.Error("assumed a manager from the name")
			}
		case "independent":
			if n.Manager == nil || n.Manager.Name != "other" {
				t.Error("lost second team")
			}
		}
		for _, w := range n.Workers {
			visit(w)
		}
	}
	for _, root := range v.Roots {
		visit(root)
	}
	if len(seen) != len(v.Sessions) {
		t.Fatalf("lost Sessions: %v", seen)
	}
}

func TestKelosCanceledRequest(t *testing.T) {
	k, err := NewKelos(KelosConfig{Origin: "https://console.example", PublicOrigin: "https://kelos.example", Namespace: "sample"}, "console-secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := k.sessions(ctx); err != context.Canceled {
		t.Fatalf("canceled list: %v", err)
	}
	if _, err := k.history(ctx, kelosSession{Name: "editor"}); err != context.Canceled {
		t.Fatalf("canceled history: %v", err)
	}
}

func TestKelosSessionUsage(t *testing.T) {
	h := kelosDashboard(t, KelosConfig{}, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[
   {"namespace":"sample","name":"small","usage":{"costUSD":"0.000125000","inputTokens":123,"outputTokens":0}},
   {"namespace":"sample","name":"free","usage":{"costUSD":"0","outputTokens":17}},
   {"namespace":"sample","name":"codex","usage":{"inputTokens":0}},
   {"namespace":"sample","name":"absent"},
   {"namespace":"sample","name":"partial","usage":{"costUSD":"125m","inputTokens":-5,"outputTokens":89}},
   {"namespace":"sample","name":"invalid","usage":{"costUSD":1,"inputTokens":"bad"}}
  ]`)
	})
	req := httptest.NewRequest("GET", "/kelos", nil)
	req.SetBasicAuth("aloop", "password")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	body := res.Body.String()
	for _, want := range []string{"$0.000125</strong>", "$0.00</strong>", "123 in · 0 out", "17 out", "0 in", "89 out"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("expected exactly one %q", want)
		}
	}
	if strings.Count(body, "Cost unavailable") != 4 || strings.Contains(body, "-5 in") {
		t.Error("incorrect usage for missing or invalid counters")
	}
}

func TestKelosHistoryLimits(t *testing.T) {
	for _, response := range []string{
		`{"events":[]}`, `{"limited":false,"historyState":{}}`,
		`{"events":[],"limited":false,"historyState":{}}` + strings.Repeat(" ", 1<<20),
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, response) }))
		k, err := NewKelos(KelosConfig{Origin: server.URL, PublicOrigin: "https://site.example", Namespace: "sample"}, "token")
		if err != nil {
			t.Fatal(err)
		}
		_, err = k.history(t.Context(), kelosSession{Name: "editor"})
		server.Close()
		if err == nil {
			t.Error("accepted incomplete or oversized history")
		}
	}
}
