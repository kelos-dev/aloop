package console

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKelosMessageCounts(t *testing.T) {
	var queries atomic.Int32
	agora := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/message-counts" || r.Header.Get("Authorization") != "Bearer counts-only" ||
			r.Header.Get("Cookie") != "" || r.Header.Get("Content-Type") != "application/json" ||
			string(body) != `{"descriptions":["Kelos Pod review-0","Kelos Pod editor-0","Kelos Pod docs-0","Kelos Pod editor-child-0"]}` {
			t.Errorf("unexpected count query %s %s %s", r.Method, r.URL, body)
		}
		io.WriteString(w, `{"agents":[
   {"handle":"agent-a","description":"Kelos Pod review-0"},
   {"handle":"agent-b","description":"Kelos Pod editor-0"},
   {"handle":"agent-c","description":"Kelos Pod docs-0"}
  ],"pairs":[
   {"sender":"agent-b","recipient":"agent-a","count":2},
   {"sender":"agent-a","recipient":"agent-c","count":3},
   {"sender":"agent-a","recipient":"agent-b","count":8}
  ]}`)
	}))
	defer agora.Close()
	h := kelosDashboard(t, KelosConfig{MessageCountsOrigin: agora.URL, MessageCountsToken: "counts-only"}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/api/sessions?namespace=sample":
			io.WriteString(w, kelosList)
		case "/api/sessions/sample/editor/history":
			const delivery = `<agora-message from=\"agent-a\" from-name=\"Kelos Pod review-0\" id=\"dup\" conversation=\"c\">A</agora-message>`
			io.WriteString(w, `{"events":[{"type":"user.message","text":"`+delivery+`\n`+delivery+`"}],"limited":false,"historyState":{}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	sessionRequest(h, "GET", "/kelos", nil, nil, "")
	if queries.Load() != 0 {
		t.Fatal("unauthenticated count query")
	}
	for _, path := range []string{"/kelos", "/kelos?session=editor&message_counts_origin=ignored"} {
		req := httptest.NewRequest("GET", path, nil)
		req.SetBasicAuth("aloop", "password")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		body := res.Body.String()
		for _, want := range []string{"3 of 4 Sessions matched by unverified Pod labels", "Unknown counts", "review to editor · 8 messages. editor to review · 2 messages.", "review to docs · 3 messages. docs to review · 0 messages."} {
			if strings.Count(body, want) != 1 {
				t.Errorf("expected one %q", want)
			}
		}
		for _, bad := range []string{"Workers of ", "editor-child to ", "agent-a", "counts-only", agora.URL} {
			if strings.Contains(body, bad) {
				t.Errorf("unexpected %q", bad)
			}
		}
	}
	if queries.Load() != 2 {
		t.Errorf("got %d queries for two snapshots", queries.Load())
	}
}

func TestKelosMessageCountsUnavailable(t *testing.T) {
	const agents = `{"agents":[{"handle":"a","description":"Kelos Pod review-0"},{"handle":"b","description":"Kelos Pod editor-0"}],`
	for _, response := range []string{"denied", "redirect", `{}`, agents + `"pairs":null}`,
		agents + `"pairs":[{"sender":"a","recipient":"x","count":1}]}`,
		agents + `"pairs":[{"sender":"a","recipient":"b","count":2},{"sender":"a","recipient":"b","count":2}]}`,
		agents + `"pairs":[{"sender":"a","recipient":"b","count":-1}]}`,
		`{"agents":[{"handle":"a","description":"Kelos Pod review-0"},{"handle":"b","description":"Kelos Pod review-0"}],"pairs":[]}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/message-counts" {
				t.Errorf("unexpected request to %s", r.URL)
			}
			switch response {
			case "denied":
				http.Error(w, "secret", 401)
			case "redirect":
				http.Redirect(w, r, "/private", 307)
			default:
				io.WriteString(w, response)
			}
		}))
		h := kelosDashboard(t, KelosConfig{MessageCountsOrigin: server.URL, MessageCountsToken: "counts-only"}, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, kelosList) })
		req := httptest.NewRequest("GET", "/kelos", nil)
		req.SetBasicAuth("aloop", "password")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		server.Close()
		body := res.Body.String()
		if !strings.Contains(body, "counts unavailable") || !strings.Contains(body, "Editing") || strings.Contains(body, "secret") || strings.Contains(body, "0 messages") {
			t.Errorf("expected unavailable counts with intact Session list for %q", response)
		}
	}
}

