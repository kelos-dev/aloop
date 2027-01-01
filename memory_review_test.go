package aloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func reviewAgent(t *testing.T, worker Model) *Agent {
	t.Helper()
	db, err := OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a, err := New(db, "Assist", time.FixedZone("KST", 9*3600), PromptTriage(replies(t)), worker)
	if err != nil {
		t.Fatal(err)
	}
	return a.WithMemory(func() string { return "review@example.invalid" })
}

func TestNightlyReview(t *testing.T) {
	night := time.Date(2027, 1, 4, 18, 0, 0, 0, time.UTC)
	var calls, samples int
	a := reviewAgent(t, modelFunc(func(ctx context.Context, prompt string, input any) (json.RawMessage, error) {
		calls++
		data := input.(map[string]any)
		encoded, err := json.Marshal(data)
		deadline, limited := ctx.Deadline()
		if err != nil || bytes.Contains(encoded, []byte("example.invalid")) || data["tools"] != nil || !limited || time.Until(deadline) > time.Minute {
			t.Fatal("unexpected review metadata or time limit")
		}
		switch prompt {
		case chatReviewProtocol:
			facts := data["facts"].([]Memory)
			msgs := data["messages"].([]reviewMessage)
			if data["forgotten_keys"] != nil || data["user_context"] != nil || len(facts) != 1 || facts[0].Key != "club" || !slices.Equal(facts[0].SourceMessageIDs, []string{"first"}) {
				t.Fatal("chat review included unrelated evidence")
			}
			if len(msgs) != 2 || msgs[0].ID != "first" || msgs[0].Fresh || msgs[1].ID != "next" || !msgs[1].Fresh || msgs[1].Sent.Hour() != 2 || msgs[1].Sent.Day() != 5 || bytes.Contains(encoded, []byte("excluded")) {
				t.Fatal("unexpected messages or local time")
			}
			return json.RawMessage(`{"remove":[{"key":"club","from":["next"]}],"set":[{"key":"guild","text":"Runs the guild.","from":["next","first"]}]}`), nil
		case contextReviewProtocol:
			if calls != 2 || len(data["facts"].([]Memory)) != 2 || data["messages"] != nil || bytes.Contains(encoded, []byte("source_message_ids")) || !slices.Equal(data["forgotten_keys"].([]string), []string{"former"}) {
				t.Fatal("unexpected connected context review input")
			}
			return json.RawMessage(`{"set":[{"key":"club","text":"Still runs the club."},{"key":"team","text":"On the team."}]}`), nil
		default:
			t.Fatal("unexpected worker call")
			return nil, nil
		}
	}))
	a = a.WithUserContext(func(context.Context) ContextSample {
		samples++
		return ContextSample{Data: "Weekly team roster and meeting"}
	})
	p := memoryProfile{
		Facts: []Memory{
			{Key: "club", Text: "Runs the club.", Source: "chat", SourceMessageIDs: []string{"cleared", "first", "forgotten"}},
			{Key: "team", Text: "On the team.", Source: "user_context", UpdatedAt: night.AddDate(-1, 0, 0)},
		},
		ClearedThrough: 1, ReviewedThrough: 2,
		ForgottenKeys: []string{"former"}, ForgottenMessageIDs: []string{"forgotten"},
	}
	if err := a.inbox.db.Update(func(tx *bolt.Tx) error {
		for _, id := range []string{"cleared", "first", "forgotten", "other", "off", "assistant", "notification", "command", "next"} {
			m := ChatMessage{ID: id, Role: "user", Text: "excluded", Sent: night.Add(-time.Hour)}
			scope := a.memoryScope()
			switch id {
			case "first":
				m.Text = "I run the club."
				m.Sent = m.Sent.AddDate(0, 0, -1)
			case "next":
				m.Text = "The club closed. I run the guild now."
				m.Sources = []Entry{{Summary: "excluded"}}
			case "other":
				scope = "elsewhere"
			case "off":
				scope = ""
			case "assistant", "notification":
				m.Role = id
			case "command":
				m.MemoryCommand = true
			}
			if err := putChat(tx, m); err != nil {
				return err
			}
			if scope != "" {
				if err := tx.Bucket(chatProfiles).Put([]byte(id), []byte(scope)); err != nil {
					return err
				}
			}
		}
		return p.save(tx, a.memoryScope())
	}); err != nil {
		t.Fatal(err)
	}
	review := func(at time.Time) {
		t.Helper()
		if err := a.runMemoryReview(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	review(night.Add(-time.Minute))
	if err := a.inbox.SendChat("waiting", "/memory", ""); err != nil {
		t.Fatal(err)
	}
	review(night)
	if calls != 0 || samples != 0 {
		t.Fatal("review ran early or with pending chat")
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	review(night)
	review(night.Add(time.Hour))
	s, err := a.MemorySnapshot()
	if err != nil || len(s.Facts) != 2 || s.Facts[0].LatestSourceMessageID() != "next" || s.Facts[1].UpdatedAt != p.Facts[1].UpdatedAt || !s.Facts[1].ConfirmedAt.After(s.Facts[1].UpdatedAt) || calls != 2 || samples != 1 {
		t.Fatal("expected one complete review with a confirmation")
	}
	want := []MemoryChange{{"club", "Removed"}, {"guild", "Added"}, {"team", "Confirmed"}}
	if s.LastReview == nil || !s.LastReview.At.Equal(night) || !slices.Equal(s.LastReview.Changes, want) {
		t.Fatal("missing review summary")
	}
	review(night.AddDate(0, 0, 4))
	if calls != 2 || samples != 2 {
		t.Fatal("expected one catch-up sample and no review of unchanged evidence")
	}
	for i, command := range []string{"/memory forget guild", "/memory clear"} {
		if err := a.inbox.SendChat(fmt.Sprint(i), command, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := a.MemorySnapshot()
		if err != nil || i == 0 && (s.LastReview == nil || !slices.Equal(s.LastReview.Changes, []MemoryChange{want[0], want[2]})) || i == 1 && s.LastReview != nil {
			t.Fatal("memory command left a review entry behind")
		}
	}
}

func sendReviewChat(t *testing.T, a *Agent, id, text string) {
	t.Helper()
	if err := a.inbox.SendChat(id, text, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestReviewPreservesCorrectionsAcrossNights(t *testing.T) {
	a := reviewAgent(t, replies(t,
		`{"answer":"OK"}`, `{"facts":[{"key":"club","text":"Runs a club."},{"key":"editor","text":"June edits the newsletter."},{"key":"choir","text":"Sings in a choir."}]}`,
		`{"answer":"OK"}`, `{"facts":[]}`,
		`{"remove":[{"key":"club","from":["user:closed"]}]}`,
		`{"answer":"OK"}`, `{"facts":[]}`,
		`{"remove":[{"key":"editor","from":["user:change"]},{"key":"choir","from":["user:change"]}],"set":[
			{"key":"editor","text":"Sam edits the newsletter.","from":["user:change"]},
			{"key":"club","text":"Runs a club.","from":["user:first"]},
			{"key":"club-role","text":"Runs the club.","from":["user:first"]}
		]}`,
		`{"remove":[{"key":"absent"}],"set":[{"key":"club","text":"Runs a club."},{"key":"team","text":"On a team."},{"key":"team","text":"On a team."}]}`,
		`{"answer":"OK"}`, `{"facts":[{"key":"club","text":"Runs a club."}]}`,
	))
	sendReviewChat(t, a, "first", "I run a club, June edits my newsletter and I sing in a choir.")
	sendReviewChat(t, a, "closed", "The club closed.")
	night := time.Date(2027, 1, 5, 3, 0, 0, 0, a.location)
	if err := a.runMemoryReview(t.Context(), night); err != nil {
		t.Fatal(err)
	}
	sendReviewChat(t, a, "change", "Sam replaced June as my newsletter editor. I left the choir.")
	a = a.WithUserContext(func(context.Context) ContextSample { return ContextSample{Data: "Team roster and past club meetings"} })
	if err := a.runMemoryReview(t.Context(), night.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	p, err := a.inbox.memory(a.memoryScope())
	if err != nil || len(p.ForgottenKeys) != 0 || !slices.Equal(p.RemovedKeys, []string{"club", "choir"}) || len(p.Facts) != 2 || p.Facts[1].Key != "team" {
		t.Fatal("stale evidence should not undo a chat removal or prevent learning other facts")
	}
	if f := p.Facts[0]; f.Key != "editor" || f.Text != "Sam edits the newsletter." || !slices.Equal(f.SourceMessageIDs, []string{"user:first", "user:change"}) {
		t.Fatal("a replacement should update the fact and keep its sources")
	}
	sendReviewChat(t, a, "fresh", "I run a club again.")
	p, err = a.inbox.memory(a.memoryScope())
	if err != nil || p.blocked("club") || len(p.Facts) != 3 || !slices.Equal(p.Facts[2].SourceMessageIDs, []string{"user:fresh"}) {
		t.Fatal("a fresh disclosure should restore the fact with its own source")
	}
}

func TestReviewAtCapacity(t *testing.T) {
	for _, source := range []string{"chat", "user_context"} {
		t.Run(source, func(t *testing.T) {
			var p memoryProfile
			for i := range memoryLimit {
				p.Facts = append(p.Facts, Memory{Key: fmt.Sprintf("role-%d", i), Text: fmt.Sprintf("Runs club %d.", i), Source: source})
			}
			var delta reviewDelta
			if err := json.Unmarshal([]byte(`{"remove":[{"key":"role-0"}],"set":[
				{"key":"team","text":"Runs a team."},{"key":"club","text":"Chairs a club."}
			]}`), &delta); err != nil {
				t.Fatal(err)
			}
			var messages []reviewMessage
			want := "team"
			if source == "chat" {
				messages = []reviewMessage{{ID: "first"}, {ID: "next", Fresh: true}}
				p.Facts[0].SourceMessageIDs = []string{"first"}
				delta.Remove[0].From = []string{"first"}
				delta.Set[0].From = []string{"next"}
				delta.Set[1].From = []string{"next"}
			}
			var review MemoryReview
			if !delta.apply(&p, &review, messages) || len(p.Facts) != memoryLimit || p.Facts[memoryLimit-1].Key != want ||
				!slices.Equal(review.Changes, []MemoryChange{{"role-0", "Removed"}, {want, "Added"}}) {
				t.Fatal("expected one addition without evicting another fact")
			}
		})
	}
}

func TestReviewCorrectsDateFromEarlierMessage(t *testing.T) {
	a := reviewAgent(t, replies(t,
		`{"answer":"OK"}`, `{"facts":[{"key":"launch","text":"Launch is on 2027-03-10."}]}`,
		`{"set":[]}`,
		`{"answer":"OK"}`, `{"facts":[]}`,
		`{"set":[{"key":"launch","text":"Launch is on 2027-03-11.","from":["user:date"]}]}`,
	))
	night := time.Date(2027, 1, 5, 3, 0, 0, 0, a.location)
	sendReviewChat(t, a, "date", "My launch is on March 11, 2027.")
	if err := a.runMemoryReview(t.Context(), night); err != nil {
		t.Fatal(err)
	}
	before, err := a.MemorySnapshot()
	if err != nil || len(before.Facts) != 1 {
		t.Fatal("missing launch fact")
	}
	sendReviewChat(t, a, "other", "Hello")
	if err := a.runMemoryReview(t.Context(), night.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	after, err := a.MemorySnapshot()
	if err != nil || len(after.Facts) != 1 || after.Facts[0].Text != "Launch is on 2027-03-11." ||
		!after.Facts[0].ConfirmedAt.Equal(before.Facts[0].ConfirmedAt) || after.Facts[0].LatestSourceMessageID() != "user:date" {
		t.Fatal("an earlier message can correct a date without confirming it again")
	}
}

func TestReviewRequiresFreshConfirmation(t *testing.T) {
	when := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	p := memoryProfile{Facts: []Memory{
		{Key: "club", Text: "Runs a club.", Source: "chat", ConfirmedAt: when},
		{Key: "team", Text: "Leads a team.", Source: "chat", ConfirmedAt: when},
	}}
	var delta reviewDelta
	if err := json.Unmarshal([]byte(`{"set":[
		{"key":"club","text":"Runs  a club.","from":["first"]},
		{"key":"team","text":"Leads a team.","from":["first","next"]}
	]}`), &delta); err != nil {
		t.Fatal(err)
	}
	var review MemoryReview
	if !delta.apply(&p, &review, []reviewMessage{{ID: "first"}, {ID: "next", Fresh: true}}) ||
		!p.Facts[0].ConfirmedAt.Equal(when) || !slices.Equal(review.Changes, []MemoryChange{{"team", "Confirmed"}}) {
		t.Fatal("only a new message can confirm an unchanged fact")
	}
}

func TestReviewMergeFromEarlierEvidence(t *testing.T) {
	when := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, key, text string
		saved           bool
	}{
		{"keep text", "indigo", "Runs Indigo.", true},
		{"use duplicate text", "indigo", "Leads Indigo.", true},
		{"invalid text", "indigo", strings.Repeat("x", 201), false},
		{"missing target", "other", "Leads Indigo.", false},
		{"inferred target", "team", "Leads Indigo.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := memoryProfile{Facts: []Memory{
				{Key: "indigo", Text: "Runs Indigo.", Source: "chat", SourceMessageIDs: []string{"a"}, ConfirmedAt: when},
				{Key: "role", Text: "Leads Indigo.", Source: "chat", SourceMessageIDs: []string{"b"}},
				{Key: "team", Text: "On a team.", Source: "user_context"},
			}}
			var delta reviewDelta
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"remove":[{"key":"role","from":["b"]}],
				"set":[{"key":%q,"text":%q,"from":["a"],"replaces":["role"]}]}`, tc.key, tc.text)), &delta); err != nil {
				t.Fatal(err)
			}
			var review MemoryReview
			if !delta.apply(&p, &review, []reviewMessage{{ID: "a"}, {ID: "b"}, {ID: "next", Fresh: true}}) {
				t.Fatal("an invalid merge should not fail unrelated changes")
			}
			if !tc.saved {
				if len(p.Facts) != 3 || p.Facts[0].Text != "Runs Indigo." || p.Facts[1].Key != "role" || len(p.RemovedKeys) != 0 || len(review.Changes) != 0 {
					t.Fatal("a failed merge should leave all originals intact")
				}
				return
			}
			i := p.factIndex("indigo")
			if len(p.Facts) != 2 || i < 0 || p.Facts[i].Text != tc.text || !p.Facts[i].ConfirmedAt.Equal(when) ||
				!slices.Equal(p.Facts[i].SourceMessageIDs, []string{"a", "b"}) || !slices.Equal(p.RemovedKeys, []string{"role"}) {
				t.Fatal("a merge should keep both sources without confirming from old messages")
			}
		})
	}
}

func TestReviewRestoresKeyFromNewMessage(t *testing.T) {
	p := memoryProfile{
		Facts:       []Memory{{Key: "editor", Text: "June is my editor.", Source: "chat", SourceMessageIDs: []string{"first"}}},
		RemovedKeys: []string{"newsletter-editor"},
	}
	var delta reviewDelta
	if err := json.Unmarshal([]byte(`{"remove":[{"key":"editor","from":["next"]}],"set":[
		{"key":"newsletter-editor","text":"Sam is my editor.","from":["next"]}
	]}`), &delta); err != nil {
		t.Fatal(err)
	}
	if !delta.apply(&p, &MemoryReview{}, []reviewMessage{{ID: "first"}, {ID: "next", Fresh: true}}) ||
		len(p.Facts) != 1 || p.Facts[0].Key != "newsletter-editor" || p.Facts[0].LatestSourceMessageID() != "next" ||
		!slices.Equal(p.RemovedKeys, []string{"editor"}) {
		t.Fatal("fresh evidence should replace an ended role even under a previously removed key")
	}
}

func TestNightlyReviewFailure(t *testing.T) {
	const chatChange = `{"set":[{"key":"team","text":"Leads Juniper.","from":["user:a"]}]}`
	for _, tc := range []struct {
		name   string
		output []string
	}{
		{"missing citation", []string{`{"remove":[{"key":"team"}]}`}},
		{"unknown citation", []string{`{"set":[{"key":"team","text":"Leads Juniper.","from":["user:a","user:b"]}]}`}},
		{"unknown action", []string{chatChange, `{"tool":"notify"}`}},
		{"confirm chat", []string{chatChange, `{"set":[{"key":"team","text":"Leads Juniper."}]}`}},
		{"replace chat", []string{chatChange, `{"set":[{"key":"team","text":"Left Juniper."}]}`}},
		{"remove chat", []string{chatChange, `{"remove":[{"key":"team"}]}`}},
		{"merge chat", []string{chatChange, `{"set":[{"key":"role","text":"Leads Juniper.","replaces":["team"]}]}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := reviewAgent(t, replies(t, `{"answer":"OK"}`, `{"facts":[{"key":"team","text":"Works on Juniper."}]}`))
			if err := a.inbox.SendChat("a", "I lead Juniper.", ""); err != nil {
				t.Fatal(err)
			}
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			a = a.WithUserContext(func(context.Context) ContextSample { return ContextSample{Data: "Juniper roster"} })
			a.worker = replies(t, tc.output...)
			at := time.Date(2027, 1, 7, 3, 0, 0, 0, a.location)
			for range 2 {
				if err := a.runMemoryReview(t.Context(), at); err != nil {
					t.Fatal(err)
				}
			}
			p, err := a.inbox.memory(a.memoryScope())
			if err != nil || p.ReviewDay != "2027-01-07" || p.LastReview != nil || p.ReviewedThrough != 0 || p.Digest != "" || len(p.Facts) != 1 || p.Facts[0].Text != "Works on Juniper." {
				t.Fatal("failed review committed changes or missed the daily attempt")
			}
			a.worker = replies(t, chatChange, `{"set":[]}`)
			if err := a.runMemoryReview(t.Context(), at.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			p, err = a.inbox.memory(a.memoryScope())
			if err != nil || p.LastReview == nil || p.ReviewedThrough == 0 || p.Digest == "" || p.Facts[0].Text != "Leads Juniper." {
				t.Fatal("next night did not retry both steps")
			}
		})
	}
}

func TestReviewMessageLimit(t *testing.T) {
	var batches []int
	a := reviewAgent(t, modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		messages := input.(map[string]any)["messages"].([]reviewMessage)
		batches = append(batches, len(messages))
		return json.RawMessage(`{"remove":[]}`), nil
	}))
	if err := a.inbox.db.Update(func(tx *bolt.Tx) error {
		for i := range 35 {
			id := fmt.Sprint(i)
			if err := putChat(tx, ChatMessage{Role: "user", ID: id, Text: "Hello"}); err != nil {
				return err
			}
			if err := tx.Bucket(chatProfiles).Put([]byte(id), []byte(a.memoryScope())); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for day := range 3 {
		if err := a.runMemoryReview(t.Context(), time.Date(2027, 1, 4+day, 5, 0, 0, 0, a.location)); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(batches, []int{32, 3}) {
		t.Fatal("expected remaining messages the next night")
	}
}

func TestReviewAfterForget(t *testing.T) {
	a := reviewAgent(t, replies(t,
		`{"answer":"OK"}`, `{"facts":[{"key":"club","text":"Runs the club."},{"key":"editor","text":"Has an editor."}]}`,
		`{"answer":"OK"}`, `{"facts":[{"key":"mentor","text":"Has a mentor."}]}`,
		`{"answer":"OK"}`, `{"facts":[]}`,
	))
	for _, turn := range []struct{ id, text string }{
		{"source", "I run the club and have an editor."},
		{"other", "I run the club. I have a mentor too."},
		{"forget", "/memory forget club"},
		{"fresh", "I run the club again and I now have a design partner."},
	} {
		if err := a.inbox.SendChat(turn.id, turn.text, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	a.worker = modelFunc(func(_ context.Context, prompt string, input any) (json.RawMessage, error) {
		data := input.(map[string]any)
		messages := data["messages"].([]reviewMessage)
		facts := data["facts"].([]Memory)
		if prompt != chatReviewProtocol || len(messages) != 1 || messages[0].ID != "user:fresh" || !messages[0].Fresh || data["forgotten_keys"] != nil || len(facts) != 2 {
			t.Fatal("review must exclude earlier mentions even when they support another fact")
		}
		for _, f := range facts {
			if len(f.SourceMessageIDs) != 0 {
				t.Fatal("review mentioned excluded evidence")
			}
		}
		return json.RawMessage(`{"set":[{"key":"club","text":"Runs the club.","from":["user:fresh"]},{"key":"partner","text":"Has a design partner.","from":["user:fresh"]}]}`), nil
	})
	if err := a.runMemoryReview(t.Context(), time.Date(2027, 1, 7, 3, 0, 0, 0, a.location)); err != nil {
		t.Fatal(err)
	}
	p, err := a.inbox.memory(a.memoryScope())
	if err != nil || len(p.Facts) != 4 || p.blocked("club") || !slices.Equal(p.Facts[2].SourceMessageIDs, []string{"user:fresh"}) || p.Facts[3].Key != "partner" || p.ReviewedThrough <= p.ClearedThrough {
		t.Fatal("a new disclosure should restore only fresh evidence and allow unrelated learning")
	}
	if p.Facts[0].LatestSourceMessageID() != "user:source" || p.Facts[1].LatestSourceMessageID() != "user:other" {
		t.Fatal("forget removed another fact's source link")
	}
}

func TestReviewWithoutForgetPosition(t *testing.T) {
	a := reviewAgent(t, replies(t, `{"answer":"OK"}`, `{"facts":[]}`))
	if err := a.inbox.SendChat("a", "I organize a meetup.", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.inbox.saveReview(a.memoryScope(), memoryProfile{ForgottenKeys: []string{"meetup"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := a.runMemoryReview(t.Context(), time.Date(2027, 1, 7, 3, 0, 0, 0, a.location)); err != nil {
		t.Fatal(err)
	}
	p, err := a.inbox.memory(a.memoryScope())
	if err != nil || p.ClearedThrough == 0 || p.ReviewedThrough != p.ClearedThrough {
		t.Fatal("missing position should exclude existing messages from the first review")
	}
}

func TestReviewWithUnavailableSources(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sample ContextSample
	}{
		{"partial", ContextSample{Data: "Weekly meeting and roster", Unavailable: []string{"Docs"}}},
		{"empty", ContextSample{Unavailable: []string{"Docs", "Gmail"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := reviewAgent(t, replies(t, `{"answer":"OK"}`, `{"facts":[]}`))
			p := memoryProfile{Facts: []Memory{
				{Key: "team", Text: "Works on Juniper.", Source: "user_context"},
				{Key: "role", Text: "Organizes workshops.", Source: "user_context"},
			}}
			if err := a.inbox.saveReview(a.memoryScope(), p, true); err != nil {
				t.Fatal(err)
			}
			if err := a.inbox.SendChat("a", "I lead Juniper and organize workshops.", ""); err != nil {
				t.Fatal(err)
			}
			if err := a.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			a = a.WithUserContext(func(context.Context) ContextSample { return tc.sample })
			output := []string{`{"remove":[{"key":"role","from":["user:a"]}],"set":[{"key":"workshops","text":"Organizes workshops.","from":["user:a"]},{"key":"team","text":"Leads Juniper.","from":["user:a"]}]}`}
			if tc.sample.Data != nil {
				output = append(output, `{"set":[{"key":"group","text":"Runs a weekly meeting."}]}`)
			}
			a.worker = replies(t, output...)
			if err := a.runMemoryReview(t.Context(), time.Date(2027, 1, 7, 3, 0, 0, 0, a.location)); err != nil {
				t.Fatal(err)
			}
			got, err := a.inbox.memory(a.memoryScope())
			if err != nil || got.ReviewedThrough == 0 || len(got.Facts) != len(output)+1 || (got.Digest != "") != (tc.sample.Data != nil) {
				t.Fatal("review did not apply the available evidence")
			}
			if team := got.Facts[1]; team.Key != "team" || team.Source != "chat" || team.LatestSourceMessageID() != "user:a" {
				t.Fatal("cited chat should supersede an inference")
			}
		})
	}
}
