package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/backend"
	"github.com/kelos-dev/aloop/console"
	"github.com/kelos-dev/aloop/examples/personal/agora"
	"github.com/kelos-dev/aloop/examples/personal/internal/personal"
)

type modelConfig struct {
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	BaseURL      string   `json:"base_url"`
	KeyEnv       string   `json:"key_env"`
	CodexHome    string   `json:"codex_home"`
	RunThreshold *float64 `json:"run_threshold,omitempty"`
}

type config struct {
	KelosDashboard *console.KelosConfig `json:"kelos_dashboard,omitempty"`

	AgoraURL          string      `json:"agora_url"`
	GoogleRedirectURL string      `json:"google_redirect_url"`
	Prompt            string      `json:"prompt"`
	Triage            modelConfig `json:"triage"`
	Worker            modelConfig `json:"worker"`
	ChatSteps         bool        `json:"chat_steps,omitempty"`
	WebSearch         bool        `json:"web_search,omitempty"`
	Maildir           string      `json:"maildir"`
	Inbox             string      `json:"inbox"`
	Notifications     string      `json:"notifications"`
	Timezone          string      `json:"timezone"`
	DailyAt           string      `json:"daily_at"`
	WebPushContact    string      `json:"web_push_contact"`
	WebListen         string      `json:"web_listen"`
	MergedPRs         []string    `json:"merged_prs,omitempty"`

	MCP       *mcpConfig      `json:"mcp,omitempty"`
	Artifacts *artifactConfig `json:"artifacts,omitempty"`
}

type artifactConfig struct {
	Origins map[string]string `json:"origins"`
}

