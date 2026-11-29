package dashboard

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

type shortcutSignal struct {
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	App     string    `json:"app,omitempty"`
	Summary string    `json:"summary"`
}

func (s shortcutSignal) entry() (aloop.Entry, error) {
	s.Summary = strings.TrimSpace(s.Summary)
	s.App = strings.TrimSpace(s.App)
	if s.At.IsZero() || s.Summary == "" || len(s.Summary) > 4096 {
		return aloop.Entry{}, errors.New("Supply an ISO 8601 timestamp with a time zone and a summary of up to 4096 bytes.")
	}
	at := s.At.Format("2 Jan 2006, 15:04 (UTC-07:00)")
	e := aloop.Entry{Ref: s.At.Format(time.RFC3339Nano)}
	switch s.Kind {
	case "calendar":
		if s.App != "" {
			return e, errors.New("Omit app from a calendar signal.")
		}
		e.Source = "iphone_calendar"
		e.Summary = "Calendar agenda as of " + at + "\n" + s.Summary
	case "notification":
		if s.App == "" || len(s.App) > 128 {
			return e, errors.New("Supply an app name of up to 128 bytes.")
		}
		e.Source = "app_notification"
		e.Summary = s.App + " at " + at + "\n" + s.Summary
	default:
		return e, errors.New("Choose calendar or notification for kind.")
	}
	// Identify the phone's occurrence independently of request timing and JSON formatting.
	key, err := json.Marshal([]string{s.At.UTC().Format(time.RFC3339Nano), s.App, s.Summary})
	if err != nil {
		return e, err
	}
	e.ID = fmt.Sprintf("shortcuts:%s:%x", s.Kind, sha256.Sum256(key))
	return e, nil
}

func registerShortcuts(mux *http.ServeMux, auth dashboardAuth, showToken func(http.ResponseWriter, *http.Request, string)) {
	inbox := auth.inbox
	mux.Handle("POST /inbox", http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if status := auth.status(w, r); status != http.StatusOK {
			if status == http.StatusUnauthorized && browserNavigation(r) {
				http.Redirect(w, r, loginURL(&url.URL{Path: "/inbox"}, ""), http.StatusSeeOther)
				return
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		switch r.PostFormValue("shortcuts") {
		case "connect":
			token, err := inbox.ConnectShortcuts()
			if errors.Is(err, aloop.ErrShortcutsConnected) {
				http.Redirect(w, r, "/inbox#shortcuts", http.StatusSeeOther)
				return
			}
			if err != nil {
				http.Error(w, "Could not create the Shortcuts token.", http.StatusInternalServerError)
				return
			}
			showToken(w, r, token)
		case "disconnect":
			if err := inbox.DisconnectShortcuts(); err != nil {
				http.Error(w, "Could not revoke the Shortcuts token.", http.StatusInternalServerError)
				return
			}
			http.Redirect(w, r, "/inbox#shortcuts", http.StatusSeeOther)
		default:
			http.Error(w, "Unknown Shortcuts action.", http.StatusBadRequest)
		}
	})))

	mux.HandleFunc("POST /api/shortcuts/signals", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if auth.password == "" || !strings.EqualFold(scheme, "Bearer") || token == "" {
			shortcutsUnauthorized(w)
			return
		}
		valid, err := inbox.ShortcutsTokenValid(token)
		if err != nil {
			http.Error(w, "Could not check the Shortcuts token.", http.StatusInternalServerError)
			return
		}
		if !valid {
			shortcutsUnauthorized(w)
			return
		}
		if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
			http.Error(w, "Choose JSON for the Shortcuts request body.", http.StatusUnsupportedMediaType)
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		var signal shortcutSignal
		if err := dec.Decode(&signal); err != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "Invalid Shortcuts JSON. Check the field names, timestamp and size.", http.StatusBadRequest)
			return
		}
		entry, err := signal.entry()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := inbox.Append(entry); err != nil {
			slog.Error("Shortcuts signal could not be saved", "error", err)
			http.Error(w, "Could not save the signal. Retry the same request.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"accepted"}`)
	})
}

func shortcutsUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="aloop shortcuts"`)
	http.Error(w, "A valid Shortcuts token is required.", http.StatusUnauthorized)
}
