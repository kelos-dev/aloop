package agora_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/kelos-dev/agora"
	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/examples/personal/agora"
)

func serve(t *testing.T, handler http.Handler) *agora.Mailbox {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	box, err := agora.New(server.URL, "credential", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestListenContinuesAfterEmptyPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/deliveries/receive", func(w http.ResponseWriter, r *http.Request) {
		var req api.ReceiveRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.WaitSeconds != 30 {
			t.Error("expected long poll")
		}
		if polls.Add(1) == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		json.NewEncoder(w).Encode(api.Lease{
			Delivery: api.Delivery{ID: "d2", Message: api.Message{ID: "m2", Body: "ready"}},
			Token:    "lease",
		})
	})
	mux.HandleFunc("POST /v1/deliveries/d2/ack", func(w http.ResponseWriter, r *http.Request) {
		if ok, err := inbox.Received("agora:d2"); err != nil || !ok {
			t.Error("acknowledged before committing to the inbox")
		}
		cancel()
	})
	serve(t, mux).Listen(ctx, inbox)
	if ctx.Err() != context.Canceled || polls.Load() != 2 {
		t.Fatalf("listen stopped after %d polls: %v", polls.Load(), ctx.Err())
	}
}

func TestAcceptAcrossRestart(t *testing.T) {
	var attempts, acks atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/deliveries/receive", func(w http.ResponseWriter, r *http.Request) {
		var req api.ReceiveRequest
		if r.Header.Get("Authorization") != "Bearer credential" || json.NewDecoder(r.Body).Decode(&req) != nil || req.WaitSeconds != 0 {
			t.Error("expected an authenticated, nonblocking receive")
		}
		lease := api.Lease{Token: "lease-secret"}
		lease.ID = "d1"
		lease.Message = api.Message{ID: "m1", Sender: "bob", Body: strings.Repeat("hello", 500)}
		if attempts.Add(1) == 3 {
			lease.Token = "renewed"
		}
		json.NewEncoder(w).Encode(lease)
	})
	mux.HandleFunc("POST /v1/deliveries/d1/ack", func(w http.ResponseWriter, r *http.Request) {
		var ack api.Acknowledgement
		if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
			t.Error(err)
		}
		if acks.Add(1) == 1 {
			if ack.Token != "lease-secret" {
				t.Error("wrong initial token")
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if ack.Token != "renewed" {
			t.Error("wrong redelivery token")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	box := serve(t, mux)
	file := filepath.Join(t.TempDir(), "inbox.db")
	open := func() *aloop.Inbox {
		inbox, err := aloop.OpenInbox(file)
		if err != nil {
			t.Fatal(err)
		}
		return inbox
	}
	inbox := open()
	inbox.Close()
	if err := box.Collect(t.Context(), inbox); err == nil || acks.Load() != 0 {
		t.Fatal("must leave delivery unacknowledged if storage fails")
	}
	inbox = open()
	var failure *api.APIError
	if err := box.Collect(t.Context(), inbox); !errors.As(err, &failure) || failure.Status != 503 {
		t.Fatalf("expected acknowledgement error, got %v", err)
	}
	inbox.Close()
	inbox = open()
	defer inbox.Close()
	if ok, err := inbox.Received("agora:d1"); err != nil || !ok {
		t.Fatal("unacknowledged entry missing after restart")
	}
	if err := box.Collect(t.Context(), inbox); err != nil {
		t.Fatal(err)
	}
	status, err := inbox.Status()
	if err != nil || len(status.Pending) != 1 || status.Received != 1 || acks.Load() != 2 {
		t.Fatalf("unexpected redelivery: %+v, %v", status, err)
	}
	entry := status.Pending[0].Entry
	if entry.Source != "agora" || entry.Ref != "m1" || !strings.Contains(entry.Summary, "bob") || !strings.Contains(entry.Summary, "hello") || len(entry.Summary) > 400 {
		t.Fatalf("unexpected entry: %+v", entry)
	}
}

type deferringWorker struct {
	until time.Time
	calls int
}

func (w *deferringWorker) Complete(context.Context, string, any) (json.RawMessage, error) {
	w.calls++
	return json.Marshal(map[string][]aloop.Deferral{"defer": {{ID: "request"}, {ID: "reminder", Until: &w.until}}})
}

func TestMixedTriage(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	mail := aloop.Entry{Source: "email", ID: "mail", Summary: "Sale"}
	request := aloop.Entry{Source: "agora", ID: "request", Summary: "Awaiting approval"}
	reminder := aloop.Entry{Source: "agora", ID: "reminder", Summary: "Check in an hour"}
	triage := agora.Triage(inbox, func(_ context.Context, _ string, _ time.Time, entries []aloop.Entry) (aloop.Plan, error) {
		if !slices.Equal(entries, []aloop.Entry{mail}) {
			t.Fatalf("unexpected signals: %v", entries)
		}
		return aloop.Plan{Dismiss: []string{"mail"}}, nil
	})
	worker := &deferringWorker{until: time.Now().Add(time.Hour)}
	agent, err := aloop.New(inbox, "Defer requests", time.UTC, triage, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Append(request, reminder); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Append(mail); err != nil {
		t.Fatal(err)
	}
	plan, err := triage(t.Context(), "", worker.until, []aloop.Entry{mail, request, reminder})
	if err != nil || !slices.Equal(plan.Run, []string{"reminder"}) || !slices.Equal(plan.Dismiss, []string{"mail"}) ||
		!slices.Equal(plan.Defer, []aloop.Deferral{{ID: "request"}}) {
		t.Fatalf("plan at scheduled wake: %+v, %v", plan, err)
	}

	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if worker.calls != 1 {
		t.Fatalf("worker ran %d times across delivery and dismissed mail", worker.calls)
	}
	status, err := inbox.Status()
	if err != nil || len(status.Pending) != 2 || !slices.ContainsFunc(status.Pending, func(p aloop.PendingSignal) bool {
		return p.ID == reminder.ID && p.Until.Equal(worker.until)
	}) {
		t.Fatalf("expected the original reminder deadline, got %+v, %v", status.Pending, err)
	}
}

func TestScopedTools(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/messages/m1", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(api.Message{ID: "m1", ConversationID: "thread", Body: "request"})
	})
	mux.HandleFunc("GET /v1/conversations/thread/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != "8" || r.URL.Query().Get("limit") != "10" {
			t.Error("incorrect history page")
		}
		json.NewEncoder(w).Encode([]api.Message{{ID: "m2", Sequence: 9, Body: "response"}})
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var req api.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Body == "unknown recipient" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !slices.Equal(req.Recipients, []string{"alice", "carol"}) || req.ReplyTo != "" || req.Body != "hello" || r.Header.Get("Idempotency-Key") != "stable" {
			t.Errorf("unexpected send: %+v", req)
		}
		json.NewEncoder(w).Encode(api.Message{ID: "m3", ConversationID: "group", Body: req.Body})
	})
	tools := map[string]aloop.Tool{}
	for _, tool := range serve(t, mux).Tools() {
		tools[tool.Spec().Name] = tool
	}
	call := aloop.Call{Entry: aloop.Entry{Source: "email", Ref: "m1"}, Args: map[string]string{"after": "8"}}
	var problem aloop.ToolError
	for _, name := range []string{"agora_read", "agora_history", "agora_reply"} {
		if _, err := tools[name].Run(t.Context(), call); !errors.As(err, &problem) {
			t.Errorf("%s allowed an unrelated entry: %v", name, err)
		}
	}
	call.Entry.Source = "agora"
	for name, want := range map[string]string{"agora_read": "request", "agora_history": "response"} {
		if result, err := tools[name].Run(t.Context(), call); err != nil || !strings.Contains(result, want) {
			t.Errorf("%s: %s, %v", name, result, err)
		}
	}
	call = aloop.Call{Key: "stable", Args: map[string]string{"recipients": "alice, carol", "body": "hello"}}
	send := tools["agora_send"]
	receipt, err := send.Run(t.Context(), call)
	if err != nil || !send.Spec().Effect || !strings.Contains(receipt, "m3") || strings.Contains(receipt, "hello") {
		t.Fatalf("send: %s, %v", receipt, err)
	}
	call.Args["body"] = "unknown recipient"
	if _, err := send.Run(t.Context(), call); !errors.As(err, &problem) {
		t.Fatalf("expected actionable send error, got %v", err)
	}
}
