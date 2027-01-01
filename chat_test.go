package aloop

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestConversationUsesDigestSources(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	err = inbox.Append(Entry{"a", "email", "ref-a", "Design review"}, Entry{"b", "email", "ref-b", "Newsletter"}, Entry{"daily", "schedule", "today", "Digest due"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	notify := ToolSpec{Name: "notify", Effect: true, Parameters: []string{"message"}}.Bind(func(context.Context, Call) (string, error) { calls++; return "file", nil })
	read := ToolSpec{Name: "read_email"}.Bind(func(_ context.Context, c Call) (string, error) {
		if c.Entry.Ref != "ref-a" {
			t.Fatalf("accessed unrelated message: %v", c.Entry)
		}
		return "Tuesday at 10:30", nil
	})
	worker := replies(t,
		`{"tool":"notify","entry":"daily","email_sources":["a"],"args":{"message":"Maya moved the design review."}}`,
		`{"done":["a","b","daily"]}`,
		`{"tool":"read_email","entry":"b"}`, `{"tool":"read_email","entry":"a"}`, `{"answer":"Tuesday at 10:30"}`)
	a, err := New(inbox, "Manage mail", time.UTC, PromptTriage(replies(t, `{"run":["daily"],"dismiss":["b"],"defer":[{"id":"a"}]}`)), worker, notify, ChatRead(read))
	if err != nil {
		t.Fatal(err)
	}
	if err = a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	thread, err := inbox.ChatMessages("", 10)
	if err != nil || calls != 1 || len(thread) != 1 || len(thread[0].Sources) != 2 || thread[0].Sources[0].ID != "daily" || thread[0].Sources[1].ID != "a" {
		t.Fatalf("digest sources: %#v %v", thread, err)
	}
	if err = inbox.SendChat("one", "When?", ""); err != nil {
		t.Fatal(err)
	}
	if err = a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer, err := inbox.ChatMessage("answer:user:one")
	if err != nil || answer.Text != "Tuesday at 10:30" || len(answer.Sources) != 1 || answer.Sources[0].ID != "a" {
		t.Fatalf("answer: %#v %v", answer, err)
	}
}

func TestReplyToAnswerUsesConversationSources(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	email := Entry{ID: "maya", Source: "email", Ref: "r1"}
	if err := inbox.PublishNotification("deadline", "The review is due Friday.", email); err != nil {
		t.Fatal(err)
	}
	read := ToolSpec{Name: "read_email"}.Bind(func(_ context.Context, c Call) (string, error) {
		if c.Entry != email {
			t.Fatalf("unexpected source: %+v", c.Entry)
		}
		return "Please review by Friday at noon.", nil
	})
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		turn := input.(map[string]any)
		if turn["question"] == "When is the review due?" {
			return json.RawMessage(`{"answer":"Friday."}`), nil
		}
		target := turn["reply_target"].(*ChatMessage)
		if turn["question"] == "Which day was that?" {
			sources := turn["sources"].(map[string]Entry)
			if target == nil || target.ID != "answer:user:detail" || len(sources) != 1 || sources[email.ID] != email {
				t.Fatalf("unexpected reply context: target=%+v sources=%v", target, sources)
			}
			return json.RawMessage(`{"answer":"Friday."}`), nil
		}
		if target == nil || target.Text != "Friday." {
			t.Fatalf("unexpected reply target: %+v", target)
		}
		results := turn["read_results"].([]chatReadResult)
		if len(results) == 0 {
			return json.RawMessage(`{"tool":"read_email","entry":"maya"}`), nil
		}
		if results[0].Result != "Please review by Friday at noon." {
			t.Fatalf("unexpected read result: %+v", results)
		}
		return json.RawMessage(`{"answer":"Maya asked for the review by noon."}`), nil
	})
	a, err := New(inbox, "Manage mail", time.UTC, PromptTriage(replies(t)), worker, ChatRead(read))
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("when", "When is the review due?", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("detail", "What exactly did Maya say?", "answer:user:when"); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer, err := inbox.ChatMessage("answer:user:detail")
	if err != nil || len(answer.Sources) != 1 || answer.Sources[0] != email {
		t.Fatalf("answer: %+v, error: %v", answer, err)
	}
	if err := inbox.PublishNotification("invoice", "An invoice arrived.", Entry{ID: "invoice", Source: "email"}); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("day", "Which day was that?", answer.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer, err = inbox.ChatMessage("answer:user:day")
	if err != nil || len(answer.Sources) != 1 || answer.Sources[0] != email {
		t.Fatalf("answer did not retain the target's source: %+v, error: %v", answer, err)
	}
}

func TestImportedNotificationSources(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	for _, tc := range []struct{ entry, ref string }{{"gmail:me@example.org:abc", "abc"}, {"email:mail@example.org", ""}, {"maildir:letter", "letter"}, {"daily:today", ""}} {
		key := effectKey(tc.entry, "notify")
		if err = inbox.record(key, Receipt{Entry: tc.entry, Tool: "notify"}, nil); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err = inbox.ImportNotification(key, "Update", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		n, err := inbox.ChatMessage("note:" + key)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(tc.entry, "daily:") {
			if len(n.Sources) != 0 {
				t.Fatal("unexpected email attribution")
			}
		} else if len(n.Sources) != 1 || n.Sources[0].ID != tc.entry || n.Sources[0].Ref != tc.ref {
			t.Fatalf("source: %v", n)
		}
	}
	messages, err := inbox.ChatMessages("", 10)
	if err != nil || len(messages) != 4 {
		t.Fatalf("imported %d messages: %v", len(messages), err)
	}
}

func TestQueuedChatTurnsSeePreviousAnswer(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	for _, q := range []string{"first", "second"} {
		if err = inbox.SendChat(q, q, ""); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		calls++
		turn := input.(map[string]any)
		history := turn["conversation"].([]ChatMessage)
		switch calls {
		case 1:
			if turn["question"] != "first" || len(history) != 0 {
				t.Fatal("first turn saw a future message")
			}
		case 2:
			if turn["question"] != "second" || len(history) != 2 || history[0].Text != "first" || history[1].Text != "Received." {
				t.Fatalf("missing earlier answer: %v", history)
			}
		default:
			t.Fatal("answered a turn more than once")
		}
		return json.RawMessage(`{"answer":"Received."}`), nil
	})
	a, err := New(inbox, "Handle mail", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err = a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("handled %d questions", calls)
	}
}

func TestRecentNotifications(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	for _, key := range []string{"one", "two", "three"} {
		if err := inbox.ImportNotification(key, "Reading "+key, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := inbox.SendChat(key, "A question", ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := inbox.RecentNotifications(2)
	if err != nil || len(got) != 2 || got[0].Key != "three" || got[1].Key != "two" || got[0].Message != "Reading three" {
		t.Fatalf("notifications %+v, error %v", got, err)
	}
}

func TestChatReadSelection(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	neverCall := func(context.Context, Call) (string, error) {
		t.Fatal("unauthorized tool call")
		return "", nil
	}
	write := ToolSpec{Name: "write", Effect: true}.Bind(neverCall)
	triage := PromptTriage(replies(t))
	if _, err := New(inbox, "test", time.UTC, triage, replies(t), ChatRead(write)); err == nil {
		t.Fatal("accepted effect tool for chat")
	}
	if _, err := New(inbox, "test", time.UTC, triage, replies(t), ChatLookup(write)); err == nil {
		t.Fatal("accepted effect tool for chat lookup")
	}
	lookup := ToolSpec{Name: "lookup"}.Bind(neverCall)
	read := ToolSpec{Name: "read", Parameters: []string{"part"}}.Bind(func(_ context.Context, c Call) (string, error) {
		return c.Args["part"], nil
	})
	mail := ToolSpec{Name: "read_email"}.Bind(neverCall)
	agent, err := New(inbox, "test", time.UTC, triage, replies(t), ChatRead(read), ChatLookup(lookup), mail, write)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := agent.specs["lookup"]; !ok {
		t.Fatal("missing lookup in signal worker tools")
	}
	sources := map[string]Entry{"event": {ID: "event"}}
	for _, c := range []toolCall{
		{Tool: "read_email", Entry: "event"},
		{Tool: "read"},
		{Tool: "lookup", Entry: "event"},
		{Tool: "write", Entry: "event"},
		{Tool: "read", Entry: "unrelated", Args: map[string]string{"part": "one"}},
		{Tool: "read", Entry: "event", Args: map[string]string{"other": "one"}},
	} {
		if _, err := agent.readChat(t.Context(), c, sources); err == nil {
			t.Fatalf("accepted chat call %+v", c)
		}
	}
}

func TestPublishNotificationReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	inbox, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	source := Entry{ID: "release:42", Source: "release", Summary: "Published"}
	const key = "release:42/published"
	if err := inbox.PublishNotification(key, "Ready", source); err != nil {
		t.Fatal(err)
	}
	first, err := inbox.ChatMessage("note:" + key)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, err = OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.PublishNotification(key, "Ready", source); err != nil {
		t.Fatal(err)
	}
	if err := inbox.PublishNotification(key, "Different", source); err == nil {
		t.Fatal("accepted conflicting text")
	}
	if err := inbox.PublishNotification(key, "Ready"); err == nil {
		t.Fatal("accepted conflicting sources")
	}
	notes, err := inbox.RecentNotifications(10)
	if err != nil || len(notes) != 1 || notes[0].Key != key || !notes[0].Sent.Equal(first.Sent) {
		t.Fatalf("notifications %+v, error %v", notes, err)
	}
}

func TestChatReadPosition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	inbox, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("one", "Question", ""); err != nil {
		t.Fatal(err)
	}
	q, err := inbox.nextChat()
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.answerChat(q, chatReply{Answer: "Answer"}, nil, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c", "d"} {
		if err := inbox.PublishNotification(key, key); err != nil {
			t.Fatal(err)
		}
	}
	page := func(before, after string, limit int) ChatPage {
		t.Helper()
		p, err := inbox.ConversationPage(before, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := page("", "", 2)
	if p.FirstUnread != "answer:user:one" || len(p.Chat) != 2 || p.Chat[0].ID != p.FirstUnread || !p.Chat[0].Unread || p.Later != "note:a" {
		t.Fatalf("opening unread backlog: %+v", p)
	}
	history := page(p.Older, "", 2)
	if len(history.Chat) != 1 || history.Chat[0].ID != q.ID || history.Chat[0].Unread {
		t.Fatalf("earlier history: %+v", history)
	}
	next := page("", p.Later, 2)
	if len(next.Chat) != 2 || next.Chat[0].ID != "note:b" || next.Later != "note:c" {
		t.Fatalf("later history: %+v", next)
	}
	for _, id := range []string{"note:c", "note:c", "note:a"} {
		if err := inbox.MarkChatRead(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, err = OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	p = page("", "", 2)
	if p.FirstUnread != "note:d" || len(p.Chat) != 2 || p.Chat[0].Unread || !p.Chat[1].Unread || p.Later != "" {
		t.Fatalf("restored position: %+v", p)
	}
}

func TestReadTrackingStartsAfterExistingHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	inbox, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.PublishNotification("past", "Already in history"); err != nil {
		t.Fatal(err)
	}
	if err := inbox.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(chatRead) }); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, err = OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.PublishNotification("arrival", "New arrival"); err != nil {
		t.Fatal(err)
	}
	page, err := inbox.ConversationPage("", "", 10)
	if err != nil || len(page.Chat) != 2 || page.Chat[0].Unread || page.FirstUnread != "note:arrival" {
		t.Fatalf("read position after upgrade: %+v, %v", page, err)
	}
}
