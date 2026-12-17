package aloop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kelos-dev/aloop"
)

func ExampleAgent_WithMemory() {
	dir, err := os.MkdirTemp("", "aloop-memory")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	inbox, err := aloop.OpenInbox(filepath.Join(dir, "inbox.db"))
	if err != nil {
		panic(err)
	}
	defer inbox.Close()

	// A scripted model keeps the example runnable without credentials.
	worker := workerFunc(func(context.Context, string, any) (json.RawMessage, error) {
		return json.RawMessage(`{"facts":[{"key":"team","text":"The user works on Payments."}]}`), nil
	})
	triage := func(ctx context.Context, _ string, _ time.Time, entries []aloop.Entry) (aloop.Plan, error) {
		for _, fact := range aloop.Memories(ctx) {
			fmt.Println(fact.Text)
		}
		return aloop.Plan{Dismiss: []string{entries[0].ID}}, nil
	}
	agent, err := aloop.New(inbox, "Review deployment updates.", time.UTC, triage, worker)
	if err != nil {
		panic(err)
	}
	scope := func() string { return "local" }
	agent = agent.WithMemory(scope).WithUserContext(func(context.Context) aloop.ContextSample {
		return aloop.ContextSample{Data: []string{"Payments team roster", "Payments on-call rotation"}}
	})
	if err := inbox.QueueInitialLearning(scope(), []string{"Team directory"}); err != nil {
		panic(err)
	}
	ctx := context.Background()
	if err := agent.RunOnce(ctx); err != nil {
		panic(err)
	}

	if err := inbox.Append(aloop.Entry{ID: "deploy:42", Source: "deploy", Summary: "Payments deployed"}); err != nil {
		panic(err)
	}
	if err := agent.RunOnce(ctx); err != nil {
		panic(err)
	}
	// Output: The user works on Payments.
}
