package aloop

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestInitialLearningWakesIdleWorker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "me"
	var agent *Agent
	check := func(stage string) {
		t.Helper()
		snapshot, err := agent.MemorySnapshot()
		if err != nil || snapshot.Initial == nil || snapshot.Initial.Stage != stage {
			t.Errorf("expected %s, got %+v, %v", stage, snapshot.Initial, err)
		}
	}
	worker := modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		check("organizing")
		data := input.(map[string]any)
		if prompt != contextReviewProtocol || data["user_context"] != "Indigo" || data["tools"] != nil {
			t.Errorf("unexpected initial learning input %v", data)
		}
		return json.RawMessage(`{"set":[{"key":"indigo","text":"Works on Indigo."}]}`), nil
	})
	agent, err = New(db, "Manage mail", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	agent = agent.WithMemory(func() string { return scope }).WithUserContext(func(context.Context) ContextSample {
		check("reading")
		return ContextSample{Data: "Indigo"}
	})
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	check("queued")
	select {
	case <-db.wake:
	default:
		t.Fatal("missing worker wakeup")
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("complete")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	agent, err = New(db, "Manage mail", time.UTC, PromptTriage(replies(t)), replies(t))
	if err != nil {
		t.Fatal(err)
	}
	agent = agent.WithMemory(func() string { return scope }).WithUserContext(func(context.Context) ContextSample {
		t.Fatal("repeated a completed review")
		return ContextSample{}
	})
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("complete")
	snapshot, err := agent.MemorySnapshot()
	if err != nil || len(snapshot.Facts) != 1 || snapshot.Initial.Learned != 1 || snapshot.Initial.FinishedAt.IsZero() {
		t.Fatalf("incomplete saved result: %+v, %v", snapshot, err)
	}
	if status, err := db.Status(); err != nil || status.Received != 0 {
		t.Fatalf("initial learning produced signals: %+v %v", status, err)
	}
}

func TestInitialLearningAfterWaitingChat(t *testing.T) {
	a := reviewAgent(t, replies(t, `{"set":[]}`)).WithUserContext(func(context.Context) ContextSample {
		return ContextSample{Data: "Indigo"}
	})
	if err := a.inbox.QueueInitialLearning(a.memoryScope(), []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	if err := a.inbox.SendChat("first", "/memory", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"queued", "complete"} {
		select {
		case <-a.inbox.wake:
		default:
			t.Fatal("missing wakeup for chat or initial review")
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := a.MemorySnapshot()
		if err != nil || s.Initial == nil || s.Initial.Stage != want {
			t.Fatalf("expected initial review stage %s", want)
		}
	}
}

func TestInitialLearningOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sample   ContextSample
		response string
		stage    string
		want     int
	}{
		{"empty", ContextSample{}, "", "complete", 0},
		{"unavailable", ContextSample{Unavailable: []string{"Gmail", "Docs"}}, "", "failed", 0},
		{"partial", ContextSample{Data: "evidence", Unavailable: []string{"Docs"}}, `{"set":[{"key":"role","text":"Works in design."}]}`, "partial", 1},
		{"no facts", ContextSample{Data: "evidence"}, `{"set":[]}`, "complete", 0},
		{"invalid and duplicate facts", ContextSample{Data: "evidence"}, `{"set":[{"key":"invalid key","text":"Works in design."},{"key":"role","text":"Leads a team."},{"key":"team","text":"Leads a team."}]}`, "complete", 1},
		{"model failure", ContextSample{Data: "evidence"}, `{"tool":"notify"}`, "failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			worker := replies(t)
			if tc.response != "" {
				worker = replies(t, tc.response)
			}
			a, err := New(db, "Assist", time.UTC, PromptTriage(replies(t)), worker)
			if err != nil {
				t.Fatal(err)
			}
			loads := 0
			a = a.WithMemory(func() string { return "me" }).WithUserContext(func(context.Context) ContextSample { loads++; return tc.sample })
			if err := db.QueueInitialLearning("me", []string{"Gmail", "Docs"}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := a.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			s, err := a.MemorySnapshot()
			if err != nil || s.Initial == nil || s.Initial.Stage != tc.stage || len(s.Facts) != tc.want || loads != 1 || len(s.Initial.Unavailable) != len(tc.sample.Unavailable) {
				t.Fatalf("unexpected review: %+v loads=%d err=%v", s.Initial, loads, err)
			}
		})
	}
}

func TestInitialLearningResumesOnlyForOriginalScope(t *testing.T) {
	db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scope := "first"
	worker := modelFunc(func(context.Context, string, any) (json.RawMessage, error) {
		scope = "second"
		return json.RawMessage(`{"set":[{"key":"project","text":"Discard this."}]}`), nil
	})
	a, err := New(db, "Assist", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithMemory(func() string { return scope }).WithUserContext(func(context.Context) ContextSample {
		return ContextSample{Data: "evidence"}
	})
	if err := db.QueueInitialLearning(scope, []string{"Gmail"}); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s, err := a.MemorySnapshot(); err != nil || s.Initial != nil || len(s.Facts) != 0 {
		t.Fatalf("review crossed profiles: %+v %v", s, err)
	}
	scope = "first"
	if s, err := a.MemorySnapshot(); err != nil || len(s.Facts) != 0 || s.Initial == nil || !s.Initial.FinishedAt.IsZero() {
		t.Fatalf("interrupted review: %+v %v", s, err)
	}
	a.worker = replies(t, `{"set":[]}`)
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s, err := a.MemorySnapshot(); err != nil || s.Initial == nil || s.Initial.Stage != "complete" {
		t.Fatalf("resumed review: %+v %v", s, err)
	}
}

func TestInitialLearningCountsOnlyAdditionsAndRevisions(t *testing.T) {
	db, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := db.saveReview("local", memoryProfile{
		Initial: &InitialLearning{Stage: "partial", FinishedAt: when},
		Facts: []Memory{
			{Key: "club", Text: "Runs the club.", Source: "user_context", UpdatedAt: when},
			{Key: "project", Text: "Works on Elm.", Source: "user_context", UpdatedAt: when},
		},
	}, true); err != nil {
		t.Fatal(err)
	}
	if err := db.QueueInitialLearning("local", []string{"Gmail", "Docs"}); err != nil {
		t.Fatal(err)
	}
	worker := replies(t, `{"set":[{"key":"club","text":"Runs the club."},{"key":"project","text":"Leads Elm."},{"key":"team","text":"Works on Oak."}]}`)
	a, err := New(db, "Assist", time.UTC, PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithMemory(func() string { return "local" }).WithUserContext(func(context.Context) ContextSample {
		return ContextSample{Data: "Club roster and project reports"}
	})
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := db.memory("local")
	if err != nil || p.Initial == nil || p.Initial.Learned != 2 || len(p.Facts) != 3 || !p.Facts[0].UpdatedAt.Equal(when) || !p.Facts[0].ConfirmedAt.After(when) {
		t.Fatal("review should refresh confirmations but count only additions and revisions")
	}
}
