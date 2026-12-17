// Command demo runs the personal agent's mail and notification tools on one
// synthetic message. Its scripted worker requires no account or network access.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/examples/personal/internal/personal"
)

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, out io.Writer) error {
	dir, err := os.MkdirTemp("", "aloop-demo-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, folder := range []string{"new", "cur"} {
		if err := os.Mkdir(filepath.Join(dir, folder), 0700); err != nil {
			return err
		}
	}
	const mail = "From: Maya <maya@example.org>\r\nSubject: Design review\r\n\r\nThe review moved to Friday at 3 PM."
	if err := os.WriteFile(filepath.Join(dir, "new", "meeting"), []byte(mail), 0600); err != nil {
		return err
	}
	mailbox, err := personal.OpenMaildir(dir)
	if err != nil {
		return err
	}
	notes, err := personal.OpenNotifications(filepath.Join(dir, "notifications"), out)
	if err != nil {
		return err
	}
	inbox, err := aloop.OpenInbox(filepath.Join(dir, "inbox.db"))
	if err != nil {
		return err
	}
	defer inbox.Close()

	source := aloop.SignalSourceFunc(func(ctx context.Context, sink aloop.SignalSink) error {
		mail, err := mailbox.Collect(ctx, sink)
		if err != nil {
			return err
		}
		return sink.Append(mail...)
	})
	triage := func(_ context.Context, _ string, _ time.Time, entries []aloop.Entry) (aloop.Plan, error) {
		return aloop.Plan{Run: []string{entries[0].ID}}, nil
	}
	tools := personal.Tools(personal.MailSources{Maildir: mailbox}, nil, notes)
	agent, err := aloop.New(inbox, "Notify me about meeting changes.", time.UTC, triage, worker{}, tools...)
	if err != nil {
		return err
	}
	for range 2 {
		if err := agent.RunOnce(ctx, source); err != nil {
			return err
		}
	}
	status, err := inbox.Status()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "After two polls: %d received, %d pending, %d notification sent.\n", status.Received, len(status.Pending), status.Effects["notify"])
	return err
}

type worker struct{}

func (worker) Complete(_ context.Context, _ string, input any) (json.RawMessage, error) {
	var turn struct {
		Inbox   []aloop.Entry
		History []struct{ Result string }
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &turn); err != nil {
		return nil, err
	}
	id := turn.Inbox[0].ID
	switch len(turn.History) {
	case 0:
		return json.Marshal(map[string]string{"tool": "read_email", "entry": id})
	case 1:
		return json.Marshal(map[string]any{"tool": "notify", "entry": id, "args": map[string]string{"message": turn.History[0].Result}})
	default:
		return json.Marshal(map[string][]string{"done": {id}})
	}
}
