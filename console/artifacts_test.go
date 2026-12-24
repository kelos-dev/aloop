package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/kelos-dev/aloop"
	bolt "go.etcd.io/bbolt"
)

const publisher = "dedicated-publisher-token-for-testing"

type artifactClient struct {
	t      *testing.T
	server *httptest.Server
	store  *Artifacts
}

func serveArtifacts(t *testing.T, path string, transport http.RoundTripper) artifactClient {
	t.Helper()
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inbox.Close() })
	a, err := OpenArtifacts(path, publisher, map[string]string{"docs": "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if transport != nil {
		a.transport = transport
	}
	server := httptest.NewTLSServer(testConsole(t, inbox, Config{Password: "password", Artifacts: a}))
	server.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := artifactClient{t, server, a}
	t.Cleanup(c.close)
	return c
}

func (c artifactClient) close() {
	c.server.Close()
	c.store.Close()
}

type artifactResponse struct {
	*http.Response
	body string
}

func (c artifactClient) request(method, path string, headers http.Header, body io.Reader, want int) artifactResponse {
	c.t.Helper()
	req, err := http.NewRequest(method, c.server.URL+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	res, err := c.server.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		c.t.Fatalf("%s %s returned %d, want %d, read error %v", method, path, res.StatusCode, want, err)
	}
	return artifactResponse{res, string(data)}
}

func publisherHeaders() http.Header {
	return http.Header{"Authorization": {"Bearer " + publisher}}
}

func (c artifactClient) upload(want int, fields ...string) artifactResponse {
	c.t.Helper()
	return c.site("POST", "/api/artifacts", publisherHeaders(), want, fields...)
}

func (c artifactClient) site(method, path string, headers http.Header, want int, fields ...string) artifactResponse {
	c.t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for i := 0; i < len(fields); i += 2 {
		p, err := m.CreateFormFile(fields[i], "client-file")
		if err != nil {
			c.t.Fatal(err)
		}
		io.WriteString(p, fields[i+1])
	}
	m.Close()
	h := headers.Clone()
	h.Set("Content-Type", m.FormDataContentType())
	return c.request(method, path, h, &body, want)
}

func (res artifactResponse) id(t *testing.T) string {
	t.Helper()
	var site struct{ ID, URL string }
	if err := json.Unmarshal([]byte(res.body), &site); err != nil || !artifactID.MatchString(site.ID) || site.URL != "/artifacts/"+site.ID || res.Header.Get("Location") != site.URL {
		t.Fatal("missing artifact ID or dashboard URL")
	}
	return site.ID
}

type browserView struct {
	prefix                      string
	dashboard, document, script http.Header
}

func (c artifactClient) open(id string) browserView {
	c.t.Helper()
	entry := "/artifacts/" + id
	navigation := http.Header{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}
	navigation.Set("Authorization", "Bearer "+publisher)
	anonymous := c.request("GET", entry, navigation, nil, 303)
	if !strings.HasPrefix(anonymous.Header.Get("Location"), "/login?") {
		c.t.Fatal("anonymous entry did not require dashboard sign-in")
	}
	signIn := c.request("GET", anonymous.Header.Get("Location"), nil, nil, 200)
	if !strings.Contains(signIn.body, "<h1>Artifact</h1>") {
		c.t.Fatal("missing artifact sign-in heading")
	}
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	login := c.request("POST", "/login", form, strings.NewReader(url.Values{"password": {"password"}, "next": {entry}}.Encode()), 303)
	if login.Header.Get("Location") != entry {
		c.t.Fatal("lost artifact destination during sign-in")
	}
	session := login.Cookies()[0]
	navigation.Del("Authorization")
	navigation.Set("Cookie", session.Name+"="+session.Value)
	redirect := c.request("GET", entry, navigation, nil, 303)
	prefix := redirect.Header.Get("Location")
	cookie := redirect.Cookies()[0]
	if !strings.HasPrefix(prefix, entry+"/") || !strings.HasSuffix(prefix, "/") || strings.Contains(prefix, cookie.Value) || strings.Contains(prefix, session.Value) || redirect.Header.Get("Cache-Control") != "no-store" {
		c.t.Fatal("invalid view path")
	}
	if cookie.Name != viewCookie || !cookie.Secure || !cookie.HttpOnly || cookie.Domain != "" || cookie.Path != prefix || cookie.SameSite != http.SameSiteNoneMode {
		c.t.Fatal("expected a path-scoped asset cookie")
	}
	asset := cookie.Name + "=" + cookie.Value
	doc := navigation.Clone()
	doc.Set("Cookie", navigation.Get("Cookie")+"; "+asset)
	script := http.Header{"Cookie": {asset}, "Sec-Fetch-Dest": {"script"}, "Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Site": {"cross-site"}}
	return browserView{prefix, navigation, doc, script}
}

