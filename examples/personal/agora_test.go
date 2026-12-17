package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/kelos-dev/agora"
	"github.com/kelos-dev/aloop"
)

func TestAgoraRequiresToken(t *testing.T) {
	t.Setenv("AGORA_TOKEN", "")
	path := filepath.Join(t.TempDir(), "aloop.json")
	data := []byte(`{"agora_url":"https://agora.example","timezone":"UTC","inbox":"inbox.db"}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), path, true, time.Minute); err == nil || !strings.Contains(err.Error(), "AGORA_TOKEN") {
		t.Fatalf("expected missing token error, got %v", err)
	}
}

func TestE2EAgoraReplyAcrossRestart(t *testing.T) {
	t.Setenv("GOOGLE_OAUTH_CLIENT_JSON", "")
	t.Setenv("TODOIST_API_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("AGORA_TOKEN", "mailbox-credential")
	var deliveries, replies, steps atomic.Int32
	keys := make(chan string, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/deliveries/receive", func(w http.ResponseWriter, r *http.Request) {
		if deliveries.Add(1) > 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, `{"delivery_id":"d1","lease_token":"private-lease","message":{"id":"m1","sender":"peer","body":"check status"}}`)
	})
	mux.HandleFunc("POST /v1/deliveries/d1/ack", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var req api.SendRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ReplyTo != "m1" || req.Body != "ready" || req.Recipients != nil {
			t.Errorf("wrong reply: %+v", req)
		}
		if replies.Add(1) > 2 {
			t.Error("extra reply")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		keys <- r.Header.Get("Idempotency-Key")
		if replies.Load() == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"id":"m2","conversation_id":"c1"}`)
	})
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) != 2 {
			t.Error("invalid worker request")
			return
		}
		input := request.Messages[1].Content
		var snapshot struct {
			Inbox []aloop.Entry
			Tools map[string]aloop.ToolSpec
		}
		if json.Unmarshal([]byte(input), &snapshot) != nil || len(snapshot.Inbox) != 1 || snapshot.Inbox[0].ID != "agora:d1" ||
			!snapshot.Tools["agora_reply"].Effect || snapshot.Tools["read_email"].Name != "" {
			t.Error("unexpected inbox or tools")
		}
		if strings.Contains(input, "private-lease") || strings.Contains(input, "mailbox-credential") || r.Header.Get("Authorization") != "" {
			t.Error("credential exposed to model")
		}
		result := `{"tool":"agora_reply","entry":"agora:d1","args":{"body":"ready"}}`
		if steps.Add(1) >= 3 {
			result = `{"done":["agora:d1"]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": result}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	cfg := config{
		AgoraURL: srv.URL, Prompt: "Answer peer status requests", Timezone: "UTC",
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
	var failure *api.APIError
	if err := run(t.Context(), path, true, time.Hour); !errors.As(err, &failure) || failure.Status != 503 {
		t.Fatalf("expected ambiguous send failure, got %v", err)
	}
	for range 2 {
		if err := run(t.Context(), path, true, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if steps.Load() != 3 || replies.Load() != 2 {
		t.Fatalf("steps: %d, replies: %d", steps.Load(), replies.Load())
	}
	if key := <-keys; key == "" || key != <-keys {
		t.Error("reply retry did not reuse its idempotency key")
	}
}