func TestKelosMessageCountsConfig(t *testing.T) {
	for _, tc := range []struct{ origin, token string }{
		{"http://agora.example", "token"}, {"https://agora.example/other", "token"}, {"https://agora.example", ""},
		{"https://agora.example", "console"}, {"https://agora.example", "invalid\n"}, {"", "token"},
	} {
		if _, err := NewKelos(KelosConfig{Origin: "https://console.example", PublicOrigin: "https://site.example", Namespace: "sample", MessageCountsOrigin: tc.origin, MessageCountsToken: tc.token}, "console"); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func TestKelosDenseMessageCounts(t *testing.T) {
	sessions := make([]kelosSession, 22)
	var counts agoraCounts
	pods := make(map[string]*kelosSession)
	for i := range sessions {
		name := string(rune('a' + i))
		sessions[i] = kelosSession{Name: name, UID: name}
		pods[name] = &sessions[i]
		counts.Agents = append(counts.Agents, agoraAgent{name, name})
		for j := range i {
			counts.Pairs = append(counts.Pairs, agoraPair{name, sessions[j].Name, int64(len(sessions) - i)})
		}
	}
	last := &sessions[len(sessions)-1]
	result, ok := counts.match(pods, sessions, last.Name)
	if !ok || !result.More() {
		t.Fatal("expected more pairs than fit in the peer panel")
	}
	for _, pair := range result.Pairs[:len(sessions)-1] {
		if pair.Right != last || pair.Reverse != 1 || pair.Forward != 0 {
			t.Fatal("selected Session's peers must appear first")
		}
	}
	manager, worker := &sessions[0], &sessions[len(sessions)-2]
	shown := 0
	for _, group := range result.Groups() {
		shown += len(group.Pairs)
		for _, pair := range group.Pairs {
			if pair.Left == manager && pair.Right == worker {
				t.Fatal("quiet exchange should fall outside the busiest pairs")
			}
		}
	}
	if shown != 200 {
		t.Fatalf("peer panel shows %d pairs", shown)
	}
	v := kelosView{Sessions: sessions, Traffic: result}
	v.reportingLines(last.Name, map[string]string{worker.UID: manager.UID})
	if got := v.Roots[0].Workers[0].Exchange; got == nil || *got != (kelosPair{manager, worker, 0, 2}) {
		t.Fatalf("missing exchange on the map: %+v", got)
	}
}

func TestKelosGraphDirections(t *testing.T) {
	v := kelosView{Sessions: []kelosSession{
		{Name: "editor", UID: "e"},
		{Name: "lead", UID: "l"},
		{Name: "design", UID: "d"},
		{Name: "docs", UID: "r"},
	}}
	editor, lead, design, docs := &v.Sessions[0], &v.Sessions[1], &v.Sessions[2], &v.Sessions[3]
	v.Traffic.Pairs = []kelosPair{
		{editor, lead, 7, 3},
		{editor, design, 1, 0},
		{lead, docs, 5, 2},
	}
	v.reportingLines("editor", map[string]string{"e": "l", "d": "e", "r": "d"})
	if v.Selected.Manager == nil || v.Selected.Manager.Name != "lead" || len(v.Selected.Workers) != 1 {
		t.Fatal("expected the annotated reporting chain")
	}
	if got := v.Selected.Exchange; got == nil || *got != (kelosPair{lead, editor, 3, 7}) {
		t.Errorf("expected manager-to-worker orientation, got %+v", got)
	}
	worker := v.Selected.Workers[0]
	if worker.Exchange == nil || *worker.Exchange != v.Traffic.Pairs[1] || len(worker.Workers) != 1 || worker.Workers[0].Exchange != nil {
		t.Fatal("attached traffic to the wrong reporting line")
	}
	groups := v.Traffic.Groups()
	if len(groups) != 2 || groups[0].Session != editor || len(groups[0].Pairs) != 2 || groups[1].Session != lead || len(groups[1].Pairs) != 1 || groups[1].Pairs[0].Right != docs {
		t.Fatal("lost a peer exchange or changed its direction")
	}
}
