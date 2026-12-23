package console

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// KelosConfig separates the server API origin from the browser-facing Console.
type KelosConfig struct {
	Origin       string               `json:"origin"`
	PublicOrigin string               `json:"public_origin"`
	Namespace    string               `json:"namespace"`
	Manage       bool                 `json:"manage"`
	Metadata     *KelosMetadataConfig `json:"metadata,omitempty"`
}

// Kelos provides a private dashboard for one namespace on a trusted Kelos Console.
type Kelos struct {
	origin, publicOrigin, namespace, token string
	manage                                 bool
	client                                 http.Client
	bridges                                chan struct{}
	metadata                               *kelosMetadata
}

var kelosLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func validKelosOrigin(origin string, allowLoopbackHTTP bool) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host {
		return false
	}
	return u.Scheme == "https" || (allowLoopbackHTTP && u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())
}

// NewKelos enables Session browsing. Set Manage to allow sending messages,
// suspending and resuming Sessions with the supplied Console bearer token.
// Supply Metadata to enable reporting lines from Kubernetes Session annotations.
func NewKelos(cfg KelosConfig, token string) (*Kelos, error) {
	if !validKelosOrigin(cfg.Origin, true) {
		return nil, errors.New("kelos_dashboard requires an HTTPS origin or loopback HTTP origin")
	}
	if !validKelosOrigin(cfg.PublicOrigin, false) {
		return nil, errors.New("kelos_dashboard requires an HTTPS public_origin for Console links")
	}
	if len(cfg.Namespace) > 63 || !kelosLabel.MatchString(cfg.Namespace) {
		return nil, errors.New("invalid Kelos namespace")
	}
	if token == "" || strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return nil, errors.New("invalid Kelos Console token")
	}
	k := &Kelos{
		origin: cfg.Origin, publicOrigin: cfg.PublicOrigin, namespace: cfg.Namespace, token: token, manage: cfg.Manage,
		client:  kelosHTTPClient(nil, 6),
		bridges: make(chan struct{}, 2),
	}
	if cfg.Metadata != nil {
		var err error
		k.metadata, err = newKelosMetadata(*cfg.Metadata, cfg.Namespace)
		if err != nil {
			return nil, err
		}
	}
	return k, nil
}

