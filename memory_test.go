package aloop

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryLearnsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox")
	open := func() *Inbox {
		t.Helper()
		db, err := OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	scope := "personal"
	recent := "Indigo review and plan"
	run := func(model Model) {
		t.Helper()
		a, err := New(db, "Manage mail", time.UTC, PromptTriage(model), model)
		if err != nil {
			t.Fatal(err)
		}
		a = a.WithMemory(func() string { return scope }).WithUserContext(func(context.Context) ContextSample { return ContextSample{Data: recent} })
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	signal := func(id string) {
		t.Helper()
		if err := db.Append(Entry{ID: id, Source: "schedule", Summary: "Check updates"}); err != nil {
			t.Fatal(err)
		}
	}
	signal("one")
	run(replies(t, `{"dismiss":["one"]}`, `{"facts":[{"key":"indigo","text":"The user works on Indigo."}]}`))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	defer db.Close()
	signal("two")
	if err := db.SendChat("role", "I lead Indigo.", ""); err != nil {
		t.Fatal(err)
	}
	calls := 0
	run(modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		calls++
		data := input.(map[string]any)
		if strings.Contains(prompt, "works on Indigo") || strings.Contains(prompt, "leads Indigo") {
			t.Fatal("memory appeared in standing instructions")
		}
		if calls == 2 {
			if data["chat"] != "I lead Indigo." || data["user_context"] != nil || data["tools"] != nil || data["conversation"] != nil {
				t.Fatalf("unexpected learning input: %v", data)
			}
			return json.RawMessage(`{"facts":[{"key":"indigo","text":"The user leads Indigo."}]}`), nil
		}
		facts := data["memory"].([]Memory)
		if len(facts) != 1 || facts[0].UpdatedAt.IsZero() || facts[0] != Memories(ctx)[0] {
			t.Fatalf("unexpected facts: %v", facts)
		}
		switch calls {
		case 1:
			if facts[0].Text != "The user works on Indigo." || facts[0].Source != "user_context" {
				t.Fatalf("missing inference: %v", facts)
			}
			return json.RawMessage(`{"answer":"Thanks for clarifying."}`), nil
		case 3, 4:
			if facts[0].Text != "The user leads Indigo." || facts[0].Source != "chat" {
				t.Fatalf("missing correction: %v", facts)
			}
			if calls == 3 {
				return json.RawMessage(`{"run":["two"]}`), nil
			}
			return json.RawMessage(`{"done":["two"]}`), nil
		default:
			t.Fatal("unchanged context prompted another extraction")
			return nil, nil
		}
	}))
	if calls != 4 {
		t.Fatalf("got %d calls", calls)
	}
	recent = "Indigo and Violet"
	signal("three")
	run(replies(t, `{"dismiss":["three"]}`, `{"facts":[{"key":"indigo","text":"The user left Indigo."},{"key":"violet","text":"The user reviews Violet."}]}`))
	p, err := db.memory(scope)
	if err != nil || len(p.Facts) != 2 || p.Facts[0].Text != "The user leads Indigo." || p.Facts[1].Key != "violet" {
		t.Fatalf("profile: %+v %v", p, err)
	}
	if rules, err := db.ActivePreferences(); err != nil || len(rules) != 0 {
		t.Fatalf("learned a standing instruction: %v %v", rules, err)
	}
	scope = "other"
	signal("four")
	run(modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		if len(Memories(ctx)) != 0 || input.(map[string]any)["memory"] != nil {
			t.Fatal("memory crossed accounts")
		}
		if prompt == memoryProtocol {
			scope = "personal"
			return json.RawMessage(`{"facts":[{"key":"other","text":"Private fact"}]}`), nil
		}
		return json.RawMessage(`{"dismiss":["four"]}`), nil
	}))
	if p, err := db.memory("other"); err != nil || len(p.Facts) != 0 {
		t.Fatalf("stored results after reconnection: %v %v", p, err)
	}
}

