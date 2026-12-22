package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/console"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testToken = "synthetic-publisher-for-local-tests"

func writeFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactStdio(t *testing.T) {
	dir := t.TempDir()
	inbox, err := aloop.OpenInbox(filepath.Join(dir, "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	store, err := console.OpenArtifacts(filepath.Join(dir, "artifacts"), testToken, map[string]string{"docs": "https://docs.example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := console.New(inbox, console.Config{Password: "viewer", Artifacts: store})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	writeFile(t, dir, "ca.pem", string(cert))

	root := t.TempDir()
	const index = "<h1>Local fixture</h1>"
	const script = "document.title = 'fixture'"
	writeFile(t, root, "index.html", index)
	writeFile(t, root, "assets/site.js", script)
	writeFile(t, root, "other.html", "unlisted")

	ctx := t.Context()
	binary := filepath.Join(dir, "aloop-artifact-mcp")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = []string{
		"SSL_CERT_FILE=" + filepath.Join(dir, "ca.pem"),
		"ALOOP_SITE_ROOT=" + root,
		"ALOOP_BASE_URL=" + server.URL + "/",
		"ALOOP_ARTIFACT_TOKEN=" + testToken,
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := session.Close(); err != nil {
			t.Error(err)
		}
		if strings.Contains(stderr.String(), testToken) {
			t.Error("publisher logged the token")
		}
	}()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 || list.Tools[0].Name != "publish_proxy" || list.Tools[1].Name != "publish_site" {
		t.Fatal("expected only the two publish tools")
	}
	call := func(name string, args any, wantError bool) string {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(result)
		if err != nil || bytes.Contains(data, []byte(testToken)) || bytes.Contains(data, []byte(script)) {
			t.Fatal("unexpected MCP output")
		}
		if result.IsError != wantError {
			t.Fatalf("%s returned %s", name, data)
		}
		if wantError {
			return ""
		}
		fields := result.StructuredContent.(map[string]any)
		id, link := fields["id"].(string), fields["url"].(string)
		if len(fields) != 2 || !artifactID.MatchString(id) || link != server.URL+"/artifacts/"+id {
			t.Fatal("invalid absolute viewer link")
		}
		return link
	}
	call("publish_proxy", map[string]string{"origin": "docs", "token": "extra"}, true)
	call("publish_proxy", proxyInput{"unknown"}, true)
	proxy := call("publish_proxy", proxyInput{"docs"}, false)
	site := call("publish_site", siteInput{[]string{"index.html", "assets/site.js"}}, false)
	if site == proxy {
		t.Fatal("expected distinct artifacts")
	}

	browser := server.Client()
	browser.Jar, _ = cookiejar.New(nil)
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	view := func(link string, status int, want string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, link, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Sec-Fetch-Dest", "document")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		res, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || (want != "" && string(body) != want) {
			t.Fatalf("unexpected viewer response: HTTP %d", res.StatusCode)
		}
		return res.Header.Get("Location")
	}
	for _, link := range []string{site, proxy} {
		if !strings.HasPrefix(view(link, 303, ""), "/login?") {
			t.Fatal("viewer did not require sign-in")
		}
	}
	login, err := browser.PostForm(server.URL+"/login", url.Values{"password": {"viewer"}})
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	prefix := server.URL + view(site, 303, "")
	view(prefix, 200, index)
	view(prefix+"assets/site.js", 200, script)
	view(prefix+"other.html", 404, "")
}