func kelosHTTPClient(tlsConfig *tls.Config, connections int) http.Client {
	return http.Client{
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			TLSClientConfig:     tlsConfig,
			MaxConnsPerHost:     connections,
			IdleConnTimeout:     time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type kelosSession struct {
	Name, DisplayName, Namespace, UID                        string
	Phase, Provider, Model, Branch                           string
	Active                                                   *bool
	WaitingForInput, Resetting, UserSuspended, IdleSuspended bool
	CreatedAt, LastActivityAt                                time.Time
	PullRequest                                              *struct{ URL, State string }
	ConsoleURL                                               string `json:"-"`
}

func (s kelosSession) State() string {
	switch {
	case s.Resetting:
		return "Resetting"
	case s.UserSuspended || s.IdleSuspended || s.Phase == "Suspended":
		return "Suspended"
	case s.Phase == "Failed":
		return "Failed"
	case s.Phase != "Ready":
		return "Pending"
	case s.WaitingForInput:
		return "Waiting for input"
	case s.Active == nil:
		return "Ready"
	case *s.Active:
		return "Working"
	default:
		return "Idle"
	}
}

func (s kelosSession) ready() bool {
	return s.Phase == "Ready" && !s.Resetting && !s.UserSuspended && !s.IdleSuspended
}

func (s kelosSession) can(action string) bool {
	if s.UID == "" {
		return false
	}
	switch action {
	case "messages", "suspend":
		return s.ready()
	case "resume":
		return s.Phase == "Suspended" && !s.Resetting
	}
	return false
}

// Upstream errors can contain credentials, request paths or transcript text.
func kelosFailure(ctx context.Context, operation string, response *http.Response, reason string) error {
	if ctx.Err() == context.Canceled {
		return context.Canceled
	}
	status := 0
	if response != nil {
		status = response.StatusCode
	}
	slog.Warn("Kelos request failed", "operation", operation, "status", status, "reason", reason)
	return errors.New("Kelos request failed")
}

func (k *Kelos) sessions(ctx context.Context) ([]kelosSession, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", k.origin+"/api/sessions?namespace="+k.namespace, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, kelosFailure(ctx, "list", resp, proxyFailure(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, kelosFailure(ctx, "list", resp, "status")
	}
	var sessions []kelosSession
	data, err := io.ReadAll(http.MaxBytesReader(nil, resp.Body, 2<<20))
	if err != nil || json.Unmarshal(data, &sessions) != nil || sessions == nil {
		return nil, kelosFailure(ctx, "list", resp, "invalid_list")
	}
	for i := range sessions {
		s := &sessions[i]
		if s.Namespace != k.namespace || len(s.Name) > 253 {
			return nil, kelosFailure(ctx, "list", resp, "invalid_session")
		}
		for label := range strings.SplitSeq(s.Name, ".") {
			if !kelosLabel.MatchString(label) {
				return nil, kelosFailure(ctx, "list", resp, "invalid_name")
			}
		}
		s.ConsoleURL = k.publicOrigin + "/namespaces/" + k.namespace + "/sessions/" + s.Name
		if s.DisplayName == "" {
			s.DisplayName = s.Name
		}
	}
	return sessions, nil
}

func (k *Kelos) endpoint(s kelosSession, action string) string {
	return k.origin + "/api/sessions/" + k.namespace + "/" + s.Name + "/" + action
}

func (k *Kelos) register(mux *http.ServeMux, auth dashboardAuth) {
	cross := http.NewCrossOriginProtection()
	for _, action := range []string{"messages", "suspend", "resume"} {
		mux.Handle("POST /kelos/{session}/"+action, cross.Handler(k.action(auth, action)))
	}
}

func (k *Kelos) action(auth dashboardAuth, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if code := auth.status(w, r); code != http.StatusOK {
			http.Error(w, "Sign in to manage Sessions.", code)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Expected JSON.", http.StatusUnsupportedMediaType)
			return
		}
		var input struct{ UID, Text string }
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || input.UID == "" ||
			(action == "messages" && (strings.TrimSpace(input.Text) == "" || len(input.Text) > 16<<10)) ||
			(action != "messages" && input.Text != "") {
			http.Error(w, "Invalid Session request.", http.StatusBadRequest)
			return
		}

		sessions, err := k.sessions(r.Context())
		if err != nil {
			http.Error(w, "Unable to check Session.", http.StatusBadGateway)
			return
		}
		i := slices.IndexFunc(sessions, func(s kelosSession) bool {
			return s.Name == r.PathValue("session") && s.UID == input.UID
		})
		if i < 0 || !sessions[i].can(action) {
			http.Error(w, "Session changed. Refresh before trying again.", http.StatusConflict)
			return
		}
		if err := k.submit(r.Context(), sessions[i], action, input.Text); err != nil {
			http.Error(w, "Request unconfirmed. Refresh before trying again.", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func (k *Kelos) submit(ctx context.Context, s kelosSession, action, text string) error {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	var body []byte
	if action == "messages" {
		body, _ = json.Marshal(map[string]string{"text": text})
	}
	req, err := http.NewRequestWithContext(ctx, "POST", k.endpoint(s, action), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return kelosFailure(ctx, action, resp, proxyFailure(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return kelosFailure(ctx, action, resp, "status")
	}
	if action == "messages" {
		var receipt struct{ RequestID, Status string }
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&receipt) != nil ||
			receipt.RequestID == "" || receipt.Status != "accepted" {
			return kelosFailure(ctx, action, resp, "invalid_receipt")
		}
	}
	return nil
}
