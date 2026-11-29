// Package dashboard serves the personal agent's web interface.
package dashboard

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/internal/personal"
)

//go:embed page.html assets
var files embed.FS

var page = template.Must(template.ParseFS(files, "page.html"))

type group struct {
	Label, Icon string
	Count       int
}

type view struct {
	Quotes                                        map[string]string
	Title, Path, Time, Date, Daily, Zone, Filter  string
	Received, Pending, Handled, Deferred, Effects int
	Sources, Actions                              []group
	Signals                                       []aloop.PendingSignal
	Messages                                      []personal.Notification
	Chat                                          []aloop.ChatMessage
	Reply                                         *aloop.ChatMessage
	Draft                                         *chatDraft
	RequestID, Older, PushPublicKey               string
	Location                                      *time.Location
	Locked, SignedIn, LoginFailed, Remember       bool
	ReturnTo                                      string
	PrivateEnabled                                bool
	GoogleConfigured, DriveConnected              bool
	GoogleEmail, GoogleMessage                    string
	ShortcutsConnected                            bool
	ShortcutsToken                                string
}

// Handler serves public totals and password-protected personal content.
func Handler(inbox *aloop.Inbox, notifications *personal.Notifications, zone *time.Location, daily, password string, google *personal.GoogleConnection, push *BrowserPush) http.Handler {
	mux := http.NewServeMux()
	auth := dashboardAuth{inbox, password}
	auth.register(mux)
	if google != nil {
		registerGoogle(mux, google, inbox, auth)
	}
	if push != nil {
		push.register(mux, auth)
	}
	assets, err := fs.Sub(files, "assets")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /assets/{name}", http.StripPrefix("/assets", http.FileServerFS(assets)))
	render := func(w http.ResponseWriter, r *http.Request, draft *chatDraft, shortcutsToken string) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; worker-src 'self'; manifest-src 'self'; connect-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; form-action 'self' https://accounts.google.com; frame-ancestors 'none'; base-uri 'none'")
		now := time.Now().In(zone)
		v := view{
			Path: r.URL.Path, Draft: draft, Date: now.Format("Mon, 02 Jan 2006"), Time: now.Format("15:04:05 MST"),
			Daily: daily, Zone: zone.String(), Location: zone, PrivateEnabled: password != "",
		}
		code := http.StatusOK
		v.SignedIn = draft == nil && auth.hasSession(r)
		if draft != nil {
			v.Locked = true
			v.LoginFailed = r.PostForm.Has("password")
			v.Remember = r.PostForm.Get("remember") == "on"
		} else if v.Path == "/login" {
			target := signInTarget(r.URL.Query().Get("next"))
			if v.SignedIn {
				http.Redirect(w, r, target.String(), http.StatusSeeOther)
				return
			}
			v.Path, v.ReturnTo = target.Path, target.String()
			v.Locked = true
			if !v.PrivateEnabled {
				code = http.StatusForbidden
			}
			retry := r.URL.Query().Get("retry")
			v.Remember = retry == "remember"
			v.LoginFailed = retry == "password" || v.Remember
		} else if v.Path != "/" && !v.SignedIn {
			code = auth.basicStatus(w, r)
			v.Locked = code != http.StatusOK
			if v.Locked {
				target := signInTarget(r.URL.RequestURI())
				if code == http.StatusUnauthorized && browserNavigation(r) {
					http.Redirect(w, r, loginURL(target, ""), http.StatusSeeOther)
					return
				}
				v.ReturnTo = target.String()
			}
		}
		v.Title = map[string]string{"/": "Overview", "/inbox": "Signal inbox", "/notifications": "Notifications", "/chat": "Chat"}[v.Path]
		var err error
		if v.Path == "/inbox" && !v.Locked {
			v.ShortcutsConnected, err = inbox.ShortcutsConnected()
			v.ShortcutsToken = shortcutsToken
			if google != nil {
				v.GoogleConfigured = true
				v.GoogleEmail, v.DriveConnected = google.Status()
				v.GoogleMessage = googleMessage(r.URL.Query().Get("google"))
			}
		}
		if !v.Locked && err == nil {
			if v.Path == "/chat" {
				err = v.loadChat(inbox, r.URL.Query())
				if errors.Is(err, aloop.ErrChatMessage) {
					http.NotFound(w, r)
					return
				}
			} else if v.Path == "/notifications" {
				if push != nil {
					v.PushPublicKey = push.options.VAPIDPublicKey
				}
				v.Messages, err = notifications.Recent(30)
			} else {
				var status aloop.InboxStatus
				status, err = inbox.Status()
				if err == nil {
					v.summarize(status, r.URL.Query().Get("state"))
				}
			}
		}
		var buf bytes.Buffer
		if err == nil {
			err = page.Execute(&buf, v)
		}
		if err != nil {
			slog.Error("Dashboard request failed", "path", v.Path, "error", err)
			http.Error(w, "Unable to load the dashboard.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		_, _ = buf.WriteTo(w)
	}
	registerChat(mux, inbox, auth, func(w http.ResponseWriter, r *http.Request) {
		render(w, r, &chatDraft{Request: r.PostForm.Get("request"), Message: r.PostForm.Get("message"), Reply: r.PostForm.Get("reply")}, "")
	})
	registerShortcuts(mux, auth, func(w http.ResponseWriter, r *http.Request, token string) { render(w, r, nil, token) })
	for _, pattern := range []string{"GET /{$}", "GET /inbox", "GET /notifications", "GET /chat", "GET /login"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { render(w, r, nil, "") })
	}
	return mux
}

func (v *view) summarize(s aloop.InboxStatus, filter string) {
	v.Received, v.Pending = s.Received, len(s.Pending)
	v.Handled = v.Received - v.Pending
	if filter == "pending" || filter == "deferred" {
		v.Filter = filter
	}
	sources := map[string]int{}
	for _, signal := range s.Pending {
		sources[signal.Source]++
		if signal.Deferred {
			v.Deferred++
		}
		if v.Path == "/inbox" && (v.Filter == "" || (v.Filter == "deferred") == signal.Deferred) {
			v.Signals = append(v.Signals, signal)
		}
	}
	v.Sources = []group{{"Email", "mail", sources["email"]}, {"Daily schedule", "calendar", sources["schedule"]}}
	for _, g := range []group{{"iPhone Calendar", "calendar", sources["iphone_calendar"]}, {"App notifications", "bell", sources["app_notification"]}} {
		if g.Count > 0 {
			v.Sources = append(v.Sources, g)
		}
	}
	if other := v.Pending - sources["email"] - sources["schedule"] - sources["iphone_calendar"] - sources["app_notification"]; other > 0 {
		v.Sources = append(v.Sources, group{"Other signals", "signal", other})
	}
	for _, count := range s.Effects {
		v.Effects += count
	}
	v.Actions = []group{{"Notifications sent", "bell", s.Effects["notify"]}, {"Tasks created", "check", s.Effects["create_task"]}, {"Due dates updated", "calendar", s.Effects["update_due"]}}
	if other := v.Effects - s.Effects["notify"] - s.Effects["create_task"] - s.Effects["update_due"]; other > 0 {
		v.Actions = append(v.Actions, group{"Other actions", "bolt", other})
	}
}
