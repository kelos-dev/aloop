package console

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

func (cfg Config) setupMessage(memory aloop.MemorySnapshot, now time.Time) aloop.InteractiveMessage {
	review := memory.Initial
	if !memory.Enabled || review == nil || (!review.FinishedAt.IsZero() && now.Sub(review.FinishedAt) > 10*time.Minute) {
		return aloop.InteractiveMessage{}
	}
	m := reviewMessage(review, now.Location())
	if cfg.RetryInitialLearning != nil && (review.Stage == "partial" || review.Stage == "failed") {
		m.Actions = []aloop.ChatAction{{ID: "retry", Label: "Try again", Run: func(context.Context, []string) error {
			return cfg.RetryInitialLearning()
		}}}
	}
	return m
}

func reviewMessage(review *aloop.InitialLearning, zone *time.Location) aloop.InteractiveMessage {
	m := aloop.InteractiveMessage{ID: "memory"}
	m.Running = review.FinishedAt.IsZero()
	switch review.Stage {
	case "queued":
		m.Text = "Getting ready to learn about you"
	case "reading":
		m.Text = "Reviewing recent activity"
	case "organizing":
		m.Text = "Organizing what I’ve learned about you"
	case "failed":
		m.Text = "I couldn’t finish setting up memory"
	case "partial":
		m.Text = "I could only review part of your activity"
	case "complete":
		m.Text = "Initial review complete"
	}
	if m.Running {
		m.Details = append(m.Details, strings.Join(review.Sources, " · "))
	} else if review.Stage != "failed" {
		saved := "No new facts to save"
		if review.Learned == 1 {
			saved = "Saved 1 fact"
		} else if review.Learned > 1 {
			saved = fmt.Sprintf("Saved %d facts", review.Learned)
		}
		m.Details = append(m.Details, saved+" · "+review.FinishedAt.In(zone).Format("02 Jan 2006, 15:04 MST"))
	}
	if len(review.Unavailable) > 0 {
		m.Details = append(m.Details, "Couldn’t fully read "+strings.Join(review.Unavailable, ", ")+".")
	}
	return m
}

func (cfg Config) chatAction(auth dashboardAuth) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if status := auth.status(w, r); status != http.StatusOK {
			http.Error(w, http.StatusText(status), status)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid chat action.", http.StatusBadRequest)
			return
		}
		id := r.URL.Query().Get("message")
		var message aloop.InteractiveMessage
		if id == "memory" && cfg.Memory != nil {
			snapshot, err := cfg.Memory()
			if err != nil {
				http.Error(w, "Unable to load memory.", http.StatusInternalServerError)
				return
			}
			message = cfg.setupMessage(snapshot, time.Now())
		} else if cfg.InteractiveMessages != nil {
			for _, candidate := range cfg.InteractiveMessages() {
				if candidate.ID == id {
					message = candidate
					break
				}
			}
		}
		err := message.Respond(r.Context(), r.URL.Query().Get("action"), slices.Collect(maps.Keys(r.PostForm)))
		if errors.Is(err, aloop.ErrChatAction) {
			http.Error(w, "This action is no longer available. Refresh Chat and try again.", http.StatusConflict)
			return
		}
		if err != nil {
			slog.Error("Chat action failed", "interaction", id, "error", err)
			http.Error(w, "Unable to complete the action.", http.StatusInternalServerError)
			return
		}
		if browserNavigation(r) {
			http.Redirect(w, r, "/chat", http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