func TestPrivateArtifact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "artifacts")
	c := serveArtifacts(t, path, nil)
	const index = `<link rel="stylesheet" href="site.css"><script src="assets/site.js"></script>`
	id := c.upload(201, "index.html", index, "site.css", "body{background:url(bg.svg)}", "bg.svg", "<svg/>", "assets/site.js", "document.title = 'site'", "nested/index.html", "nested").id(t)
	c.close()
	c = serveArtifacts(t, path, nil)
	view := c.open(id)
	c.request("GET", view.prefix, nil, nil, 403)
	c.request("GET", view.prefix, view.dashboard, nil, 403)
	c.request("GET", "/chat", view.script, nil, 401)
	c.request("POST", "/api/artifacts", view.dashboard, nil, 401)
	c.request("DELETE", "/api/artifacts/"+id, view.dashboard, nil, 401)
	site := c.request("GET", view.prefix, view.document, nil, 200)
	policy := site.Header.Get("Content-Security-Policy")
	if site.body != index || !strings.Contains(policy, "sandbox allow-scripts;") || strings.Contains(policy, "allow-same-origin") || !strings.Contains(policy, c.server.URL+view.prefix) || site.Header.Get("Referrer-Policy") != "no-referrer" || site.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing HTML or isolation headers")
	}
	js := view.prefix + "assets/site.js"
	script := c.request("GET", js+"?v=1", view.script, nil, 200)
	if script.body != "document.title = 'site'" || !strings.Contains(script.Header.Get("Content-Type"), "javascript") {
		t.Fatal("relative JavaScript asset unavailable")
	}
	style := view.script.Clone()
	style.Set("Sec-Fetch-Dest", "style")
	c.request("GET", view.prefix+"site.css", style, nil, 200)
	image := view.script.Clone()
	image.Set("Sec-Fetch-Dest", "image")
	for _, site := range []string{"cross-site", "same-origin"} {
		image.Set("Sec-Fetch-Site", site)
		c.request("GET", view.prefix+"bg.svg", image, nil, 200)
	}
	image.Del("Cookie")
	c.request("GET", view.prefix+"bg.svg", image, nil, 403)
	c.request("GET", view.prefix+"nested/", view.document, nil, 200)
	c.request("HEAD", js, view.script, nil, 200)
	for _, dest := range []string{"script", "style", "serviceworker", "worker", "iframe", "empty", ""} {
		h := view.script.Clone()
		h.Set("Cookie", view.document.Get("Cookie"))
		h.Set("Sec-Fetch-Site", "same-origin")
		h.Set("Sec-Fetch-Dest", dest)
		c.request("GET", js, h, nil, 403)
	}
	c.request("GET", "/artifacts/"+id, view.script, nil, 403)
	c.request("GET", js, c.open(id).script, nil, 403)
	for _, bad := range []string{"assets/", "../index.html", "%2e%2e/index.html", "assets%2fsite.js", "/index.html", "@origin"} {
		c.request("GET", view.prefix+bad, view.document, nil, 404)
	}
	c.request("POST", "/logout", view.dashboard, nil, 303)
	c.request("GET", js, view.script, nil, 403)
	c.request("GET", view.prefix, view.document, nil, 403)
	view = c.open(id)
	c.store.mu.Lock()
	for key, grant := range c.store.views {
		grant.expires = time.Now().Add(-time.Minute)
		c.store.views[key] = grant
	}
	c.store.mu.Unlock()
	c.request("GET", view.prefix, view.document, nil, 403)
	view = c.open(id)
	c.request("DELETE", "/api/artifacts/"+id, publisherHeaders(), nil, 204)
	c.request("GET", view.prefix, view.document, nil, 404)
}