func cliEnvironment() []string {
	var env []string
	for _, name := range []string{"HOME", "PATH", "LANG", "TMPDIR", "SystemRoot"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func makeModel(c modelConfig) (aloop.Model, error) {
	if c.RunThreshold != nil {
		return nil, errors.New("run_threshold applies only to Decisions triage")
	}
	switch c.Provider {
	case "openai-compatible":
		key := c.KeyEnv
		if key == "" {
			key = "OPENAI_API_KEY"
		}
		return backend.NewAPI(c.BaseURL, c.Model, os.Getenv(key))
	case "claude-code":
		bin, err := exec.LookPath("claude")
		if err != nil {
			return nil, err
		}
		return backend.NewClaude(bin, c.Model, os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"), cliEnvironment())
	case "codex":
		bin, err := exec.LookPath("codex")
		if err != nil {
			return nil, err
		}
		home, err := codexHome(c.CodexHome)
		if err != nil {
			return nil, err
		}
		return backend.NewCodex(bin, c.Model, home, cliEnvironment())
	default:
		return nil, fmt.Errorf("unknown model provider %q", c.Provider)
	}
}

func codexHome(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return home, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func makeWorker(c modelConfig, webSearch bool) (aloop.Model, aloop.WebSearch, error) {
	if webSearch && c.Provider != "codex" {
		return nil, nil, errors.New("web_search requires a codex worker")
	}
	model, err := makeModel(c)
	if err != nil || !webSearch {
		return model, nil, err
	}
	home, err := codexHome(c.CodexHome)
	if err != nil {
		return nil, nil, err
	}
	// Codex reads global instructions even with user config and project docs disabled.
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		_, err := os.Stat(filepath.Join(home, name))
		if err == nil {
			return nil, nil, fmt.Errorf("web_search requires a Codex home without global instructions (%s)", name)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	}
	return model, model.(*backend.CLI).SearchWeb, nil
}

func makeTriage(c modelConfig) (aloop.Triage, error) {
	if c.Provider != "" && c.Provider != "openai-decisions" {
		model, err := makeModel(c)
		if err != nil {
			return nil, err
		}
		return aloop.PromptTriage(model), nil
	}
	if c.BaseURL != "" || (c.Model != "" && c.Model != backend.DecisionsModel) {
		return nil, errors.New("OpenAI Decisions uses the OpenAI endpoint and model " + backend.DecisionsModel)
	}
	if c.KeyEnv != "" && c.CodexHome != "" {
		return nil, errors.New("choose either key_env or codex_home for Decisions")
	}
	key := os.Getenv("OPENAI_API_KEY")
	home := c.CodexHome
	if c.KeyEnv != "" {
		key = os.Getenv(c.KeyEnv)
		if key == "" {
			return nil, fmt.Errorf("empty Decisions credential %s", c.KeyEnv)
		}
	} else if home != "" {
		key = ""
	}
	var bin string
	var err error
	if key == "" {
		home, err = codexHome(home)
		if err != nil {
			return nil, err
		}
		bin, _ = exec.LookPath("codex")
	}
	var d *backend.Decisions
	if bin != "" {
		d, err = backend.NewCodexDecisions(bin, home, cliEnvironment(), c.RunThreshold)
	} else {
		d, err = backend.NewDecisions(key, home, c.RunThreshold)
	}
	if err != nil {
		return nil, err
	}
	return d.Decide, nil
}

func run(ctx context.Context, path string, once bool, interval time.Duration) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	var cfg config
	if err = dec.Decode(&cfg); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing configuration data")
	}
	password := os.Getenv("ALOOP_WEB_PASSWORD")
	artifactToken := os.Getenv("ALOOP_ARTIFACT_TOKEN")
	mcpToken := os.Getenv("ALOOP_MCP_TOKEN")
	if cfg.MCP != nil {
		if err := cfg.MCP.validate(cfg.WebListen, mcpToken, password, artifactToken); err != nil {
			return err
		}
	}
	googleClient := os.Getenv("GOOGLE_OAUTH_CLIENT_JSON")
	hasMail := cfg.Maildir != "" || googleClient != ""
	if interval <= 0 || cfg.Inbox == "" || cfg.Timezone == "" || (!hasMail && cfg.AgoraURL == "") {
		return errors.New("positive poll interval, inbox, timezone and a mail or Agora source required")
	}
	zone, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return err
	}
	var mailbox *agora.Mailbox
	if cfg.AgoraURL != "" {
		mailbox, err = agora.New(cfg.AgoraURL, os.Getenv("AGORA_TOKEN"), &http.Client{Timeout: 45 * time.Second})
		if err != nil {
			return fmt.Errorf("configure Agora with agora_url and AGORA_TOKEN: %w", err)
		}
	}
	worker, search, err := makeWorker(cfg.Worker, cfg.WebSearch)
	if err != nil {
		return err
	}
	triage := aloop.PromptTriage(worker)
	if hasMail || cfg.DailyAt != "" || cfg.Triage != (modelConfig{}) {
		triage, err = makeTriage(cfg.Triage)
		if err != nil {
			return err
		}
	}
	var m *personal.Maildir
	if cfg.Maildir != "" {
		m, err = personal.OpenMaildir(cfg.Maildir)
		if err != nil {
			return err
		}
	}
	var google *personal.GoogleConnection
	if googleClient != "" {
		google, err = personal.OpenGoogleConnection(ctx, googleClient, cfg.GoogleRedirectURL, cfg.Inbox+".google.json", &http.Client{Timeout: 30 * time.Second})
		if err != nil {
			return err
		}
	}
	var tasks *personal.Tasks
	if token := os.Getenv("TODOIST_API_TOKEN"); token != "" {
		tasks, err = personal.NewTasks("https://api.todoist.com/api/v1", token)
		if err != nil {
			return err
		}
	}
	notifications, err := personal.OpenNotifications(cfg.Notifications, os.Stdout)
	if err != nil {
		return err
	}
	inbox, err := aloop.OpenInbox(cfg.Inbox)
	if err != nil {
		return err
	}
	defer inbox.Close()
	if cfg.ChatSteps {
		inbox.EnableChatSteps()
	}
	if err := notifications.ImportChat(inbox); err != nil {
		return err
	}
	tools := personal.Tools(personal.MailSources{Maildir: m, Google: google}, tasks, notifications)
	if mailbox != nil {
		tools = append(tools, mailbox.Tools()...)
		triage = agora.Triage(inbox, triage)
	}
	agent, err := aloop.New(inbox, cfg.Prompt, zone, triage, worker, tools...)
	if err != nil {
		return err
	}
	if mailbox == nil {
		agent = agent.WithPausedSources("agora")
	}
	agent, err = agent.WithChatSearch()
	if err != nil {
		return err
	}
	if search != nil {
		agent, err = agent.WithWebSearch(search)
		if err != nil {
			return err
		}
	}
	agent, err = agent.WithChatSchedules()
	if err != nil {
		return err
	}
	if cfg.DailyAt != "" {
		if err := inbox.SeedDailyDigest(time.Now().In(zone), cfg.DailyAt); err != nil {
			return err
		}
	}
	agent = agent.WithMemory(google.MemoryScope)
	var sources []aloop.SignalSource
	if google != nil {
		agent = agent.WithUserContext(google.UserContext)
		if err := google.QueueInitialLearning(inbox); err != nil {
			return err
		}
		sources = append(sources, google)
	}
	if m != nil {
		sources = append(sources, aloop.SignalSourceFunc(func(ctx context.Context, sink aloop.SignalSink) error {
			mail, err := m.Collect(ctx, sink)
			return errors.Join(err, sink.Append(mail...))
		}))
	}
	if once {
		if mailbox != nil {
			sources = append(sources, mailbox)
		}
		return agent.RunOnce(ctx, sources...)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	var listeners sync.WaitGroup
	defer listeners.Wait()
	defer cancel(nil)
	if cfg.KelosDashboard != nil && cfg.WebListen == "" {
		return errors.New("kelos_dashboard requires web_listen")
	}
	if cfg.Artifacts != nil && cfg.WebListen == "" {
		return errors.New("artifacts require web_listen")
	}
	if cfg.MergedPRs != nil && cfg.WebListen == "" {
		return errors.New("merged_prs requires web_listen")
	}
	if cfg.WebListen != "" {
		var push *console.BrowserPush
		if cfg.WebPushContact != "" && password != "" {
			push, err = console.NewBrowserPush(inbox, cfg.WebPushContact, http.DefaultTransport)
			if err != nil {
				return err
			}
		}
		web := console.Config{Location: zone, ChatSchedules: true, Password: password, BrowserPush: push, Memory: agent.MemorySnapshot}
		if cfg.MergedPRs != nil {
			web.MergedPRs, err = console.NewMergedPRs(cfg.MergedPRs, os.Getenv("ALOOP_MERGED_PRS_TOKEN"), http.DefaultTransport)
			if err != nil {
				return err
			}
		}
		if a := cfg.Artifacts; a != nil {
			web.Artifacts, err = console.OpenArtifacts(cfg.Inbox+".artifacts", artifactToken, a.Origins)
			if err != nil {
				return err
			}
			defer web.Artifacts.Close()
		}
		if k := cfg.KelosDashboard; k != nil {
			if k.MessageCountsOrigin != "" {
				k.MessageCountsToken = os.Getenv("ALOOP_KELOS_MESSAGE_COUNTS_TOKEN")
				if k.MessageCountsToken != "" && k.MessageCountsToken == os.Getenv("AGORA_TOKEN") {
					return errors.New("Kelos message counts require a dedicated token distinct from the Agora mailbox token")
				}
			}
			web.Kelos, err = console.NewKelos(*k, os.Getenv("ALOOP_KELOS_CONSOLE_TOKEN"))
			if err != nil {
				return err
			}
		}
		if google != nil {
			web.Google = google
			web.RetryInitialLearning = func() error { return google.QueueInitialLearning(inbox) }
		}
		handler, err := console.New(inbox, web)
		if err != nil {
			return err
		}
		if cfg.MCP != nil {
			var publisher *artifactPublisher
			if cfg.Artifacts != nil {
				publisher = &artifactPublisher{handler, artifactToken, cfg.MCP.PublicOrigin, cfg.Artifacts.Origins}
			}
			handler = cfg.MCP.mount(handler, mcpToken, publisher)
		}
		listener, err := net.Listen("tcp", cfg.WebListen)
		if err != nil {
			return err
		}
		server := &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute,
		}
		defer func() {
			stop, release := context.WithTimeout(context.Background(), 5*time.Second)
			defer release()
			if err := server.Shutdown(stop); err != nil {
				server.Close()
			}
		}()
		go func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				cancel(err)
			}
		}()
		if push != nil {
			listeners.Go(func() { push.Run(ctx) })
		}
		slog.Info("Dashboard listening", "address", listener.Addr())
	}
	if mailbox != nil {
		listeners.Go(func() { mailbox.Listen(ctx, inbox) })
	}
	err = agent.Run(ctx, interval, sources...)
	cancel(err)
	return context.Cause(ctx)
}

func refreshCodexLogin(ctx context.Context) error {
	home, err := codexHome("")
	if err != nil {
		return err
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		return err
	}
	return backend.RefreshCodexLogin(ctx, bin, home, cliEnvironment())
}

func main() {
	path := flag.String("config", "aloop.json", "Agent configuration file")
	once := flag.Bool("once", false, "Collect signals and process one snapshot")
	interval := flag.Duration("poll", 30*time.Second, "Signal polling and retry interval")
	refresh := flag.Bool("refresh-codex-login", false, "Refresh the file login in the Codex home and exit")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *refresh {
		if err := refreshCodexLogin(ctx); err != nil {
			slog.Error("Codex login refresh failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(ctx, *path, *once, *interval); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("Agent stopped", "error", err)
		os.Exit(1)
	}
}
