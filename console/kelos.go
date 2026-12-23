package console

import (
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
	"strings"
	"time"
)

// KelosConfig separates the server API origin from the browser-facing Console.
type KelosConfig struct {
	Origin              string               `json:"origin"`
	PublicOrigin        string               `json:"public_origin"`
	Namespace           string               `json:"namespace"`
	MessageCountsOrigin string               `json:"message_counts_origin,omitempty"`
	MessageCountsToken  string               `json:"-"`
	Metadata            *KelosMetadataConfig `json:"metadata,omitempty"`
	// Only false is accepted so configurations that explicitly disable writes remain valid.
	Manage bool `json:"manage,omitempty"`
}

// Kelos provides a private dashboard for one namespace on a trusted Kelos Console.
type Kelos struct {
	origin, publicOrigin, namespace, token string
	countsOrigin, countsToken              string
	client                                 http.Client
	histories                              chan struct{}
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

func validKelosToken(token string) bool {
	return token != "" && strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

// NewKelos enables read-only Session browsing for one namespace.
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
	if !validKelosToken(token) {
		return nil, errors.New("invalid Kelos Console token")
	}
	if cfg.Manage {
		return nil, errors.New("kelos_dashboard is read-only, remove manage")
	}
	if cfg.MessageCountsOrigin != "" || cfg.MessageCountsToken != "" {
		if !validKelosOrigin(cfg.MessageCountsOrigin, true) || !validKelosToken(cfg.MessageCountsToken) || token == cfg.MessageCountsToken {
			return nil, errors.New("Kelos message counts require an HTTPS or loopback HTTP origin and a dedicated token")
		}
	}
	k := &Kelos{
		origin: cfg.Origin, publicOrigin: cfg.PublicOrigin, namespace: cfg.Namespace, token: token,
		countsOrigin: cfg.MessageCountsOrigin, countsToken: cfg.MessageCountsToken,
		client:    kelosHTTPClient(nil, 6),
		histories: make(chan struct{}, 2),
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
	Usage                                                    kelosUsage
	ConsoleURL                                               string `json:"-"`
	Matched                                                  bool   `json:"-"`
}

type kelosUsage struct {
	CostUSD                   string
	InputTokens, OutputTokens *int64
}

var usdAmount = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// Keep a malformed optional counter from hiding the rest of the Session list.
func (u *kelosUsage) UnmarshalJSON(data []byte) error {
	var fields struct{ CostUSD, InputTokens, OutputTokens json.RawMessage }
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	if json.Unmarshal(fields.CostUSD, &u.CostUSD) != nil || !usdAmount.MatchString(u.CostUSD) {
		u.CostUSD = ""
	}
	u.InputTokens = kelosTokens(fields.InputTokens)
	u.OutputTokens = kelosTokens(fields.OutputTokens)
	return nil
}

func kelosTokens(raw json.RawMessage) *int64 {
	var count *int64
	if json.Unmarshal(raw, &count) != nil || count == nil || *count < 0 {
		return nil
	}
	return count
}

func (u kelosUsage) Cost() string {
	if u.CostUSD == "" {
		return "Unavailable"
	}
	whole, decimals, _ := strings.Cut(u.CostUSD, ".")
	decimals = strings.TrimRight(decimals, "0")
	for len(decimals) < 2 {
		decimals += "0"
	}
	return "$" + whole + "." + decimals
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

func (k *Kelos) readJSON(req *http.Request, operation, token string, limit int64, dst any) error {
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := k.client.Do(req)
	if err != nil {
		return kelosFailure(req.Context(), operation, resp, proxyFailure(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return kelosFailure(req.Context(), operation, resp, "status")
	}
	data, err := io.ReadAll(http.MaxBytesReader(nil, resp.Body, limit))
	if err != nil || json.Unmarshal(data, dst) != nil {
		return kelosFailure(req.Context(), operation, resp, "invalid_data")
	}
	return nil
}

func (k *Kelos) sessions(ctx context.Context) ([]kelosSession, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", k.origin+"/api/sessions?namespace="+k.namespace, nil)
	if err != nil {
		return nil, err
	}
	var sessions []kelosSession
	if err := k.readJSON(req, "list", k.token, 2<<20, &sessions); err != nil {
		return nil, err
	}
	if sessions == nil {
		return nil, kelosFailure(ctx, "list", nil, "invalid_list")
	}
	for i := range sessions {
		s := &sessions[i]
		if s.Namespace != k.namespace || len(s.Name) > 253 {
			return nil, kelosFailure(ctx, "list", nil, "invalid_session")
		}
		for label := range strings.SplitSeq(s.Name, ".") {
			if !kelosLabel.MatchString(label) {
				return nil, kelosFailure(ctx, "list", nil, "invalid_name")
			}
		}
		s.ConsoleURL = k.publicOrigin + "/namespaces/" + k.namespace + "/sessions/" + s.Name
		if s.DisplayName == "" {
			s.DisplayName = s.Name
		}
	}
	return sessions, nil
}
