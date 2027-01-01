package aloop

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestChatPreferenceLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox")
	open := func() *Inbox {
		t.Helper()
		inbox, err := OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		return inbox
	}
	inbox := open()
	run := func(triage, worker Model, tools ...Tool) {
		t.Helper()
		a, err := New(inbox, "Save routine email for the digest.", time.UTC, PromptTriage(triage), worker, tools...)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	chat := func(id, text string) {
		t.Helper()
		if err := inbox.SendChat(id, text, ""); err != nil {
			t.Fatal(err)
		}
	}
	mail := func(id string) {
		t.Helper()
		if err := inbox.Append(Entry{ID: id, Source: "email", Summary: "Routine update from Maya"}); err != nil {
			t.Fatal(err)
		}
	}
	const rule = "Notify immediately about email from Maya."
	chat("save", "From now on, notify me immediately about email from Maya.")
	run(replies(t), replies(t, `{"answer":"Saved.","preference_changes":[{"op":"add","text":"Notify immediately about email from Maya."}]}`))
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox = open()
	defer inbox.Close()

	mail("first")
	checkPrompt := func(model Model) Model {
		return modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
			if !strings.Contains(prompt, rule) || !strings.Contains(prompt, "Save routine email for the digest.") {
				t.Fatalf("incomplete signal instructions: %s", prompt)
			}
			return model.Complete(ctx, prompt, input)
		})
	}
	calls := 0
	notify := ToolSpec{Name: "notify", Parameters: []string{"message"}, Effect: true}.Bind(func(context.Context, Call) (string, error) {
		calls++
		return "sent", nil
	})
	run(checkPrompt(replies(t, `{"run":["first"]}`)), checkPrompt(replies(t,
		`{"tool":"notify","entry":"first","args":{"message":"Email from Maya."}}`,
		`{"done":["first"]}`)), notify)
	if calls != 1 {
		t.Fatalf("sent %d notifications", calls)
	}

	var savedID string
	checkChat := func(text, source string, change preferenceChange) Model {
		return modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
			active := input.(map[string]any)["preferences"].([]Preference)
			if len(active) != 1 || active[0].Text != text || active[0].SourceMessageID != source || active[0].UpdatedAt.IsZero() {
				t.Fatalf("unexpected chat preferences: %+v", active)
			}
			if savedID != "" && savedID != active[0].ID {
				t.Fatalf("preference ID changed: %s", active[0].ID)
			}
			savedID = active[0].ID
			change.ID = savedID
			return json.Marshal(map[string]any{"answer": "Done.", "preference_changes": []preferenceChange{change}})
		})
	}
	const updated = "Notify immediately about deadlines from Maya."
	chat("revise", "Limit that rule to deadlines from Maya.")
	run(replies(t), checkChat(rule, "user:save", preferenceChange{Op: "update", Text: updated}))

	chat("forget", "Forget my rule about Maya.")
	mail("second")
	triage := modelFunc(func(_ context.Context, prompt string, _ any) (json.RawMessage, error) {
		if strings.Contains(prompt, "Maya") {
			t.Fatal("triage received a revoked preference")
		}
		return json.RawMessage(`{"defer":[{"id":"second"}]}`), nil
	})
	run(triage, checkChat(updated, "user:revise", preferenceChange{Op: "remove"}))
	status, err := inbox.Status()
	if err != nil || len(status.Pending) != 1 || !status.Pending[0].Deferred {
		t.Fatalf("expected mail to wait for digest: %+v, %v", status, err)
	}
}

func TestInvalidPreferenceChangeRollsBackChatAnswer(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.SendChat("save", "Remember my digest preferences.", ""); err != nil {
		t.Fatal(err)
	}
	worker := replies(t,
		`{"answer":"Saved.","preference_changes":[{"op":"add","text":"Include deadlines."},{"op":"remove","id":"missing"}]}`,
		`{"answer":"Saved.","preference_changes":[{"op":"add","text":"Include deadlines."}]}`)
	a, err := New(inbox, "Manage mail", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err == nil {
		t.Fatal("accepted a change to an unknown preference")
	}
	if active, err := inbox.ActivePreferences(); err != nil || len(active) != 0 {
		t.Fatalf("partially committed changes: %+v, %v", active, err)
	}
	if _, err := inbox.ChatMessage("answer:user:save"); !errors.Is(err, ErrChatMessage) {
		t.Fatalf("unexpected answer lookup result: %v", err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if active, err := inbox.ActivePreferences(); err != nil || len(active) != 1 {
		t.Fatalf("expected one saved rule after retry: %+v, %v", active, err)
	}
}

func TestActivePreferencesInCreationOrder(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.SendChat("rules", "Remember my digest rules.", ""); err != nil {
		t.Fatal(err)
	}
	q, err := inbox.nextChat()
	if err != nil {
		t.Fatal(err)
	}
	var changes []preferenceChange
	for n := 1; n <= 12; n++ {
		changes = append(changes, preferenceChange{Op: "add", Text: "Include project " + strconv.Itoa(n)})
	}
	if err := inbox.answerChat(q, chatReply{Answer: "Saved.", Preferences: changes}, nil, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	active, err := inbox.ActivePreferences()
	if err != nil || len(active) != len(changes) {
		t.Fatalf("got %d rules: %v", len(active), err)
	}
	for n, p := range active {
		if p.Text != changes[n].Text {
			t.Fatalf("rule %d: got %q, want %q", n+1, p.Text, changes[n].Text)
		}
	}
}