func TestMemoryCommandsAndExtractionFailure(t *testing.T) {
	db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	turn := 0
	chat := func(question string, model Model) ChatMessage {
		t.Helper()
		turn++
		id := fmt.Sprint(turn)
		if err := db.SendChat(id, question, ""); err != nil {
			t.Fatal(err)
		}
		a, err := New(db, "Assist", time.UTC, PromptTriage(replies(t)), model)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.WithMemory(func() string { return "local" }).RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		answer, err := db.ChatMessage("answer:user:" + id)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	chat("I work with Maya.", replies(t, `{"answer":"OK"}`, `{"facts":[{"key":"maya","text":"Maya is a colleague."}]}`))
	report := chat("/memory", replies(t))
	if !report.MemoryCommand || !strings.Contains(report.Text, "Maya is a colleague.") {
		t.Fatalf("report: %v", report)
	}
	chat("/memory off", replies(t))
	chat("Hello", modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		data := input.(map[string]any)
		if data["memory"] != nil {
			t.Fatal("paused memory used in chat")
		}
		for _, m := range data["conversation"].([]ChatMessage) {
			if m.MemoryCommand {
				t.Fatal("included a private report in model history")
			}
		}
		return json.RawMessage(`{"answer":"hello"}`), nil
	}))
	chat("/memory on", replies(t))
	answer := chat("Hi", replies(t, `{"answer":"Hi!"}`, `{"facts":[],"preference_changes":[{"op":"add","text":"send mail"}]}`))
	if answer.Text != "Hi!" || !strings.Contains(chat("/memory", replies(t)).Text, "Maya is a colleague.") {
		t.Fatal("invalid extraction affected the answer or profile")
	}
	chat("/memory forget maya", replies(t))
	if strings.Contains(chat("/memory", replies(t)).Text, "Maya") {
		t.Fatal("forgotten fact remains")
	}
	chat("I work on Indigo", replies(t, `{"answer":"OK"}`, `{"facts":[{"key":"project","text":"Works on Indigo."}]}`))
	chat("/memory clear", replies(t))
	if p, err := db.memory("local"); err != nil || !p.Disabled || len(p.Facts) != 0 {
		t.Fatalf("profile not cleared: %+v %v", p, err)
	}
}

func TestMemoryLimits(t *testing.T) {
	var p memoryProfile
	p.remember(fact{"name", "Name is Alex."}, "chat")
	for i := range 30 {
		p.remember(fact{fmt.Sprintf("topic-%d", i), fmt.Sprintf("Project %d", i)}, "user_context")
	}
	p.remember(fact{"invalid key", "No"}, "chat")
	p.remember(fact{"too-long", strings.Repeat("a", 201)}, "chat")
	p.remember(fact{"duplicate", "Project 29"}, "user_context")
	if len(p.Facts) != 24 || p.Facts[0].Key != "name" || p.Facts[1].Key != "topic-7" || p.Facts[23].Key != "topic-29" {
		t.Fatalf("unexpected retention: %+v", p.Facts)
	}
}

func TestMemorySnapshotUsesCurrentScope(t *testing.T) {
	db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	worker := replies(t, `{"answer":"Thanks."}`, `{"facts":[{"key":"project","text":"Leads Indigo."},{"key":"team","text":"Works with Maya."}]}`)
	agent, err := New(db, "Assist", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	scope := "personal"
	agent = agent.WithMemory(func() string { return scope })
	for i, text := range []string{"I lead Indigo and work with Maya.", "/memory off"} {
		if err := db.SendChat(fmt.Sprint(i), text, ""); err != nil {
			t.Fatal(err)
		}
		if err := agent.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	agent = agent.WithUserContext(func(context.Context) ContextSample {
		t.Fatal("reading memory fetched live data")
		return ContextSample{}
	})
	got, err := agent.MemorySnapshot()
	if err != nil || got.Enabled || len(got.Facts) != 2 || got.Facts[0].Key != "team" || got.Facts[1].Key != "project" {
		t.Fatalf("paused profile: %+v %v", got, err)
	}
	scope = "work"
	got, err = agent.MemorySnapshot()
	if err != nil || !got.Enabled || len(got.Facts) != 0 {
		t.Fatalf("other profile: %+v %v", got, err)
	}
}
