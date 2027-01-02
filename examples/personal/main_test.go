package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

func TestE2EOneShotUsesConfiguredRolesAndReopensInbox(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []string{"new", "cur"} {
		if err := os.Mkdir(filepath.Join(dir, s), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Error("bad model request")
			return
		}
		var snapshot struct {
			Inbox []aloop.Entry
			Now   time.Time
			Tools map[string]json.RawMessage
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &snapshot); err != nil || len(snapshot.Inbox) != 1 || snapshot.Inbox[0].Source != "schedule" {
			t.Error("expected one daily entry")
			return
		}
		if _, offset := snapshot.Now.Zone(); snapshot.Now.IsZero() || offset != 9*60*60 {
			t.Errorf("model %s received time %s", request.Model, snapshot.Now)
		}
		if !strings.Contains(request.Messages[0].Content, "Use my tools") {
			t.Error("missing shared prompt")
		}
		call := calls.Add(1)
		if call == 2 && (len(snapshot.Tools) != 2 || snapshot.Tools["read_email"] == nil || snapshot.Tools["notify"] == nil) {
			t.Errorf("worker received unexpected tools: %v", snapshot.Tools)
		}
		group := "run"
		if call == 2 {
			group = "done"
		}
		if (call == 1 && request.Model != "cheap") || (call == 2 && request.Model != "worker") || call > 2 {
			t.Errorf("unexpected model %s at call %d", request.Model, call)
		}
		result, _ := json.Marshal(map[string][]string{group: {snapshot.Inbox[0].ID}})
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(result)}}}})
	}))
	defer api.Close()
	cfg := config{
		Prompt:  "Use my tools",
		Triage:  modelConfig{Provider: "openai-compatible", Model: "cheap", BaseURL: api.URL},
		Worker:  modelConfig{Provider: "openai-compatible", Model: "worker", BaseURL: api.URL},
		Maildir: dir, Timezone: "Asia/Tokyo", DailyAt: "00:00",
		Inbox: filepath.Join(dir, "state"), Notifications: filepath.Join(dir, "out"),
	}
	inbox, err := aloop.OpenInbox(cfg.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	message := aloop.Entry{ID: "agora:d1", Source: "agora", Ref: "m1", Summary: "Pending request"}
	if err := inbox.Append(message); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.json")
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_OAUTH_CLIENT_JSON", "")
	t.Setenv("TODOIST_API_TOKEN", "")
	t.Setenv("AGORA_TOKEN", "unused-without-agora-url")
	t.Setenv("OPENAI_API_KEY", "")
	binary := filepath.Join(dir, "aloop")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for range 2 {
		cmd := exec.CommandContext(t.Context(), binary, "-config", file, "-once")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("aloop: %v\n%s", err, out)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("model calls %d", got)
	}
	inbox, err = aloop.OpenInbox(cfg.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	status, err := inbox.Status()
	if err != nil || len(status.Pending) != 1 || status.Pending[0] != (aloop.PendingSignal{Entry: message}) {
		t.Fatalf("pending without a mailbox: %v, error: %v", status.Pending, err)
	}
}

func TestDecisionsTriageConfiguration(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test")
	if triage, err := makeTriage(modelConfig{}); err != nil || triage == nil {
		t.Fatalf("default triage: %v", err)
	}
	if _, err := makeModel(modelConfig{Provider: "openai-decisions"}); err == nil {
		t.Fatal("decisions used as worker")
	}
	high := 1.1
	for _, cfg := range []modelConfig{{Provider: "openai-decisions", RunThreshold: &high}, {KeyEnv: "MISSING_DECISIONS_TEST_KEY"}, {BaseURL: "https://example.invalid"}, {CodexHome: t.TempDir(), KeyEnv: "OPENAI_API_KEY"}} {
		if _, err := makeTriage(cfg); err == nil {
			t.Fatalf("invalid triage configuration accepted: %+v", cfg)
		}
	}
}

func TestWebSearchConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", home)
	if err := os.WriteFile(filepath.Join(home, "codex"), []byte("#!/bin/sh\nexit 1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	var cfg config
	if err := json.Unmarshal([]byte(`{"worker":{"provider":"codex"}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Worker.CodexHome = home
	if _, search, err := makeWorker(cfg.Worker, cfg.WebSearch); err != nil || search != nil {
		t.Fatalf("expected web search off by default: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"web_search":true}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if _, search, err := makeWorker(cfg.Worker, cfg.WebSearch); err != nil || search == nil {
		t.Fatalf("expected web search enabled: %v", err)
	}
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte("Global instructions"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := makeWorker(cfg.Worker, cfg.WebSearch); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("expected startup to reject %s, got %v", name, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Worker.Provider = "claude-code"
	if _, _, err := makeWorker(cfg.Worker, cfg.WebSearch); err == nil || !strings.Contains(err.Error(), "web_search requires a codex worker") {
		t.Fatalf("expected a Codex worker requirement, got %v", err)
	}
}

func TestChatStepsConfiguration(t *testing.T) {
	var cfg config
	if err := json.Unmarshal([]byte(`{}`), &cfg); err != nil || cfg.ChatSteps {
		t.Fatal("expected chat steps off by default")
	}
	if err := json.Unmarshal([]byte(`{"chat_steps":true}`), &cfg); err != nil || !cfg.ChatSteps {
		t.Fatal("expected chat steps enabled")
	}
}