func TestArtifactLimits(t *testing.T) {
	c := serveArtifacts(t, filepath.Join(t.TempDir(), "artifacts"), nil)
	timeout := httptest.NewRequest("POST", "/api/artifacts", iotest.ErrReader(os.ErrDeadlineExceeded))
	timeout.Header = publisherHeaders()
	timeout.Header.Set("Content-Type", "multipart/form-data; boundary=site")
	w := httptest.NewRecorder()
	c.store.publish(w, timeout)
	if w.Code != http.StatusRequestTimeout {
		t.Fatalf("upload timeout returned %d", w.Code)
	}
	c.upload(400, "file", "missing index")
	for _, name := range []string{"/absolute", "../outside", "a/../b", "double//slash", "a%2fb", `a\b`, ".env", "@origin", "index.html"} {
		c.upload(400, "index.html", "ok", name, "invalid")
	}
	fields := []string{"index.html", "ok"}
	for i := range maxFiles {
		fields = append(fields, fmt.Sprintf("file%d", i), "data")
	}
	c.upload(400, fields...)
	c.upload(413, "index.html", strings.Repeat("x", maxSiteBytes))
	c.request("POST", "/api/artifacts/proxy/unlisted", publisherHeaders(), nil, 400)
	for range maxArtifacts {
		c.request("POST", "/api/artifacts/proxy/docs", publisherHeaders(), nil, 201)
	}
	c.upload(507, "index.html", "full")
}

type delayedOrigin struct{}

func (delayedOrigin) RoundTrip(*http.Request) (*http.Response, error) {
	time.Sleep(100 * time.Millisecond)
	return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
}

func TestParallelArtifactAssets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sites")
	synctest.Test(t, func(t *testing.T) {
		a, err := OpenArtifacts(path, publisher, map[string]string{"docs": "https://example.com"})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		a.transport = delayedOrigin{}
		id, err := a.save(publication{}, map[string][]byte{string(originKey): []byte("docs")})
		if err != nil {
			t.Fatal(err)
		}
		const assets = 20
		codes := make(chan int, assets)
		for i := range assets {
			go func() {
				req := httptest.NewRequest("GET", fmt.Sprintf("/asset%d.js", i), nil)
				w := httptest.NewRecorder()
				a.content(w, req, id, req.URL.Path[1:])
				codes <- w.Code
			}()
		}
		synctest.Wait()
		if len(a.transfers) != cap(a.transfers) {
			t.Error("expected a full batch of transfers")
		}
		for range assets {
			if code := <-codes; code != http.StatusOK {
				t.Errorf("parallel asset returned %d", code)
			}
		}
	})
}

