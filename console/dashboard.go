// Package console serves the bundled web interface for an aloop inbox.
package console

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

//go:embed page.html kelos.html assets
var files embed.FS

var page = template.Must(template.New("page.html").Funcs(template.FuncMap{"markdown": renderMarkdown}).ParseFS(files, "page.html", "kelos.html"))

type group struct {
	Label, Icon string
	Count       int
}

type view struct {
	KelosEnabled bool
	Kelos        *kelosView
	aloop.ChatPage
	ChatStepsEnabled                              bool
	ChatAttemptIDs                                []string
	QuestionID                                    string
	QuestionPending                               bool
	Attempt                                       aloop.ChatAttempt
	Quotes                                        map[string]string
	Title, Path, Time, Date, Daily, Zone, Filter  string
	Received, Pending, Handled, Deferred, Effects int
	Sources, Actions                              []group
	Signals                                       []aloop.PendingSignal
	Messages                                      []aloop.Notification
	Preferences                                   []aloop.Preference
	MemoryConfigured, ChatSchedules               bool
	Memory                                        aloop.MemorySnapshot
	Reply                                         *aloop.ChatMessage
	Draft                                         *chatDraft
	RequestID, PushPublicKey, ChatScriptVersion   string
	Location                                      *time.Location
	Locked, SignedIn, LoginFailed, Remember       bool
	ReturnTo                                      string
	PrivateEnabled                                bool
	Interactions                                  []aloop.InteractiveMessage
	Setup                                         aloop.InteractiveMessage
	Google                                        *aloop.InteractiveMessage
	GoogleMessage                                 string
	OpenConnections, ShowFacts                    bool
	MergedPRsEnabled                              bool
	MergedPRs                                     *mergeView
}

// Config controls the console served at the root of an HTTP server.
type Config struct {
	// Location sets the display time zone. The default is UTC.
	Location *time.Location
	// Password enables private views. An empty password enables only the public overview.
	Password string
	// ChatSchedules links to the chat composer for schedule management.
	ChatSchedules bool
	// DailyAt displays a fixed local digest time for agents without chat schedules.
	DailyAt     string
	Google      GoogleConnection
	BrowserPush *BrowserPush
	// Kelos enables the private Session dashboard.
	Kelos *Kelos
	// Artifacts enables private artifact viewing and the publisher API.
	Artifacts *Artifacts
	// MergedPRs enables private GitHub merge activity.
	MergedPRs *MergedPRs
	// Memory enables the private, read-only Memory page for the current profile.
	Memory func() (aloop.MemorySnapshot, error)
	// RetryInitialLearning queues a partial or failed review for the current profile.
	RetryInitialLearning func() error
	// InteractiveMessages returns current private Chat messages. IDs must be
	// unique and stable. The console reserves "memory" for the initial review.
	InteractiveMessages func() []aloop.InteractiveMessage
}

