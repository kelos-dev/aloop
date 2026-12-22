// Command aloop-artifact-mcp publishes workspace sites and named proxies over MCP stdio.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

type publisher struct {
	baseURL string
	token   string
	root    int
	client  *http.Client
}

type artifact struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type siteInput struct {
	Files []string `json:"files" jsonschema:"Explicit paths relative to the site root including index.html"`
}

type proxyInput struct {
	Origin string `json:"origin" jsonschema:"Name of an origin configured on Aloop"`
}

var (
	publisherToken = regexp.MustCompile(`^[!-~]{32,}$`)
	originName     = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,63}$`)
	artifactID     = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 1 {
		return errors.New("aloop-artifact-mcp takes no arguments")
	}
	p, err := newPublisher(os.Getenv("ALOOP_BASE_URL"), os.Getenv("ALOOP_ARTIFACT_TOKEN"), os.Getenv("ALOOP_SITE_ROOT"))
	if err != nil {
		return err
	}
	defer unix.Close(p.root)

	server := mcp.NewServer(&mcp.Implementation{Name: "aloop-artifact-mcp", Version: "dev"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "publish_site",
		Description: "Publish only the listed static files for signed-in Aloop viewers. Include index.html and use relative paths for assets. Never include secrets.",
	}, p.publishSite)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "publish_proxy",
		Description: "Create a live artifact for signed-in Aloop viewers by server-configured origin name. URLs are not accepted.",
	}, p.publishProxy)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		return errors.New("MCP stdio failed")
	}
	return nil
}

func newPublisher(baseURL, token, root string) (*publisher, error) {
	baseURL = strings.TrimSuffix(baseURL, "/")
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || baseURL != "https://"+u.Host {
		return nil, errors.New("ALOOP_BASE_URL must be an HTTPS origin without credentials, path, query or fragment")
	}
	if !publisherToken.MatchString(token) || strings.Contains(baseURL, token) {
		return nil, errors.New("invalid ALOOP_ARTIFACT_TOKEN")
	}
	fd, err := openSiteRoot(root)
	if err != nil {
		return nil, err
	}
	return &publisher{
		baseURL: baseURL, token: token, root: fd,
		client: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (p *publisher) publishProxy(ctx context.Context, _ *mcp.CallToolRequest, in proxyInput) (*mcp.CallToolResult, artifact, error) {
	if !originName.MatchString(in.Origin) || strings.Contains(in.Origin, p.token) {
		return nil, artifact{}, errors.New("expected a configured origin name")
	}
	result, err := p.post(ctx, "/proxy/"+in.Origin, "", nil)
	return nil, result, err
}

func (p *publisher) post(ctx context.Context, suffix, contentType string, body io.Reader) (artifact, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/artifacts"+suffix, body)
	if err != nil {
		return artifact{}, errors.New("invalid publisher request")
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return artifact{}, errors.New("Aloop publisher request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return artifact{}, fmt.Errorf("Aloop publisher returned HTTP %d", resp.StatusCode)
	}

	// Only return the canonical signed-in entry point, never an arbitrary response URL.
	const maxResponseBytes = 4096
	var result artifact
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes || json.Unmarshal(data, &result) != nil ||
		!artifactID.MatchString(result.ID) || result.URL != "/artifacts/"+result.ID || strings.Contains(result.URL, p.token) {
		return artifact{}, errors.New("invalid Aloop artifact response")
	}
	result.URL = p.baseURL + result.URL
	return result, nil
}
