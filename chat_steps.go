package aloop

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	chatQuestionLimit = 20
	chatTextLimit     = 64 << 10
)

// ChatAttempt is a private snapshot of the latest attempt to answer a question.
type ChatAttempt struct {
	ID       string
	Question string
	Attempts int
	Running  bool
	Error    string
	Steps    []ChatStep
}

// ChatStep contains the input and output at an Aloop call boundary.
type ChatStep struct {
	Kind, Tool, Prompt, Input, Output, Saved, Error string
	Running                                         bool
	Duration                                        time.Duration
}

type chatSteps struct {
	mu        sync.Mutex
	questions []*chatRecording
}

type chatRecording struct {
	started    time.Time
	questionID string
	mu         *sync.Mutex
	ChatAttempt
}

// EnableChatSteps enables in-memory diagnostics for this inbox. Call it before
// starting the agent and console. Recordings can contain private source data.
func (i *Inbox) EnableChatSteps() {
	i.steps = &chatSteps{}
}

// ChatStepsEnabled reports whether the console should offer Chat diagnostics.
func (i *Inbox) ChatStepsEnabled() bool { return i.steps != nil }

// ChatAttemptIDs lets the dashboard discard expired recordings without
// loading their contents. The IDs are unrelated to message IDs.
func (i *Inbox) ChatAttemptIDs() []string {
	if i.steps == nil {
		return nil
	}
	i.steps.mu.Lock()
	defer i.steps.mu.Unlock()
	ids := make([]string, len(i.steps.questions))
	for n, r := range i.steps.questions {
		ids[n] = r.ID
	}
	return ids
}

// ChatSteps returns no data for questions outside the recording window.
func (i *Inbox) ChatSteps(id string) ChatAttempt {
	if i.steps == nil {
		return ChatAttempt{}
	}
	i.steps.mu.Lock()
	defer i.steps.mu.Unlock()
	for _, r := range i.steps.questions {
		if r.questionID == id {
			snapshot := r.ChatAttempt
			snapshot.Steps = slices.Clone(snapshot.Steps)
			return snapshot
		}
	}
	return ChatAttempt{}
}

func (s *chatSteps) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.questions = nil
}

func (s *chatSteps) begin(q ChatMessage) *chatRecording {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &chatRecording{
		questionID: q.ID, mu: &s.mu,
		ChatAttempt: ChatAttempt{ID: rand.Text(), Question: q.Text, Attempts: 1, Running: true},
	}
	for j, previous := range s.questions {
		if previous.questionID == q.ID {
			r.Attempts += previous.Attempts
			s.questions = slices.Delete(s.questions, j, j+1)
			break
		}
	}
	if len(s.questions) == chatQuestionLimit {
		s.questions = slices.Delete(s.questions, 0, 1)
	}
	s.questions = append(s.questions, r)
	return r
}

// A fallback can be delivered successfully even though the request failed.
func (r *chatRecording) fallback(reason string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Error = stepText(reason)
}

func (r *chatRecording) done(err error) {
	if r == nil {
		return
	}
	message := stepText(err)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Running = false
	if err != nil {
		r.Error = message
	}
}

// The chat loop runs one call at a time. Publish its input before waiting for
// the provider so the dashboard can inspect a stalled call.
func (r *chatRecording) start(kind, prompt string, input any) {
	if r == nil {
		return
	}
	step := ChatStep{Kind: kind, Prompt: stepText(prompt), Input: stepText(input), Running: true}
	if call, ok := input.(toolCall); ok {
		step.Tool = stepText(call.Tool)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Steps = append(r.Steps, step)
	r.started = time.Now()
}

func (r *chatRecording) finish(output any, err error) {
	if r == nil {
		return
	}
	duration := time.Since(r.started)
	text, message := stepText(output), stepText(err)
	r.mu.Lock()
	defer r.mu.Unlock()
	step := &r.Steps[len(r.Steps)-1]
	step.Duration, step.Running = duration, false
	step.Output, step.Error = text, message
}

func (r *chatRecording) saved(facts []Memory) {
	if r == nil {
		return
	}
	var saved []fact
	for _, m := range facts {
		if m.LatestSourceMessageID() == r.questionID {
			saved = append(saved, fact{Key: m.Key, Text: m.Text})
		}
	}
	if len(saved) == 0 {
		return
	}
	text := stepText(saved)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Steps[len(r.Steps)-1].Saved = text
}

// Custom context values and errors can implement their own formatting. A
// failure there must never interrupt the call or change its return value.
func stepText(value any) (text string) {
	const unavailable = "[could not record]"
	defer func() {
		if recover() != nil {
			text = unavailable
		}
	}()
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		text = v
	case error:
		text = v.Error()
	case WebResult:
		text = v.Summary
		if len(v.Links) > 0 {
			text += "\n" + strings.Join(v.Links, "\n")
		}
	case json.RawMessage:
		text = string(v)
	default:
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return unavailable
		}
		text = strings.TrimSuffix(buf.String(), "\n")
	}
	if len(text) > chatTextLimit {
		const marker = "\n[truncated]"
		end := chatTextLimit - len(marker)
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		return text[:end] + marker
	}
	return strings.Clone(text)
}
