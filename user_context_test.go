package aloop

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUserContextPerTurnAndSnapshot(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	loads := 0
	calls := 0
	model := modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		calls++
		want := "Project Indigo"
		if calls > 1 {
			want = "Project Violet"
		}
		if input.(map[string]any)["user_context"] != want || UserContext(ctx) != want || strings.Contains(prompt, want) {
			t.Fatalf("call %d did not receive %q as separate data", calls, want)
		}
		switch calls {
		case 1:
			return json.RawMessage(`{"answer":"Indigo"}`), nil
		case 2:
			return json.RawMessage(`{"run":["digest"]}`), nil
		case 3:
			return json.RawMessage(`{"tool":"lookup","entry":"digest"}`), nil
		default:
			return json.RawMessage(`{"done":["digest"]}`), nil
		}
	})
	lookup := ToolSpec{Name: "lookup"}.Bind(func(context.Context, Call) (string, error) { return "ok", nil })
	agent, err := New(inbox, "Help me", time.UTC, PromptTriage(model), model, lookup)
	if err != nil {
		t.Fatal(err)
	}
	agent = agent.WithUserContext(func(context.Context) ContextSample {
		loads++
		if loads == 1 {
			return ContextSample{Data: "Project Indigo"}
		}
		return ContextSample{Data: "Project Violet"}
	})
	if err := agent.RunOnce(t.Context()); err != nil || loads != 0 {
		t.Fatalf("idle poll loaded context %d times, err=%v", loads, err)
	}
	if err := inbox.SendChat("one", "What project should I focus on?", ""); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Append(Entry{ID: "digest", Source: "schedule", Summary: "Digest due"}); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil || loads != 2 || calls != 4 {
		t.Fatalf("loads=%d calls=%d err=%v", loads, calls, err)
	}
	if prefs, err := inbox.ActivePreferences(); err != nil || len(prefs) != 0 {
		t.Fatalf("unexpected preferences: %v %v", prefs, err)
	}
}
