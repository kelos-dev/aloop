package aloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/console"
)

type gauge struct {
	reading string
	calls   []aloop.Call
}

func (g *gauge) Collect(ctx context.Context, sink aloop.SignalSink) error {
	last, err := sink.Cursor("gauge")
	if err != nil || last == g.reading {
		return err
	}
	entry := aloop.Entry{ID: "gauge:" + g.reading, Source: "gauge", Ref: g.reading, Summary: "Gauge reading available"}
	return sink.AppendWithCursor("gauge", g.reading, entry)
}

func (g *gauge) Spec() aloop.ToolSpec {
	return aloop.ToolSpec{Name: "ack", Description: "Acknowledge the reading", Parameters: []string{"message"}, Effect: true}
}

func (g *gauge) Run(ctx context.Context, c aloop.Call) (string, error) {
	g.calls = append(g.calls, c)
	return "acknowledged", nil
}

type workerFunc func(context.Context, string, any) (json.RawMessage, error)

func (f workerFunc) Complete(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
	return f(ctx, prompt, input)
}

func TestCustomSourceAndTool(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	g := &gauge{reading: "42"}
	triage := func(_ context.Context, _ string, _ time.Time, entries []aloop.Entry) (aloop.Plan, error) {
		if len(entries) != 1 || entries[0].ID != "gauge:42" {
			t.Fatalf("unexpected inbox %v", entries)
		}
		return aloop.Plan{Run: []string{entries[0].ID}}, nil
	}
	steps := 0
	worker := workerFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		spec := input.(map[string]any)["tools"].(map[string]aloop.ToolSpec)["ack"]
		if spec.Name != "ack" || !spec.Effect || !slices.Equal(spec.Parameters, []string{"message"}) {
			t.Fatalf("unexpected tool metadata %+v", spec)
		}
		steps++
		if steps == 1 {
			return json.RawMessage(`{"tool":"ack","entry":"gauge:42","args":{"message":"OK"}}`), nil
		}
		return json.RawMessage(`{"done":["gauge:42"]}`), nil
	})
	agent, err := aloop.New(inbox, "Acknowledge readings", time.UTC, triage, worker, g)
	if err != nil {
		t.Fatal(err)
	}
	offline := errors.New("source offline")
	failed := aloop.SignalSourceFunc(func(context.Context, aloop.SignalSink) error { return offline })
	if err := agent.RunOnce(t.Context(), failed, g); !errors.Is(err, offline) {
		t.Fatalf("expected source error, got %v", err)
	}
	if err := agent.RunOnce(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if steps != 2 || len(g.calls) != 1 {
		t.Fatalf("worker steps %d, tool calls %v", steps, g.calls)
	}
	call := g.calls[0]
	if call.Entry.Ref != "42" || call.Args["message"] != "OK" || call.Key == "" {
		t.Fatalf("unexpected call %+v", call)
	}
}

func TestRunPollsUntilCanceled(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	triage := func(context.Context, string, time.Time, []aloop.Entry) (aloop.Plan, error) {
		t.Error("unexpected triage")
		return aloop.Plan{}, nil
	}
	worker := workerFunc(func(context.Context, string, any) (json.RawMessage, error) {
		t.Error("unexpected worker call")
		return nil, nil
	})
	agent, err := aloop.New(inbox, "Track readings", time.UTC, triage, worker)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	polls := 0
	source := aloop.SignalSourceFunc(func(context.Context, aloop.SignalSink) error {
		polls++
		if polls == 1 {
			return errors.New("temporarily offline")
		}
		cancel()
		return nil
	})
	if err := agent.Run(ctx, time.Millisecond, source); !errors.Is(err, context.Canceled) || polls != 2 {
		t.Fatalf("polls %d, error %v", polls, err)
	}
}

func TestConsoleWithCustomAgent(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	handler, err := console.New(inbox, console.Config{Password: "test"})
	if err != nil {
		t.Fatal(err)
	}
	entry := aloop.Entry{ID: "deployment:42", Source: "deployment", Ref: "42", Summary: "Deployment complete"}
	announce := aloop.ToolSpec{Name: "announce_deployment", Effect: true}.Bind(func(_ context.Context, call aloop.Call) (string, error) {
		return call.Key, inbox.PublishNotification(call.Key, "Deployment completed.", call.Entry)
	})
	readLogs := aloop.ToolSpec{Name: "read_logs", Parameters: []string{"stage"}}.Bind(func(_ context.Context, c aloop.Call) (string, error) {
		if c.Entry != entry || c.Args["stage"] != "build" {
			t.Fatalf("unexpected log request %+v", c)
		}
		return "Build passed in 42 seconds.", nil
	})
	worker := workerFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		var turn struct {
			Question string
			Tools    map[string]aloop.ToolSpec
			History  []json.RawMessage
			Reads    []struct{ Result string } `json:"read_results"`
		}
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &turn); err != nil {
			return nil, err
		}
		if turn.Question == "" {
			if len(turn.History) == 0 {
				return json.RawMessage(`{"tool":"announce_deployment","entry":"deployment:42"}`), nil
			}
			return json.RawMessage(`{"done":["deployment:42"]}`), nil
		}
		if len(turn.Tools) != 1 || turn.Tools["read_logs"].Name != "read_logs" {
			t.Fatalf("unexpected chat tools %v", turn.Tools)
		}
		if len(turn.Reads) == 0 {
			return json.RawMessage(`{"tool":"read_logs","entry":"deployment:42","args":{"stage":"build"}}`), nil
		}
		if turn.Reads[0].Result != "Build passed in 42 seconds." {
			t.Fatalf("unexpected reads: %+v", turn.Reads)
		}
		return json.RawMessage(`{"answer":"Build passed in 42 seconds."}`), nil
	})
	triage := func(context.Context, string, time.Time, []aloop.Entry) (aloop.Plan, error) {
		return aloop.Plan{Run: []string{entry.ID}}, nil
	}
	agent, err := aloop.New(inbox, "Report deployments", time.UTC, triage, worker, announce, aloop.ChatRead(readLogs))
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Append(entry); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	messages, err := inbox.ChatMessages("", 1)
	if err != nil || len(messages) != 1 || !slices.Equal(messages[0].Sources, []aloop.Entry{entry}) {
		t.Fatalf("notification messages %v, error %v", messages, err)
	}
	replyTo := messages[0].ID
	request := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.SetBasicAuth("aloop", "test")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	notes := request("GET", "/notifications", nil)
	if notes.Code != http.StatusOK || !strings.Contains(notes.Body.String(), "Deployment completed.") || !strings.Contains(notes.Body.String(), "/chat?reply="+replyTo+"#compose") {
		t.Fatal("missing inbox-backed notification or reply link")
	}
	form := url.Values{"request": {"question"}, "message": {"Show me the build logs."}, "reply": {replyTo}}
	if w := request("POST", "/chat", form); w.Code != http.StatusSeeOther {
		t.Fatalf("chat returned %d", w.Code)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	chat := request("GET", "/chat", nil)
	if chat.Code != http.StatusOK || !strings.Contains(chat.Body.String(), "Build passed in 42 seconds.") {
		t.Fatal("missing agent reply")
	}
	signals := request("GET", "/inbox", nil)
	if signals.Code != http.StatusOK || strings.Contains(signals.Body.String(), "Daily digest") || strings.Contains(signals.Body.String(), "Gmail") {
		t.Fatal("unexpected inbox view for custom agent")
	}
}
