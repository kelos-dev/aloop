package aloop_test

import (
	"context"
	"slices"
	"testing"

	"github.com/kelos-dev/aloop"
)

func TestInteractiveMessageRespond(t *testing.T) {
	var calls int
	m := aloop.InteractiveMessage{
		Choices: []aloop.ChatChoice{
			{ID: "mail", Required: true},
			{ID: "calendar", Checked: true},
			{ID: "docs"},
		},
		Actions: []aloop.ChatAction{{ID: "apply", Run: func(ctx context.Context, choices []string) error {
			calls++
			if !slices.Equal(choices, []string{"mail", "docs"}) {
				t.Errorf("selected %v", choices)
			}
			return ctx.Err()
		}}},
	}
	if err := m.Respond(t.Context(), "apply", []string{"docs", "docs"}); err != nil {
		t.Fatal(err)
	}
	if m.Respond(t.Context(), "apply", []string{"admin"}) != aloop.ErrChatAction ||
		m.Respond(t.Context(), "remove", nil) != aloop.ErrChatAction || calls != 1 {
		t.Fatal("accepted an unavailable choice or action")
	}
}