// New returns an HTTP handler for the same open inbox used by the agent.
// The caller owns the inbox, HTTP server, and any browser push delivery loop.
func New(inbox *aloop.Inbox, cfg Config) (http.Handler, error) {
	if inbox == nil {
		return nil, errors.New("console requires an inbox")
	}
	if cfg.Kelos != nil && cfg.Password == "" {
		return nil, errors.New("Kelos requires a dashboard password")
	}
	if cfg.Kelos != nil && cfg.Kelos.countsToken == cfg.Password {
		return nil, errors.New("Kelos message counts require a token distinct from the dashboard password")
	}
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	if cfg.MergedPRs != nil && (cfg.Password == "" || cfg.Password == cfg.MergedPRs.token) {
		return nil, errors.New("merged PRs require a dashboard password distinct from the GitHub token")
	}
	if cfg.BrowserPush != nil && cfg.BrowserPush.inbox != inbox {
		return nil, errors.New("browser push must use the console inbox")
	}
	mux := http.NewServeMux()
	auth := dashboardAuth{inbox, cfg.Password}
	auth.register(mux)
	if cfg.Google != nil {
		if err := registerGoogle(mux, cfg.Google, inbox, auth); err != nil {
			return nil, err
		}
	}
	if cfg.BrowserPush != nil {
		cfg.BrowserPush.register(mux, auth)
	}
	assets, err := fs.Sub(files, "assets")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /assets/{name}", http.StripPrefix("/assets", http.FileServerFS(assets)))
	chatScript, err := fs.ReadFile(assets, "chat.js")
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(chatScript)
	chatScriptVersion := hex.EncodeToString(digest[:8])
	render := func(w http.ResponseWriter, r *http.Request, draft *chatDraft) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; worker-src 'self'; manifest-src 'self'; connect-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; form-action 'self' https://accounts.google.com; frame-ancestors 'none'; base-uri 'none'")
		now := time.Now().In(cfg.Location)
		v := view{
			KelosEnabled:     cfg.Kelos != nil,
			MemoryConfigured: cfg.Memory != nil, ChatSchedules: cfg.ChatSchedules && cfg.Password != "",
			Path: r.URL.Path, Draft: draft, Date: now.Format("Mon, 02 Jan 2006"), Time: now.Format("15:04:05 MST"),
			Daily: cfg.DailyAt, Zone: cfg.Location.String(), Location: cfg.Location, PrivateEnabled: cfg.Password != "",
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
		v.Title = map[string]string{"/": "Overview", "/inbox": "Signal inbox", "/notifications": "Notifications", "/chat": "Chat", "/chat/steps": "Steps", "/preferences": "Agent preferences", "/memory": "Memory", "/kelos": "Kelos"}[v.Path]
		if strings.HasPrefix(v.Path, "/artifacts/") {
			v.Title = "Artifact"
		}
		if v.Path == "/merged-prs" {
			v.Title = "Merged PRs"
		}
		var err error
		if !v.Locked {
			v.MergedPRsEnabled = cfg.MergedPRs != nil && (v.SignedIn || v.Path != "/")
			if cfg.Memory != nil && (v.Path == "/memory" || v.Path == "/chat") {
				v.Memory, err = cfg.Memory()
				if err != nil {
					slog.Error("Could not load memory", "error", err)
					http.Error(w, "Unable to load memory.", http.StatusInternalServerError)
					return
				}
				if !v.Memory.Enabled {
					v.Memory.Initial = nil
				}
				if v.Path == "/memory" && v.Memory.Initial != nil && !v.Memory.Initial.FinishedAt.IsZero() {
					v.Setup = reviewMessage(v.Memory.Initial, cfg.Location)
				}
			}
			if v.Path == "/chat/steps" {
				v.QuestionID = r.URL.Query().Get("question")
				question, _ := inbox.ChatMessage(v.QuestionID)
				v.QuestionPending = question.Pending
				v.Attempt = inbox.ChatSteps(v.QuestionID)
			} else if v.Path == "/chat" {
				v.ChatStepsEnabled = inbox.ChatStepsEnabled()
				v.ChatAttemptIDs = inbox.ChatAttemptIDs()
				v.ChatScriptVersion = chatScriptVersion
				query := r.URL.Query()
				err = v.loadChat(inbox, query)
				v.Setup = cfg.setupMessage(v.Memory, now)
				v.ShowFacts = v.MemoryConfigured && query.Has("facts")
				if cfg.Google != nil {
					v.Google = googleMessage(cfg.Google)
					v.GoogleMessage = googleResult(query.Get("google"))
					welcome := v.Google.Text == "" && len(v.Chat) == 0
					connected := query.Get("google") == "connected" && v.Setup.Text == ""
					v.OpenConnections = welcome || connected || query.Has("connect") || v.GoogleMessage != ""
				}
				if cfg.InteractiveMessages != nil {
					v.Interactions = cfg.InteractiveMessages()
				}
				if errors.Is(err, aloop.ErrChatMessage) {
					http.NotFound(w, r)
					return
				}
			} else if v.Path == "/kelos" {
				v.Kelos = cfg.Kelos.view(r.Context(), r.URL.Query().Get("session"), cfg.Location)
			} else if v.Path == "/preferences" {
				v.Preferences, err = inbox.ActivePreferences()
			} else if v.Path == "/notifications" {
				if cfg.BrowserPush != nil {
					v.PushPublicKey = cfg.BrowserPush.options.VAPIDPublicKey
				}
				v.Messages, err = inbox.RecentNotifications(30)
			} else if v.Path == "/merged-prs" {
				activity := cfg.MergedPRs.view(r.Context(), r.URL.Query(), now)
				v.MergedPRs = &activity
				v.Time = activity.AsOf.Format("15:04:05 MST")
				v.Path = activity.URL
			} else if v.Path != "/memory" {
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
	registerChat(mux, inbox, auth, cfg, func(w http.ResponseWriter, r *http.Request) {
		render(w, r, &chatDraft{Request: r.PostForm.Get("request"), Message: r.PostForm.Get("message"), Reply: r.PostForm.Get("reply")})
	})
	pages := []string{"GET /{$}", "GET /inbox", "GET /notifications", "GET /chat", "GET /preferences", "GET /login"}
	if inbox.ChatStepsEnabled() {
		pages = append(pages, "GET /chat/steps")
	}
	if cfg.MergedPRs != nil {
		pages = append(pages, "GET /merged-prs")
	}
	if cfg.Memory != nil {
		pages = append(pages, "GET /memory")
	}
	if cfg.Kelos != nil {
		pages = append(pages, "GET /kelos")
	}
	for _, pattern := range pages {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { render(w, r, nil) })
	}
	if cfg.Artifacts != nil {
		return cfg.Artifacts.register(mux, auth)
	}
	return mux, nil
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
	v.Sources = []group{{"Email", "mail", sources["email"]}, {"Google Calendar", "calendar", sources["google_calendar"]}, {"Schedule", "calendar", sources["schedule"]}}
	v.Sources = slices.DeleteFunc(v.Sources, func(g group) bool { return g.Count == 0 })
	if other := v.Pending - sources["email"] - sources["google_calendar"] - sources["schedule"]; other > 0 {
		v.Sources = append(v.Sources, group{"Other signals", "signal", other})
	}
	for _, count := range s.Effects {
		v.Effects += count
	}
	v.Actions = []group{{"Notifications sent", "bell", s.Effects["notify"]}, {"Tasks created", "check", s.Effects["create_task"]}, {"Due dates updated", "calendar", s.Effects["update_due"]}}
	v.Actions = slices.DeleteFunc(v.Actions, func(g group) bool { return g.Count == 0 })
	if other := v.Effects - s.Effects["notify"] - s.Effects["create_task"] - s.Effects["update_due"]; other > 0 {
		v.Actions = append(v.Actions, group{"Other actions", "bolt", other})
	}
}
