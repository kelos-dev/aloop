package aloop

import (
	"context"
	"errors"
	"slices"
)

// InteractiveMessage is a live, application-owned message in Chat. Render it
// from current state on each read. It has no transcript entry or model input.
type InteractiveMessage struct {
	ID      string // Stable across updates and unique among visible messages.
	Text    string
	Details []string
	Choices []ChatChoice
	Actions []ChatAction
	Running bool
}

// ChatChoice offers an optional or required selection for a message's actions.
type ChatChoice struct {
	ID, Label string
	Checked   bool
	Required  bool
}

// ChatAction handles an explicit user submission. Run receives selected choice
// IDs in display order and must enforce any application-specific permissions.
// The console passes the HTTP request context to Run. Use an application
// context for work that must continue after the handler returns.
type ChatAction struct {
	ID, Label string
	Run       func(context.Context, []string) error
}

var ErrChatAction = errors.New("chat action or choice unavailable")

// Respond dispatches only actions and choices still offered by this message.
// A required choice is always included, even when a disabled checkbox is omitted.
func (m InteractiveMessage) Respond(ctx context.Context, action string, choices []string) error {
	for _, a := range m.Actions {
		if a.ID != action || a.Run == nil {
			continue
		}
		var selected []string
		for _, c := range m.Choices {
			if c.Required || slices.Contains(choices, c.ID) {
				selected = append(selected, c.ID)
			}
		}
		for _, id := range choices {
			if !slices.Contains(selected, id) {
				return ErrChatAction
			}
		}
		return a.Run(ctx, selected)
	}
	return ErrChatAction
}
