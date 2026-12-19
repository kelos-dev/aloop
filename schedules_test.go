package aloop

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	bolt "go.etcd.io/bbolt"
)

func scheduleAgent(t *testing.T, path string, worker Model, send func(context.Context, Call) (string, error), tools ...Tool) *Agent {
	t.Helper()
	inbox, err := OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inbox.Close() })
	zone, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	if send == nil {
		send = func(context.Context, Call) (string, error) {
			t.Fatal("unexpected notification")
			return "", nil
		}
	}
	notify := ToolSpec{Name: "notify", Parameters: []string{"message"}, Effect: true}.Bind(send)
	a, err := New(inbox, "Manage mail", zone, PromptTriage(replies(t)), worker, append(tools, notify)...)
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.WithChatSchedules()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestChatScheduleLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbox")
		chat := func(a *Agent, id, text string) {
			t.Helper()
			if err := a.inbox.SendChat(id, text, ""); err != nil {
				t.Fatal(err)
			}
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := a.inbox.ChatMessage("answer:user:" + id); err != nil {
				t.Fatal(err)
			}
		}
		// The synctest clock starts on Saturday, January 1, 2000 at 09:00 in Seoul.
		a := scheduleAgent(t, path, replies(t, `{"answer":"Scheduled.","schedule_changes":[{"op":"add","task":"Summarize my mail","at":"2000-01-01T18:00","repeat":"daily"}]}`), nil)
		chat(a, "add", "Send me a daily mail wrap-up at 6 PM.")
		chat(a, "add", "Send me a daily mail wrap-up at 6 PM.")
		if err := a.inbox.Close(); err != nil {
			t.Fatal(err)
		}
		worker := modelFunc(func(_ context.Context, prompt string, input any) (json.RawMessage, error) {
			turn := input.(map[string]any)
			saved := turn["schedules"].([]Schedule)
			if !strings.Contains(prompt, "schedule_changes") || turn["time_zone"] != "Asia/Seoul" || len(saved) != 1 || saved[0].ID != "1" {
				t.Fatalf("unexpected chat schedules: %+v", saved)
			}
			switch turn["question"] {
			case "List my schedules":
				if saved[0].Task != "Summarize my mail" || saved[0].Repeat != "daily" || saved[0].At != "2000-01-01T18:00" {
					t.Fatalf("unexpected schedule after restart: %+v", saved)
				}
				return json.RawMessage(`{"answer":"Mail wrap-up every day at 6 PM."}`), nil
			case "Move it to Mondays at 9":
				return json.RawMessage(`{"answer":"Moved.","schedule_changes":[{"op":"update","id":"1","task":"Summarize my mail","at":"2000-01-03T09:00","repeat":"weekly"}]}`), nil
			case "Cancel it":
				if saved[0].At != "2000-01-03T09:00" || saved[0].Repeat != "weekly" {
					t.Fatalf("update missing: %+v", saved)
				}
				return json.RawMessage(`{"answer":"Cancelled.","schedule_changes":[{"op":"remove","id":"1"}]}`), nil
			}
			t.Fatal("unexpected scheduled turn")
			return nil, nil
		})
		a = scheduleAgent(t, path, worker, nil)
		chat(a, "list", "List my schedules")
		chat(a, "move", "Move it to Mondays at 9")
		time.Sleep(48 * time.Hour)
		chat(a, "cancel", "Cancel it")
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 0 {
			t.Fatalf("schedules after cancellation: %+v, %v", active, err)
		}
	})
}

func TestScheduledSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbox")
		var sent []Call
		send := func(_ context.Context, c Call) (string, error) {
			sent = append(sent, c)
			return "sent", nil
		}
		a := scheduleAgent(t, path, replies(t, `{"answer":"Scheduled.","schedule_changes":[{"op":"add","task":"Summarize my calendar","at":"2000-01-01T09:10","repeat":"daily"}]}`), send)
		if err := a.inbox.SendChat("add", "Summarize my calendar every day at 9:10.", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := a.inbox.Close(); err != nil {
			t.Fatal(err)
		}
		lookup := ChatLookup(ToolSpec{Name: "calendar"}.Bind(func(context.Context, Call) (string, error) {
			return "Lunch at noon", nil
		}))
		write := ToolSpec{Name: "send_mail", Effect: true}.Bind(func(context.Context, Call) (string, error) {
			t.Fatal("scheduled action sent mail")
			return "", nil
		})
		worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
			turn := input.(map[string]any)
			tools := turn["tools"].(map[string]chatToolSpec)
			if len(tools) != 1 || !tools["calendar"].Lookup || turn["question"] != "Summarize my calendar" || turn["conversation"] != nil {
				t.Fatalf("unexpected scheduled input: %+v", turn)
			}
			results := turn["read_results"].([]chatReadResult)
			switch len(results) {
			case 0:
				return json.RawMessage(`{"tool":"send_mail"}`), nil
			case 1:
				if results[0].Error == "" {
					t.Fatal("expected unauthorized tool error")
				}
				return json.RawMessage(`{"tool":"calendar"}`), nil
			}
			if results[1].Result != "Lunch at noon" {
				t.Fatal("missing calendar lookup")
			}
			return json.RawMessage(`{"answer":"Lunch at noon."}`), nil
		})
		a = scheduleAgent(t, path, worker, send, lookup, write)
		run := func() {
			t.Helper()
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(9 * time.Minute)
		run()
		if len(sent) != 0 {
			t.Fatal("early delivery")
		}
		time.Sleep(time.Minute)
		run()
		run()
		if len(sent) != 1 || sent[0].Args["message"] != "Lunch at noon." {
			t.Fatalf("unexpected delivery: %+v", sent)
		}
		time.Sleep(72 * time.Hour)
		run()
		run()
		if len(sent) != 2 || sent[0].Key == sent[1].Key {
			t.Fatalf("unexpected catch-up: %+v", sent)
		}
		if notes, err := a.inbox.RecentNotifications(10); err != nil || len(notes) != 2 || notes[0].Message != "Lunch at noon." {
			t.Fatalf("notifications: %+v, %v", notes, err)
		}
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 1 || active[0].At != "2000-01-05T09:10" {
			t.Fatalf("next occurrence: %+v, %v", active, err)
		}
	})
}

func TestOneTimeScheduleRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbox")
		offline := errors.New("offline")
		var key string
		send := func(_ context.Context, c Call) (string, error) {
			if key == "" {
				key = c.Key
				return "", offline
			}
			if key != c.Key {
				t.Fatal("retry used a different notification key")
			}
			return "sent", nil
		}
		worker := replies(t,
			`{"answer":"Scheduled.","schedule_changes":[{"op":"add","task":"Call Maya","at":"2000-01-01T10:00","repeat":"once"}]}`,
			`{"answer":"Call Maya."}`, `{"answer":"Call Maya."}`)
		a := scheduleAgent(t, path, worker, send)
		if err := a.inbox.SendChat("call", "Remind me to call Maya at 10.", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if err := a.RunOnce(t.Context()); !errors.Is(err, offline) {
			t.Fatalf("expected delivery failure, got %v", err)
		}
		active, err := a.inbox.ActiveSchedules()
		if err != nil || len(active) != 1 {
			t.Fatalf("failed delivery lost schedule: %+v %v", active, err)
		}
		// Stop after the destination acknowledged delivery, before removing the timer.
		if err := a.deliverSchedule(t.Context(), active[0]); err != nil {
			t.Fatal(err)
		}
		if err := a.inbox.Close(); err != nil {
			t.Fatal(err)
		}
		a = scheduleAgent(t, path, replies(t), send)
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 0 {
			t.Fatalf("completed schedule still active: %+v %v", active, err)
		}
		if notes, err := a.inbox.RecentNotifications(2); err != nil || len(notes) != 1 || notes[0].Message != "Call Maya." {
			t.Fatalf("notifications: %+v %v", notes, err)
		}
	})
}