func TestArtifactProxy(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("origin received client details")
		}
		w.Header().Set("Set-Cookie", "secret=origin")
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<script src="asset.js"></script>`)
		case "/asset.js":
			io.WriteString(w, r.Method)
		case "/large":
			w.(http.Flusher).Flush()
			io.WriteString(w, strings.Repeat("a", maxSiteBytes+1))
		case "/redirect":
			http.Redirect(w, r, "https://example.com/secret", 302)
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	transport := upstream.Client().Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	c := serveArtifacts(t, filepath.Join(t.TempDir(), "artifacts"), transport)
	id := c.request("POST", "/api/artifacts/proxy/docs", publisherHeaders(), nil, 201).id(t)
	browser := c.open(id)
	root := c.request("GET", browser.prefix, browser.document, nil, 200)
	if !strings.Contains(root.body, "asset.js") || !strings.Contains(root.Header.Get("Content-Security-Policy"), "sandbox allow-scripts;") || len(root.Cookies()) != 0 {
		t.Fatal("proxy root missing sandbox or relative script")
	}
	view := browser.script
	view.Set("Authorization", "Bearer secret")
	view.Set("Referer", "https://private.test/")
	view.Set("X-Forwarded-For", "192.0.2.1")
	res := c.request("GET", browser.prefix+"asset.js?token=secret", view, nil, 200)
	if res.body != "GET" || len(res.Cookies()) != 0 || res.Header.Get("Content-Type") != "text/javascript" {
		t.Fatal("unexpected proxy response")
	}
	c.request("HEAD", browser.prefix+"asset.js", view, nil, 200)
	c.request("PUT", browser.prefix+"asset.js", view, nil, 405)
	c.request("GET", browser.prefix+"../asset.js", view, nil, 404)
	for _, path := range []string{"large", "redirect"} {
		res := c.request("GET", browser.prefix+path, view, nil, 502)
		if res.Header.Get("Location") != "" || strings.Contains(res.body, "secret") {
			t.Fatal("leaked upstream response")
		}
	}
	endpoint := "/api/artifacts/" + id
	h := publisherHeaders()
	h.Set("Idempotency-Key", "static")
	c.site("PUT", endpoint, h, 200, "index.html", "static")
	if got := c.request("GET", browser.prefix, browser.document, nil, 200).body; got != "static" {
		t.Fatal("replacement retained the proxy origin")
	}
	h.Set("Idempotency-Key", "live")
	if got := c.request("PUT", endpoint+"/proxy/docs", h, nil, 200).id(t); got != id {
		t.Fatal("proxy replacement changed the URL")
	}
	if got := c.request("GET", browser.prefix, browser.document, nil, 200).body; got != root.body {
		t.Fatal("replacement did not restore the proxy")
	}
}

func TestArtifactOrigins(t *testing.T) {
	if _, err := OpenArtifacts(filepath.Join(t.TempDir(), "sites"), "", nil); err == nil {
		t.Fatal("accepted missing publisher token")
	}
	for _, origin := range []string{"http://example.com", "https://example.com:443", "https://example.com/", "https://user:secret@example.com", "https://example.com?key=secret", "https://127.0.0.1", "https://[::1]"} {
		if _, err := OpenArtifacts(filepath.Join(t.TempDir(), "sites"), publisher, map[string]string{"docs": origin}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid origin accepted or echoed")
		}
	}
	for _, addr := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "100.64.1.1", "192.168.0.1", "198.18.0.1", "::1", "fd00::1", "::ffff:10.0.0.1"} {
		if publicIPv4(netip.MustParseAddr(addr).Unmap()) {
			t.Errorf("allowed %s", addr)
		}
	}
	if !publicIPv4(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("blocked public address")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := proxyTransport().DialContext(ctx, "tcp", "127.0.0.1:443"); err == nil || proxyFailure(err) != "non_public_address" {
		t.Fatal("proxy failed to filter resolved destination")
	}
	if proxyFailure(&net.DNSError{Name: "secret.example.org"}) != "dns" || proxyFailure(context.DeadlineExceeded) != "timeout" {
		t.Fatal("expected a sanitized failure category")
	}
}

func TestPublicationRetryAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sites")
	c := serveArtifacts(t, path, nil)
	headers := publisherHeaders()
	headers.Set("Idempotency-Key", "publication")
	const endpoint = "/api/artifacts/proxy/docs"
	id := c.request("POST", endpoint, headers, nil, 201).id(t)
	c.close()
	c = serveArtifacts(t, path, nil)
	if got := c.request("POST", endpoint, headers, nil, 201).id(t); got != id {
		t.Fatal("new artifact on retry")
	}
	c.request("DELETE", "/api/artifacts/"+id, publisherHeaders(), nil, 204)
	c.request("POST", endpoint, headers, nil, 410)
}

func TestReplaceArtifactWithCreationReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sites")
	c := serveArtifacts(t, path, nil)
	id := c.upload(201, "index.html", "one", "old.js", "js").id(t)
	// Seed the persisted MCP receipt independently of the writer under test.
	if err := c.store.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("publications"))
		if err != nil {
			return err
		}
		key := sha256.Sum256([]byte("kelos-create"))
		digest := sha256.Sum256([]byte(`{"index.html":"b25l","old.js":"anM="}` + "\n"))
		return b.Put(key[:], append(digest[:], id...))
	}); err != nil {
		t.Fatal(err)
	}
	for range maxArtifacts - 1 {
		c.request("POST", "/api/artifacts/proxy/docs", publisherHeaders(), nil, 201)
	}
	c.upload(507, "index.html", "full")
	view := c.open(id)
	endpoint := "/api/artifacts/" + id
	update := publisherHeaders()
	update.Set("Artifact-Creation-Key", "kelos-create")
	update.Set("Idempotency-Key", "kelos-second")
	if got := c.site("PUT", endpoint, update, 200, "index.html", "two", "site.js", "ok").id(t); got != id {
		t.Fatal("replacement changed the artifact URL")
	}
	c.request("GET", view.prefix+"old.js", view.script, nil, 404)
	if got := c.request("GET", view.prefix+"site.js", view.script, nil, 200).body; got != "ok" {
		t.Fatal("missing replacement script")
	}
	latest := update.Clone()
	latest.Set("Idempotency-Key", "kelos-third")
	c.site("PUT", endpoint, latest, 200, "index.html", "three")
	c.close()
	c = serveArtifacts(t, path, nil)

	create := publisherHeaders()
	create.Set("Idempotency-Key", "kelos-create")
	if got := c.site("POST", "/api/artifacts", create, 201, "index.html", "one", "old.js", "js").id(t); got != id {
		t.Fatal("creation retry changed the URL")
	}
	if got := c.site("PUT", endpoint, update, 200, "site.js", "ok", "index.html", "two").id(t); got != id {
		t.Fatal("update retry changed the URL")
	}
	c.site("PUT", endpoint, update, 409, "index.html", "changed")
	view = c.open(id)
	if got := c.request("GET", view.prefix, view.document, nil, 200).body; got != "three" {
		t.Fatal("a stale retry overwrote the latest publication")
	}
	c.request("GET", view.prefix+"site.js", view.script, nil, 404)
	c.request("DELETE", endpoint, publisherHeaders(), nil, 204)
	c.site("PUT", endpoint, latest, 410, "index.html", "three")
	c.site("POST", "/api/artifacts", create, 410, "index.html", "one", "old.js", "js")
	update.Set("Idempotency-Key", "kelos-fourth")
	c.site("PUT", endpoint, update, 404, "index.html", "four")
	c.request("GET", view.prefix, view.document, nil, 404)
}

func TestRejectedArtifactReplacement(t *testing.T) {
	c := serveArtifacts(t, filepath.Join(t.TempDir(), "sites"), nil)
	id := c.upload(201, "index.html", "one", "asset.js", "script").id(t)
	view := c.open(id)
	endpoint := "/api/artifacts/" + id
	c.request("PUT", endpoint, view.dashboard, nil, 401)
	c.request("PUT", endpoint, publisherHeaders(), nil, 400)
	h := publisherHeaders()
	h.Set("Idempotency-Key", "replace")
	c.request("PUT", "/api/artifacts/publications", h, nil, 404)
	c.site("PUT", "/api/artifacts/"+strings.Repeat("0", 32), h, 404, "index.html", "two")
	c.request("PUT", endpoint+"/proxy/unlisted", h, nil, 400)
	c.site("PUT", endpoint, h, 400, "asset.js", "missing index")
	c.site("PUT", endpoint, h, 400, "index.html", "two", "../x", "bad")
	c.site("PUT", endpoint, h, 413, "index.html", strings.Repeat("x", maxSiteBytes))
	h.Set("Artifact-Creation-Key", "kelos-unrelated")
	c.site("PUT", endpoint, h, 403, "index.html", "two")
	if got := c.request("GET", view.prefix, view.document, nil, 200).body; got != "one" {
		t.Fatal("rejected update changed the page")
	}
	c.request("GET", view.prefix+"asset.js", view.script, nil, 200)
	h.Del("Artifact-Creation-Key")
	c.site("PUT", endpoint, h, 200, "index.html", "two")
	if got := c.request("GET", view.prefix, view.document, nil, 200).body; got != "two" {
		t.Fatal("failed update consumed the key")
	}
}
