// Package agora connects an aloop inbox to one Agora mailbox.
package agora

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	api "github.com/kelos-dev/agora"
	"github.com/kelos-dev/aloop"
)

// Mailbox receives signals and supplies messaging tools for the same identity.
type Mailbox struct {
	client *api.Client
}

// New requires an HTTP client that permits 30-second long polls.
func New(server, token string, client *http.Client) (*Mailbox, error) {
	if client != nil && client.Timeout > 0 && client.Timeout <= 30*time.Second {
		return nil, errors.New("Agora HTTP timeout must exceed 30 seconds")
	}
	c, err := api.NewClient(server, token, client)
	if err != nil {
		return nil, err
	}
	return &Mailbox{client: c}, nil
}

// Collect accepts one immediately available delivery for a polling or one-shot agent.
func (m *Mailbox) Collect(ctx context.Context, sink aloop.SignalSink) error {
	return m.receive(ctx, sink, 0)
}

// Listen long-polls independently of other signal sources until cancellation.
// Use it instead of polling this mailbox through Agent.Run.
func (m *Mailbox) Listen(ctx context.Context, sink aloop.SignalSink) {
	delay := time.Second
	for ctx.Err() == nil {
		err := m.receive(ctx, sink, 30)
		if err == nil {
			delay = time.Second
			continue
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error("Agora delivery failed", "error", err, "retry_in", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
			delay = min(2*delay, 30*time.Second)
		}
	}
}

func (m *Mailbox) receive(ctx context.Context, sink aloop.SignalSink, wait int) error {
	lease, err := m.client.Receive(ctx, api.ReceiveRequest{WaitSeconds: wait})
	if err != nil || lease == nil {
		return err
	}
	msg := lease.Message
	entry := aloop.Entry{
		ID: "agora:" + lease.ID, Source: "agora", Ref: msg.ID,
		Summary: fmt.Sprintf("From %s. Participants: %s. %.300s", msg.Sender, strings.Join(msg.Participants, ", "), msg.Body),
	}
	// A crash between the commit and ack can redeliver the same ID with a fresh token.
	if err := sink.Append(entry); err != nil {
		return err
	}
	return m.client.Ack(ctx, lease.ID, lease.Token)
}

// Triage wakes the worker for new or due messages in the agent's inbox.
// Deferred messages remain in the worker's snapshot when other work runs.
func Triage(inbox *aloop.Inbox, next aloop.Triage) aloop.Triage {
	if inbox == nil || next == nil {
		return nil
	}
	return func(ctx context.Context, prompt string, now time.Time, entries []aloop.Entry) (aloop.Plan, error) {
		messages := make(map[string]bool)
		var other []aloop.Entry
		for _, e := range entries {
			if e.Source == "agora" {
				messages[e.ID] = true
			} else {
				other = append(other, e)
			}
		}
		var plan aloop.Plan
		var err error
		if len(other) > 0 {
			plan, err = next(ctx, prompt, now, other)
		}
		if err != nil || len(messages) == 0 {
			return plan, err
		}

		// Status includes arrivals after the snapshot. Only route IDs from entries.
		status, err := inbox.Status()
		if err != nil {
			return aloop.Plan{}, err
		}
		for _, p := range status.Pending {
			if !messages[p.ID] {
				continue
			}
			if p.Deferred && (p.Until.IsZero() || p.Until.After(now)) {
				plan.Defer = append(plan.Defer, aloop.Deferral{ID: p.ID})
			} else {
				plan.Run = append(plan.Run, p.ID)
			}
		}
		return plan, nil
	}
}
