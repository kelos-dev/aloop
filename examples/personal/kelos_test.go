package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as the local kelos executable for the stdio handshake.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "kelos" {
		os.Exit(m.Run())
	}
	if len(os.Args) != 2 || os.Args[1] != "mcp" || os.Getenv("AGORA_TOKEN") != "" || os.Getenv("KUBECONFIG") != "fixture" {
		os.Exit(1)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-kelos", Version: "1"}, nil)
	for _, name := range []string{"list_sessions", "get_session", "get_task", "create_task"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: json.RawMessage(`{"type":"object"}`)}, fakeKelos)
	}
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
}

func fakeKelos(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	switch req.Params.Name + " " + string(req.Params.Arguments) {
	case `list_sessions {}`:
		return &mcp.CallToolResult{
			StructuredContent: json.RawMessage(`{"sessions":[{"name":"review","phase":"Ready","prompt":"private"}],"manifest":"private"}`),
			Content:           []mcp.Content{&mcp.TextContent{Text: "private"}},
		}, nil
	case `get_session {"name":"review"}`:
		return &mcp.CallToolResult{StructuredContent: json.RawMessage(`{"name":"review","phase":"Ready","logs":"private"}`)}, nil
	case `get_task {"name":"build"}`:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"name":"build","phase":"Succeeded","token":"private"}`}}}, nil
	case `get_task {"name":"missing"}`:
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "private"}}}, nil
	default:
		return nil, errors.New("unexpected call")
	}
}

func TestE2EKelosChat(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "kelos")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("KUBECONFIG", "fixture")
	t.Setenv("AGORA_TOKEN", "private")
	t.Setenv("GOOGLE_OAUTH_CLIENT_JSON", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("TODOIST_API_TOKEN", "")

	var answered atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/deliveries/receive", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []struct{ Content string } }
		var input struct {
			Question string
			Tools    map[string]struct{ Lookup, Effect bool }
			Results  []struct{ Result, Error string } `json:"read_results"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &input) != nil {
			t.Error("bad worker request")
			return
		}
		if strings.Contains(req.Messages[1].Content, "private") {
			t.Error("private data exposed to model")
		}
		response := `{"facts":[]}`
		if input.Question != "" {
			for _, name := range []string{"kelos_list_sessions", "kelos_get_session", "kelos_get_task"} {
				if tool := input.Tools[name]; !tool.Lookup || tool.Effect {
					t.Errorf("missing lookup %s", name)
				}
			}
			for _, name := range []string{"agora_send", "agora_reply", "kelos_create_task"} {
				if _, ok := input.Tools[name]; ok {
					t.Errorf("unexpected chat tool %s", name)
				}
			}
			switch len(input.Results) {
			case 0:
				response = `{"tool":"kelos_list_sessions","args":{}}`
			case 1:
				response = `{"tool":"kelos_get_session","args":{"name":"review"}}`
			case 2:
				response = `{"tool":"kelos_get_task","args":{"name":"build"}}`
			case 3:
				response = `{"tool":"kelos_get_task","args":{"name":"missing"}}`
			case 4:
				if input.Results[0].Result != `{"sessions":[{"name":"review","phase":"Ready"}]}` ||
					input.Results[1].Result != `{"name":"review","phase":"Ready"}` ||
					input.Results[2].Result != `{"name":"build","phase":"Succeeded"}` || input.Results[3].Error == "" {
					t.Errorf("unexpected lookup results: %+v", input.Results)
				}
				answered.Store(true)
				response = `{"answer":"Session review is Ready and Task build succeeded."}`
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": response}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cfg := config{
		KelosMCP: true, AgoraURL: srv.URL, Timezone: "UTC", Prompt: "Look up Kelos status.",
		Worker: modelConfig{Provider: "openai-compatible", Model: "worker", BaseURL: srv.URL},
		Inbox:  filepath.Join(dir, "inbox"), Notifications: filepath.Join(dir, "notifications"),
	}
	path := filepath.Join(dir, "aloop.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	inbox, err := aloop.OpenInbox(cfg.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	err = inbox.SendChat("status", "List sessions and check review, build and missing.", "")
	inbox.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), path, true, time.Minute); err != nil {
		t.Fatal(err)
	}
	if !answered.Load() {
		t.Error("chat did not complete the lookups")
	}
}
