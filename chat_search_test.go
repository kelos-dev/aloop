package aloop

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

func searchInbox(t testing.TB) *Inbox {
	t.Helper()
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inbox.Close() })
	return inbox
}

func TestChatSearch(t *testing.T) {
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		turn := input.(map[string]any)
		if !turn["tools"].(map[string]chatToolSpec)["search_chat"].Lookup {
			t.Fatal("missing chat lookup")
		}
		history := turn["conversation"].([]ChatMessage)
		if len(history) != 24 || history[0].ID != "note:0" {
			t.Fatal("expected only recent notifications in context")
		}
		results := turn["read_results"].([]chatReadResult)
		if len(results) == 0 {
			return json.RawMessage(`{"tool":"search_chat","args":{"query":"  회의  inDIG  "}}`), nil
		}
		want := "2025-06-02 01:00:00 [notification] Indigo 회의록\n" +
			"2025-06-02 01:00:00 [assistant] 회의는 Indigo에서 열립니다\n" +
			"2025-06-02 01:00:00 [user] INDIGO 회의는 언제인가요?"
		if results[0].Result != want {
			t.Fatal("expected only the three earlier matches in reverse order with local dates")
		}
		return json.RawMessage(`{"answer":"Found three messages."}`), nil
	})
	base := scheduleAgent(t, filepath.Join(t.TempDir(), "inbox"), worker, nil)
	a, err := base.WithChatSearch()
	if err != nil {
		t.Fatal(err)
	}
	if base.chatReads["search_chat"].Lookup || base.scheduledLookups["search_chat"].Lookup || !a.scheduledLookups["search_chat"].Lookup {
		t.Fatal("search should be available only on the opted-in agent")
	}
	err = a.inbox.db.Update(func(tx *bolt.Tx) error {
		for _, m := range []ChatMessage{
			{ID: "user:q", Role: "user", Text: "INDIGO 회의는 언제인가요?"},
			{ID: "answer:user:q", Role: "assistant", Text: "회의는 Indigo에서 열립니다"},
			{ID: "note:meeting", Role: "notification", Text: "Indigo 회의록"},
			{ID: "user:m", Role: "user", Text: "/memory forget indigo-회의", MemoryCommand: true},
			{ID: "answer:user:m", Role: "assistant", Text: "Forgot indigo-회의", MemoryCommand: true},
		} {
			m.Sent = time.Date(2025, 6, 1, 16, 0, 0, 0, time.UTC)
			if err := putChat(tx, m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for n := range 24 {
		if err := a.inbox.PublishNotification(fmt.Sprint(n), "Indigo update"); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.inbox.SendChat("search", "Find the Indigo 회의", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.inbox.ChatMessage("answer:user:search"); err != nil {
		t.Fatal(err)
	}
}

func TestChatSearchLimits(t *testing.T) {
	inbox := searchInbox(t)
	for n := range 11 {
		text := strings.Repeat("K", 500) + fmt.Sprintf("회의%02d", n) + strings.Repeat("가", 500)
		if err := inbox.PublishNotification(fmt.Sprint(n), text); err != nil {
			t.Fatal(err)
		}
	}
	got, err := inbox.searchChat(t.Context(), "회의", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 11 || !strings.Contains(lines[10], "More matches") || !utf8.ValidString(got) || len(got) > 10*1024 {
		t.Fatal("expected ten bounded excerpts and a truncation notice")
	}
	for n, line := range lines[:10] {
		if !strings.Contains(line, fmt.Sprintf("회의%02d", 10-n)) || !strings.HasSuffix(line, "…") {
			t.Fatalf("missing match or incorrect order at position %d", n)
		}
	}
	got, err = inbox.searchChat(t.Context(), "회의 missing", time.UTC)
	if err != nil || got != "No matching chat messages." {
		t.Fatalf("expected no matches, error %v", err)
	}
}

func TestSignalWorkerCannotSearchChat(t *testing.T) {
	inbox := searchInbox(t)
	if err := inbox.Append(Entry{ID: "mail", Source: "email", Summary: "Meeting"}); err != nil {
		t.Fatal(err)
	}
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		if _, ok := input.(map[string]any)["tools"].(map[string]ToolSpec)["search_chat"]; ok {
			t.Fatal("search advertised to signal worker")
		}
		return json.RawMessage(`{"tool":"search_chat","entry":"mail","args":{"query":"meeting"}}`), nil
	})
	a, err := New(inbox, "Manage mail", time.UTC, PromptTriage(replies(t, `{"run":["mail"]}`)), worker)
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.WithChatSearch()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid worker tool selection") {
		t.Fatalf("expected rejection of signal worker search, got %v", err)
	}
}

func BenchmarkSearchChat(b *testing.B) {
	inbox := searchInbox(b)
	err := inbox.db.Update(func(tx *bolt.Tx) error {
		for n := range 50000 {
			m := ChatMessage{
				ID: fmt.Sprintf("note:%d", n), Role: "notification",
				Text: fmt.Sprintf("Project %d has a design review on Tuesday. Bring the drawings and the materials list.", n),
				Sent: time.Unix(int64(n), 0).UTC(),
			}
			if err := putChat(tx, m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := inbox.searchChat(b.Context(), "project wednesday", time.UTC); err != nil {
			b.Fatal(err)
		}
	}
}
