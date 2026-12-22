package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpConfig struct {
	PublicOrigin  string `json:"public_origin"`
	SharedContext string `json:"shared_context,omitempty"`
}

var bearerToken = regexp.MustCompile(`^[A-Za-z0-9._~+/-]{32,}={0,2}$`)
var requestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (c mcpConfig) validate(listen, token, password, publisher string) error {
	if listen == "" || password == "" {
		return errors.New("MCP requires web_listen and ALOOP_WEB_PASSWORD")
	}
	if !bearerToken.MatchString(token) || token == password || token == publisher {
		return errors.New("set a dedicated ALOOP_MCP_TOKEN with at least 32 bearer characters")
	}
	if len(c.SharedContext) > 8192 {
		return errors.New("MCP shared_context exceeds 8192 bytes")
	}
	u, err := url.Parse(c.PublicOrigin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || c.PublicOrigin != "https://"+u.Host {
		return errors.New("MCP public_origin must be the HTTPS dashboard origin without path or credentials")
	}
	return nil
}

type notificationInput struct {
	RequestID string `json:"request_id" jsonschema:"Unique ID of 1-64 ASCII letters digits underscores or hyphens. Reuse only for identical retries."`
	Message   string `json:"message" jsonschema:"Update for the owner up to 4096 bytes."`
}

type notificationResult struct {
	Delivered bool `json:"delivered"`
}

func (c mcpConfig) mount(dashboard http.Handler, token string, inbox *aloop.Inbox, publisher *artifactPublisher) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "aloop", Version: "1"}, nil)
	if strings.TrimSpace(c.SharedContext) != "" {
		type shared struct {
			Guidance string `json:"guidance"`
		}
		mcp.AddTool(server, &mcp.Tool{
			Name: "session_context", Description: "Read the guidance and links the operator explicitly shares with all Kelos Sessions using this endpoint.",
		}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, shared, error) {
			return nil, shared{Guidance: c.SharedContext}, nil
		})
	}
	mcp.AddTool(server, &mcp.Tool{
		Name: "notify_owner", Description: "Post a Kelos Session notification to the Aloop owner. Returns only an acknowledgement.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in notificationInput) (*mcp.CallToolResult, notificationResult, error) {
		if !requestID.MatchString(in.RequestID) || strings.TrimSpace(in.Message) == "" || len(in.Message) > 4096 {
			return nil, notificationResult{}, errors.New("supply a valid request_id and a nonempty message of at most 4096 bytes")
		}
		if err := inbox.PublishNotification("kelos:"+in.RequestID, "Kelos Session (MCP)\n\n"+in.Message); err != nil {
			return nil, notificationResult{}, errors.New("notification failed. Check that request_id is unique or reused only for identical retries")
		}
		return nil, notificationResult{Delivered: true}, nil
	})
	if publisher != nil {
		publisher.addTools(server)
	}

	want := sha256.Sum256([]byte("Bearer " + token))
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 8 << 20})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			dashboard.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" || r.URL.User != nil {
			http.Error(w, "MCP requires a direct server request", http.StatusForbidden)
			return
		}
		got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "MCP bearer required", http.StatusUnauthorized)
			return
		}
		controller := http.NewResponseController(w)
		controller.SetReadDeadline(time.Now().Add(15 * time.Second))
		controller.SetWriteDeadline(time.Now().Add(time.Minute))
		transport.ServeHTTP(w, r)
	})
}