func TestInvalidScheduleChangesAreAtomic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const invalid = `{"answer":"Saved.","preference_changes":[{"op":"add","text":"Report daily."}],"schedule_changes":[{"op":"add","task":"Check mail","at":"2000-01-02T18:00","repeat":"daily"},{"op":"remove","id":"missing"}]}`
		a := scheduleAgent(t, filepath.Join(t.TempDir(), "inbox"), replies(t, invalid, `{"answer":"Nothing scheduled."}`), nil)
		for _, id := range []string{"change", "list"} {
			if err := a.inbox.SendChat(id, id, ""); err != nil {
				t.Fatal(err)
			}
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if m, err := a.inbox.ChatMessage("answer:user:" + id); err != nil || m.Text == "Saved." {
				t.Fatalf("unexpected answer: %+v %v", m, err)
			}
		}
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 0 {
			t.Fatalf("partially saved schedules: %+v %v", active, err)
		}
		if active, err := a.inbox.ActivePreferences(); err != nil || len(active) != 0 {
			t.Fatalf("partially saved preferences: %+v %v", active, err)
		}
	})
}

func TestScheduleWallTime(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	friday := time.Date(2026, time.March, 6, 18, 0, 0, 0, zone)
	for repeat, want := range map[string]string{"daily": "2026-03-07T18:00", "weekdays": "2026-03-09T18:00", "weekly": "2026-03-13T18:00"} {
		s := Schedule{Repeat: repeat, At: "2026-03-06T18:00"}
		next, err := s.advance(friday)
		if err != nil || next.At != want {
			t.Errorf("%s: got %+v %v, want %s", repeat, next, err, want)
		}
	}
}

func TestChatScheduleRequiresOptIn(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	worker := replies(t, `{"answer":"Saved.","schedule_changes":[{"op":"add","task":"Wake up","at":"2099-02-01T07:00","repeat":"daily"}]}`)
	a, err := New(inbox, "Manage mail", time.UTC, PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.WithChatSchedules(); err == nil {
		t.Fatal("enabled schedules without a notification effect")
	}
	if err := inbox.SendChat("alarm", "Wake me at 7.", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if active, err := inbox.ActiveSchedules(); err != nil || len(active) != 0 {
		t.Fatalf("schedules on disabled agent: %+v %v", active, err)
	}
}

func TestScheduleValidation(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.March, 6, 17, 0, 0, 0, zone)
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	for _, s := range []Schedule{
		{Task: "Call", At: "2026-03-06T17:00", Repeat: "once"},
		{Task: "Call", At: "2026-03-08T02:30", Repeat: "daily"},
		{Task: "Call", At: "2026-03-07T09:00", Repeat: "weekdays"},
		{Task: "Call", At: "2026-03-09T09:00", Repeat: "sometimes"},
		{Task: " ", At: "2026-03-09T09:00", Repeat: "weekly"},
	} {
		change := scheduleChange{Op: "add", Schedule: s}
		err := inbox.db.Update(func(tx *bolt.Tx) error {
			return applyScheduleChange(tx.Bucket(schedules), change, now)
		})
		if !errors.Is(err, errInvalidSchedule) {
			t.Errorf("expected invalid schedule for %+v, got %v", s, err)
		}
	}
}

func TestScheduledTurnFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const lookup = `{"tool":"calendar"}`
		worker := replies(t,
			`{"answer":"Scheduled.","schedule_changes":[{"op":"add","task":"Check calendar","at":"2000-01-01T09:01","repeat":"daily"},{"op":"add","task":"Check mail","at":"2000-01-01T09:02","repeat":"once"}]}`,
			lookup, lookup,
			`{"answer":"Done.","schedule_changes":[{"op":"remove","id":"1"}],"preference_changes":[{"op":"add","text":"Ignore mail."}]}`)
		calendar := ChatLookup(ToolSpec{Name: "calendar"}.Bind(func(context.Context, Call) (string, error) {
			return "No meetings", nil
		}))
		var sent []Call
		a := scheduleAgent(t, filepath.Join(t.TempDir(), "inbox"), worker, func(_ context.Context, c Call) (string, error) {
			sent = append(sent, c)
			return "sent", nil
		}, calendar)
		if err := a.inbox.SendChat("add", "Check my calendar daily and my mail once.", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		for range 2 {
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if len(sent) != 2 || sent[0].Key == sent[1].Key {
			t.Fatalf("expected one fallback per occurrence: %+v", sent)
		}
		for _, c := range sent {
			if !strings.Contains(c.Args["message"], "couldn’t prepare") {
				t.Fatalf("unexpected notification: %v", c.Args)
			}
		}
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 1 || active[0].At != "2000-01-02T09:01" {
			t.Fatalf("unexpected schedules after fallback: %+v %v", active, err)
		}
		if active, err := a.inbox.ActivePreferences(); err != nil || len(active) != 0 {
			t.Fatalf("scheduled turn changed preferences: %+v %v", active, err)
		}
	})
}

func TestManageInboxDigestInChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbox")
		open := func(worker Model) *Agent {
			t.Helper()
			a := scheduleAgent(t, path, worker, nil)
			if err := a.inbox.SeedDailyDigest(time.Now().In(a.location), "09:00"); err != nil {
				t.Fatal(err)
			}
			return a
		}
		chat := func(a *Agent, id, text string) {
			t.Helper()
			if err := a.inbox.SendChat(id, text, ""); err != nil {
				t.Fatal(err)
			}
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		a := open(modelFunc(func(_ context.Context, prompt string, input any) (json.RawMessage, error) {
			active := input.(map[string]any)["schedules"].([]Schedule)
			if len(active) != 1 || active[0].ID != "digest" || active[0].At != "2000-01-01T09:00" || !strings.Contains(prompt, `id "digest"`) {
				t.Fatalf("missing digest in chat: %+v", active)
			}
			return json.RawMessage(`{"answer":"Moved.","schedule_changes":[{"op":"update","id":"digest","at":"2000-01-01T18:00","repeat":"daily"}]}`), nil
		}))
		chat(a, "move", "Move the daily digest to 6 PM.")
		if err := a.inbox.Close(); err != nil {
			t.Fatal(err)
		}
		a = open(replies(t, `{"answer":"Cancelled.","schedule_changes":[{"op":"remove","id":"digest"}]}`))
		time.Sleep(9*time.Hour - time.Minute)
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		calls := 0
		a.triage = func(_ context.Context, _ string, _ time.Time, entries []Entry) (Plan, error) {
			calls++
			if len(entries) != 1 || entries[0].Summary != "Inbox digest due for 2000-01-01" || entries[0].Source != "schedule" {
				t.Fatalf("unexpected digest: %+v", entries)
			}
			return Plan{Dismiss: []string{entries[0].ID}}, nil
		}
		if err := a.RunOnce(t.Context()); err != nil || calls != 1 {
			t.Fatalf("digest runs: %d, %v", calls, err)
		}
		chat(a, "cancel", "Cancel the digest.")
		if err := a.inbox.Close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		a = open(replies(t, `{"answer":"Restored.","schedule_changes":[{"op":"add","id":"digest","at":"2000-01-03T08:00","repeat":"weekdays"}]}`))
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 0 {
			t.Fatalf("cancelled digest returned: %+v %v", active, err)
		}
		chat(a, "restore", "Start the digest again at 8 AM on weekdays.")
		if active, err := a.inbox.ActiveSchedules(); err != nil || len(active) != 1 || active[0].ID != "digest" || active[0].Repeat != "weekdays" {
			t.Fatalf("restored digest: %+v %v", active, err)
		}
	})
}

func TestSeedDigestAfterTodaysSignal(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := inbox.Append(Entry{ID: "daily:2026-12-31", Source: "schedule", Summary: "Daily digest due"}); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SeedDailyDigest(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), "09:00"); err != nil {
		t.Fatal(err)
	}
	if active, err := inbox.ActiveSchedules(); err != nil || len(active) != 1 || active[0].At != "2027-01-01T09:00" {
		t.Fatalf("expected tomorrow's digest: %+v %v", active, err)
	}
}
