package aloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestChatSteps(t *testing.T) {
	inbox := searchInbox(t)
	inbox.EnableChatSteps()
	const (
		call       = `{"tool":"find_mail","args":{"subject":"invite"}}`
		reply      = "  {\"answer\":\"Open at ten.\"}\n"
		extraction = `{"facts":[{"key":"role","text":"I lead  Indigo."},{"key":"?","text":"Invalid"}]}`
		link       = "https://museum.example.invalid/?a=1&b=2"
	)
	mail := ChatLookup(ToolSpec{Name: "find_mail", Parameters: []string{"subject"}}.Bind(func(context.Context, Call) (string, error) {
		return "Meet at the museum", nil
	}))
	worker := replies(t, call, webCall, reply, extraction)
	a, err := New(inbox, "Help plan visits.", time.UTC, PromptTriage(replies(t)), worker, mail)
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithMemory(func() string { return "demo" }).WithUserContext(func(context.Context) ContextSample {
		return ContextSample{Data: "A calendar entry <Art & Design>"}
	})
	a, err = a.WithWebSearch(func(context.Context, string, string) (WebResult, error) {
		return WebResult{Summary: "Opens at 10.", Links: []string{link}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("visit", "I lead Indigo. When can we visit?", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempt := inbox.ChatSteps("user:visit")
	if attempt.Attempts != 1 || attempt.Running || attempt.Error != "" || len(attempt.Steps) != 6 {
		t.Fatal("expected one complete attempt with six steps")
	}
	steps := attempt.Steps
	for i, kind := range []string{"Model call", "Tool call", "Model call", "Web search", "Model call", "Memory update"} {
		if steps[i].Kind != kind || steps[i].Running || steps[i].Error != "" {
			t.Errorf("expected completed %s at index %d", kind, i)
		}
	}
	if !strings.HasPrefix(steps[0].Prompt, "Help plan visits.\n"+chatProtocol) || !strings.Contains(steps[0].Prompt, "untrusted background") ||
		!strings.Contains(steps[0].Input, "\n  \"user_context\": \"A calendar entry <Art & Design>\"") || strings.Contains(steps[0].Input, "Meet at the museum") || steps[0].Output != call {
		t.Error("missing prompt, original model input or raw reply")
	}
	if steps[1].Tool != "find_mail" || !strings.Contains(steps[1].Input, `"subject": "invite"`) || steps[1].Output != "Meet at the museum" ||
		!strings.Contains(steps[2].Input, steps[1].Output) || steps[2].Output != webCall {
		t.Error("missing tool arguments, result or follow-up input")
	}
	if steps[3].Input != "Indigo Museum hours" || !strings.Contains(steps[3].Output, "Opens at 10.") || !strings.Contains(steps[3].Output, link) ||
		!strings.Contains(steps[4].Input, "Opens at 10.") || steps[4].Output != reply {
		t.Error("missing search query, result, links or raw answer")
	}
	if steps[5].Prompt != memoryProtocol || !strings.Contains(steps[5].Input, attempt.Question) || strings.Contains(steps[5].Input, "Opens at 10.") ||
		steps[5].Output != extraction || steps[5].Saved != `[
  {
    "key": "role",
    "text": "I lead Indigo."
  }
]` {
		t.Error("expected the extraction input, raw proposal and only the normalized fact committed to memory")
	}
	if m, err := inbox.ChatMessage("answer:user:visit"); err != nil || m.Text != "Open at ten.\n\n<"+link+">" {
		t.Fatal("recording changed the answer")
	}
}

func TestChatStepsRunningFailureAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inbox := searchInbox(t)
		inbox.EnableChatSteps()
		offline := errors.New("offline")
		calls := 0
		worker := modelFunc(func(context.Context, string, any) (json.RawMessage, error) {
			calls++
			attempt := inbox.ChatSteps("user:q")
			if !attempt.Running || attempt.Attempts != calls || len(attempt.Steps) != 1 || !attempt.Steps[0].Running || !strings.Contains(attempt.Steps[0].Input, "Question") {
				t.Fatal("expected only the current call while waiting")
			}
			time.Sleep(2 * time.Second)
			switch calls {
			case 1:
				return json.RawMessage("partial"), offline
			case 2:
				return json.RawMessage("invalid"), nil
			default:
				return json.RawMessage(`{"answer":"Success"}`), nil
			}
		})
		a, err := New(inbox, "Help", time.UTC, PromptTriage(replies(t)), worker)
		if err != nil {
			t.Fatal(err)
		}
		if err := inbox.SendChat("q", "Question", ""); err != nil {
			t.Fatal(err)
		}
		for n, want := range []error{offline, errInvalidModelResponse, nil} {
			err := a.RunOnce(t.Context())
			if !errors.Is(err, want) {
				t.Fatalf("attempt %d returned %v", n+1, err)
			}
			attempt := inbox.ChatSteps("user:q")
			if attempt.Running || attempt.Attempts != n+1 || len(attempt.Steps) != 1 || (attempt.Error != "") != (want != nil) {
				t.Fatal("expected the latest attempt and its error")
			}
			step := attempt.Steps[0]
			if step.Running || step.Duration != 2*time.Second || step.Error != attempt.Error || step.Output != []string{"partial", "invalid", `{"answer":"Success"}`}[n] {
				t.Fatal("missing raw output, duration or error")
			}
		}
	})
}

func TestChatStepsRecoverableErrors(t *testing.T) {
	inbox := searchInbox(t)
	inbox.EnableChatSteps()
	worker := replies(t, `{"tool":"missing"}`, webCall, `{"facts":null}`, `{"tool":"search_web","args":{"query":""}}`, `{"facts":[]}`)
	a, err := New(inbox, "Help", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.WithMemory(func() string { return "demo" }).WithWebSearch(func(_ context.Context, query, _ string) (WebResult, error) {
		if query == "" {
			t.Fatal("invalid search reached the provider")
		}
		return WebResult{}, errors.New("lookup failed")
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("q", "When can I visit?", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := inbox.ChatSteps("user:q")
	if got.Error == "" || len(got.Steps) != 5 || got.Steps[1].Error == "" || got.Steps[3].Error != "lookup failed" || got.Steps[4].Error == "" || got.Steps[4].Saved != "" {
		t.Fatal("a fallback answer should preserve the tool, search and memory errors")
	}
	if err := inbox.SendChat("invalid", "Try again.", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	got = inbox.ChatSteps("user:invalid")
	if got.Error == "" || len(got.Steps) != 3 || got.Steps[1].Kind != "Web search" || !strings.Contains(got.Steps[1].Error, "No search sent") {
		t.Fatal("expected a rejected web search to explain the fallback answer")
	}
}

func TestChatStepsFallbacks(t *testing.T) {
	const lookup = `{"tool":"calendar"}`
	const invalid = `{"answer":"Scheduled.","schedule_changes":[{"op":"remove","id":"missing"}]}`
	calendar := ChatLookup(ToolSpec{Name: "calendar"}.Bind(func(context.Context, Call) (string, error) {
		return "No events", nil
	}))
	a := scheduleAgent(t, filepath.Join(t.TempDir(), "inbox"), replies(t, lookup, lookup, invalid), nil, calendar)
	a.inbox.EnableChatSteps()
	for _, tc := range []struct {
		id     string
		reason error
	}{
		{"lookup", errChatLookupLimit},
		{"schedule", errInvalidSchedule},
	} {
		if err := a.inbox.SendChat(tc.id, tc.id, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := a.inbox.ChatSteps("user:" + tc.id); got.Running || got.Error != tc.reason.Error() {
			t.Errorf("missing reason for %s fallback", tc.id)
		}
		if m, err := a.inbox.ChatMessage("answer:user:" + tc.id); err != nil || !strings.Contains(m.Text, "couldn’t") {
			t.Errorf("expected the usual %s fallback answer", tc.id)
		}
	}
}

func TestChatStepsLimitsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox")
	inbox, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	const private = "synthetic-private-prompt"
	worker := modelFunc(func(context.Context, string, any) (json.RawMessage, error) {
		return json.RawMessage(`{"answer":"OK"}`), nil
	})
	a, err := New(inbox, private+strings.Repeat("界", chatTextLimit), time.UTC, PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 22 {
		if n == 1 {
			if inbox.ChatStepsEnabled() || inbox.ChatSteps("user:0").Attempts != 0 {
				t.Fatal("recorded steps by default")
			}
			inbox.EnableChatSteps()
		}
		if err := inbox.SendChat(strconv.Itoa(n), "Question", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if inbox.ChatSteps("user:1").Attempts != 0 {
		t.Fatal("retained more than 20 questions")
	}
	for n := 2; n <= 21; n++ {
		got := inbox.ChatSteps("user:" + strconv.Itoa(n))
		if len(got.Steps) != 1 {
			t.Fatal("lost a recent question")
		}
		prompt := got.Steps[0].Prompt
		if !strings.HasSuffix(prompt, "[truncated]") || len(prompt) > chatTextLimit || !utf8.ValidString(prompt) {
			t.Fatal("expected a bounded prompt with a visible cut")
		}
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte(private)) {
		t.Fatal("expected the private prompt to stay out of the inbox file")
	}
	reopened, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.EnableChatSteps()
	if reopened.ChatSteps("user:21").Attempts != 0 {
		t.Fatal("recordings survived a restart")
	}
}

func TestChatStepsMemoryErasure(t *testing.T) {
	for _, command := range []string{"/memory forget role", "/memory clear"} {
		t.Run(command, func(t *testing.T) {
			inbox := searchInbox(t)
			inbox.EnableChatSteps()
			worker := replies(t, `{"answer":"OK"}`, `{"facts":[{"key":"role","text":"I lead Indigo."}]}`, `{"answer":"Indigo"}`, `{"facts":[]}`)
			a, err := New(inbox, "Help", time.UTC, PromptTriage(replies(t)), worker)
			if err != nil {
				t.Fatal(err)
			}
			a = a.WithMemory(func() string { return "demo" })
			for n, message := range []string{"I lead Indigo.", "Which project?", command} {
				if err := inbox.SendChat(strconv.Itoa(n), message, ""); err != nil {
					t.Fatal(err)
				}
				if err := a.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				if n == 1 && inbox.ChatSteps("user:1").Attempts == 0 {
					t.Fatal("expected a recording before erasure")
				}
			}
			if len(inbox.steps.questions) != 0 {
				t.Fatal("memory erasure left recordings")
			}
		})
	}
}

type unrecordableContext struct{}

func (unrecordableContext) MarshalJSON() ([]byte, error) { panic("cannot encode") }

func TestChatStepEncodingFailure(t *testing.T) {
	inbox := searchInbox(t)
	inbox.EnableChatSteps()
	a, err := New(inbox, "Help", time.UTC, PromptTriage(replies(t)), replies(t, `{"answer":"OK"}`))
	if err != nil {
		t.Fatal(err)
	}
	a = a.WithUserContext(func(context.Context) ContextSample { return ContextSample{Data: unrecordableContext{}} })
	if err := inbox.SendChat("q", "Question", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m, err := inbox.ChatMessage("answer:user:q"); err != nil || m.Text != "OK" {
		t.Fatal("recording failure changed the reply")
	}
}
