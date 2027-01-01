package aloop

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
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
	agent := func(model Model) *Agent {
		t.Helper()
		a, err := New(db, "Manage mail", time.UTC, PromptTriage(model), model)
		if err != nil {
			t.Fatal(err)
		}
		a = a.WithMemory(func() string { return scope }).WithUserContext(func(context.Context) ContextSample { return ContextSample{Data: recent} })
		return a
	}
	run := func(model Model) {
		t.Helper()
		if err := agent(model).RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	signal := func(id string) {
		t.Helper()
		if err := db.Append(Entry{ID: id, Source: "schedule", Summary: "Check updates"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	signal("one")
	run(replies(t, `{"set":[{"key":"indigo","text":"The user works on Indigo."}]}`, `{"dismiss":["one"]}`))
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
				t.Fatal("unexpected learning input")
			}
			existing := data["existing"].([]Memory)
			if len(existing) != 1 || existing[0].Key != "indigo" || existing[0].Source != "user_context" || data["sent"].(time.Time).IsZero() {
				t.Fatal("missing message time or saved inference for a correction")
			}
			return json.RawMessage(`{"facts":[{"key":"indigo","text":"The user leads Indigo."}]}`), nil
		}
		facts := data["memory"].([]Memory)
		if len(facts) != 1 || facts[0].UpdatedAt.IsZero() || facts[0].ConfirmedAt.IsZero() || len(facts[0].SourceMessageIDs) != 0 || !reflect.DeepEqual(facts, Memories(ctx)) {
			t.Fatal("unexpected memory input")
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
	if err := agent(replies(t, `{"dismiss":["three"]}`)).runSignals(t.Context()); err != nil {
		t.Fatal(err)
	}
	night := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour).Add(3 * time.Hour)
	reviewer := agent(replies(t, `{"set":[]}`, `{"set":[{"key":"violet","text":"The user reviews Violet."}]}`))
	if err := reviewer.runMemoryReview(t.Context(), night); err != nil {
		t.Fatal(err)
	}
	p, err := db.memory(scope)
	if err != nil || len(p.Facts) != 2 || p.Facts[0].Text != "The user leads Indigo." || p.Facts[1].Key != "violet" {
		t.Fatalf("profile: %+v %v", p, err)
	}
	if rules, err := db.ActivePreferences(); err != nil || len(rules) != 0 {
		t.Fatalf("learned a standing instruction: %v %v", rules, err)
	}
	scope = "other"
	signal("four")
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	run(modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		if len(Memories(ctx)) != 0 || input.(map[string]any)["memory"] != nil {
			t.Fatal("memory crossed accounts")
		}
		if prompt == contextReviewProtocol {
			scope = "switched"
			return json.RawMessage(`{"set":[{"key":"other","text":"Private fact"}]}`), nil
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
	p.remember(fact{"name", "Name is Alex."}, "chat", "user:1")
	for i := range 30 {
		p.remember(fact{fmt.Sprintf("topic-%d", i), fmt.Sprintf("Project %d", i)}, "user_context", "")
	}
	p.remember(fact{"invalid key", "No"}, "chat", "user:1")
	p.remember(fact{"too-long", strings.Repeat("a", 201)}, "chat", "user:1")
	p.remember(fact{"duplicate", "Project 29"}, "user_context", "")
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

func TestChatMemorySourcesAndControls(t *testing.T) {
	db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const scope = "google:test@example.invalid"
	const team = `{"facts":[{"key":"team","text":"Leads Indigo."}]}`
	const revision = `{"facts":[{"key":"team","text":"Leads Violet."}]}`
	var extraction string
	var reviewed bool
	worker := modelFunc(func(_ context.Context, prompt string, input any) (json.RawMessage, error) {
		data, err := json.Marshal(input)
		if err != nil || bytes.Contains(data, []byte(scope)) || strings.Contains(prompt, scope) || bytes.Contains(data, []byte("source_message_ids")) {
			t.Fatal("unexpected private metadata in model input")
		}
		if prompt == contextReviewProtocol {
			reviewed = true
			if !slices.Equal(input.(map[string]any)["forgotten_keys"].([]string), []string{"team"}) || bytes.Contains(data, []byte("Violet")) {
				t.Fatal("initial review should see only the forgotten key")
			}
			return json.RawMessage(`{"set":[{"key":"team","text":"Leads Indigo."}]}`), nil
		}
		if bytes.Contains(data, []byte("forgotten_keys")) {
			t.Fatal("forgotten keys leaked outside connected context review")
		}
		if prompt == memoryProtocol {
			if extraction == "" {
				t.Fatal("unexpected extraction")
			}
			return json.RawMessage(extraction), nil
		}
		return json.RawMessage(`{"answer":"OK"}`), nil
	})
	a, err := New(db, "Assist", time.UTC, PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithMemory(func() string { return scope })
	turn := func(id, text, output string) memoryProfile {
		t.Helper()
		extraction = output
		if err := db.SendChat(id, text, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		p, err := db.memory(scope)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	turn("one", "I lead Indigo.", team)
	p := turn("two", "I now lead Violet.", revision)
	if len(p.Facts) != 1 || p.Facts[0].Text != "Leads Violet." || !slices.Equal(p.Facts[0].SourceMessageIDs, []string{"user:one", "user:two"}) {
		t.Fatal("revision did not preserve the supporting messages")
	}
	updated := p.Facts[0].UpdatedAt
	p = turn("three", "I still lead Violet.", revision)
	ids := []string{"user:one", "user:two", "user:three"}
	if len(p.Facts) != 1 || !slices.Equal(p.Facts[0].SourceMessageIDs, ids) || !p.Facts[0].UpdatedAt.Equal(updated) || p.Facts[0].ConfirmedAt.Before(updated) {
		t.Fatal("confirmation changed the update date or lost evidence")
	}
	turn("four", "I run the guild.", `{"facts":[{"key":"guild","text":"Leads guild.","source_message_ids":["user:other"]}]}`)
	p = turn("forget", "/memory forget team", "")
	if len(p.Facts) != 0 || !slices.Equal(p.ForgottenKeys, []string{"team"}) || !slices.Equal(p.ForgottenMessageIDs, ids) {
		t.Fatal("forget did not retain only the blocked key and supporting IDs")
	}
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	if err := a.WithUserContext(func(context.Context) ContextSample {
		return ContextSample{Data: "Indigo roster and plan"}
	}).runMemoryReview(t.Context(), time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if !reviewed {
		t.Fatal("queued initial review did not run")
	}
	turn("off", "/memory off", "")
	p = turn("paused", "I work on Clover.", "")
	if len(p.Facts) != 0 || !p.Disabled {
		t.Fatal("connected evidence restored a forgotten fact")
	}
	turn("on", "/memory on", "")
	p = turn("again", "I lead Indigo again.", team)
	if len(p.ForgottenKeys) != 0 || len(p.Facts) != 1 || !slices.Equal(p.Facts[0].SourceMessageIDs, []string{"user:again"}) || !slices.Equal(p.ForgottenMessageIDs, ids) {
		t.Fatal("a fresh disclosure should lift the block and use only fresh evidence")
	}
	p = turn("clear", "/memory clear", "")
	if !p.Disabled || len(p.Facts)+len(p.ForgottenKeys)+len(p.ForgottenMessageIDs) != 0 || p.Initial != nil {
		t.Fatal("clear did not reset the profile")
	}
	if err := db.db.View(func(tx *bolt.Tx) error {
		if p.ClearedThrough != binary.BigEndian.Uint64(tx.Bucket(chatIDs).Get([]byte("user:clear"))) {
			t.Fatal("clear did not record its chat position")
		}
		profiles := tx.Bucket(chatProfiles)
		if profiles.Stats().KeyN != 5 {
			t.Fatal("unexpected profile records")
		}
		for _, id := range []string{"user:one", "user:two", "user:three", "user:four", "user:again"} {
			if string(profiles.Get([]byte(id))) != scope {
				t.Fatal("missing profile for an answered turn")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryConfirmationAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	file, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(memories)
		if err != nil {
			return err
		}
		return b.Put([]byte("local"), []byte(`{"Facts":[{"key":"club","text":"Runs the club.","source":"user_context","updated_at":"2020-01-01T00:00:00Z"}]}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := db.memory("local")
	if err != nil || len(p.Facts) != 1 || !p.Facts[0].ConfirmedAt.Equal(p.Facts[0].UpdatedAt) {
		t.Fatal("a fact without a confirmation date should use the update date")
	}
	updated := p.Facts[0].UpdatedAt
	for i := range 23 {
		p.remember(fact{fmt.Sprintf("project-%d", i), fmt.Sprintf("Project %d", i)}, "user_context", "")
	}
	p.Facts[1].ConfirmedAt = updated.Add(time.Hour)
	p.remember(fact{"club", "Runs the club."}, "user_context", "")
	p.remember(fact{"guild", "Runs the guild."}, "user_context", "")
	if len(p.Facts) != 24 || p.Facts[0].Key != "club" || !p.Facts[0].UpdatedAt.Equal(updated) || !p.Facts[0].ConfirmedAt.After(updated) || p.Facts[1].Key != "project-1" {
		t.Fatal("expected to keep the confirmed fact and evict the least recently confirmed inference")
	}
}
