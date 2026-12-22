package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPublisherConfig(t *testing.T) {
	const base = "https://aloop.example.com"
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ base, token, root string }{
		{"", testToken, dir},
		{"http://aloop.example.com", testToken, dir},
		{"https://user:pass@aloop.example.com", testToken, dir},
		{base + "/path", testToken, dir},
		{base + "?token=" + testToken, testToken, dir},
		{base + "#fragment", testToken, dir},
		{base, "", dir},
		{base, "short", dir},
		{base, testToken + "\n", dir},
		{base, testToken, ""},
		{base, testToken, "."},
		{base, testToken, "/"},
		{base, testToken, link},
		{base, testToken, dir + "/.."},
	} {
		if _, err := newPublisher(tc.base, tc.token, tc.root); err == nil || strings.Contains(err.Error(), testToken) {
			t.Error("expected a safe configuration error")
		}
	}
}

func testPublisher(t *testing.T, root string, handler http.HandlerFunc) *publisher {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	p, err := newPublisher(server.URL, testToken, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(p.root) })
	p.client.Transport = server.Client().Transport
	return p
}

func TestRejectBeforePublishing(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	p := testPublisher(t, root, func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected upload")
	})
	for _, name := range []string{"index.html", ".env", ".hidden/site.js", "secrets.js", "credentials.json", "key.pem"} {
		writeFile(t, root, name, "local")
	}
	writeFile(t, root, "data.js", testToken)
	writeFile(t, root, "large.png", strings.Repeat("x", maxSiteBytes))
	writeFile(t, outside, "other.html", "private")
	for name, target := range map[string]string{"link.html": "index.html", "other.html": filepath.Join(outside, "other.html"), "assets": outside} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(outside, "other.html"), filepath.Join(root, "hard.html")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "pipe.js"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"index.html", ".env", ".hidden/site.js", "secrets.js", "credentials.json", "key.pem",
		"data.js", "large.png", "link.html", "other.html", "assets/other.html", "hard.html", "pipe.js",
		"/index.html", "../index.html", "./index.html", "assets//other.html", "a\\b.js", "missing.js",
	} {
		if _, _, err := p.publishSite(t.Context(), nil, siteInput{[]string{"index.html", name}}); err == nil || strings.Contains(err.Error(), testToken) {
			t.Errorf("expected safe rejection for %q", name)
		}
	}
	tooMany := []string{"index.html"}
	for i := range maxFiles {
		name := fmt.Sprintf("%d.js", i)
		writeFile(t, root, name, "asset")
		tooMany = append(tooMany, name)
	}
	for _, files := range [][]string{nil, {"0.js"}, tooMany} {
		if _, _, err := p.publishSite(t.Context(), nil, siteInput{files}); err == nil {
			t.Fatal("invalid file list accepted")
		}
	}
	for _, name := range []string{"", "../docs", "a/b", "https://example.org", "docs?x", "a%2fb", ".", strings.Repeat("a", 65)} {
		if _, _, err := p.publishProxy(t.Context(), nil, proxyInput{name}); err == nil {
			t.Errorf("accepted invalid origin %q", name)
		}
	}
}

func TestPublisherResponses(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	p := testPublisher(t, t.TempDir(), func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("expected an authenticated POST")
		}
		switch r.URL.Path {
		case "/api/artifacts/proxy/redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		case "/api/artifacts/proxy/denied":
			http.Error(w, testToken, http.StatusUnauthorized)
		case "/api/artifacts/proxy/invalid":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"%s","url":"https://example.org/%s"}`, id, testToken)
		case "/api/artifacts/proxy/malformed":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"../login","url":"/artifacts/../login"}`)
		default:
			t.Error("unexpected request or followed redirect")
		}
	})
	for _, name := range []string{"redirect", "denied", "invalid", "malformed"} {
		if _, _, err := p.publishProxy(t.Context(), nil, proxyInput{name}); err == nil || strings.Contains(err.Error(), testToken) {
			t.Errorf("expected safe rejection for %q", name)
		}
	}
}
