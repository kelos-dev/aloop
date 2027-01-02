package console

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

const rememberedLifetime = 30 * 24 * time.Hour
const browserLifetime = 12 * time.Hour

type dashboardAuth struct {
	inbox    *aloop.Inbox
	password string
}

func (a dashboardAuth) passwordMatches(supplied string) bool {
	got, want := sha256.Sum256([]byte(supplied)), sha256.Sum256([]byte(a.password))
	return a.password != "" && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func sessionCookie(r *http.Request) *http.Cookie {
	// TLS can terminate at the dev ingress. Only loopback development uses an HTTP cookie.
	host := (&url.URL{Host: r.Host}).Hostname()
	local := r.TLS == nil && (host == "localhost" || net.ParseIP(host).IsLoopback())
	c := &http.Cookie{Name: "__Host-aloop-session", Path: "/", HttpOnly: true, Secure: !local, SameSite: http.SameSiteLaxMode}
	if local {
		c.Name = "aloop-session"
	}
	return c
}

func (a dashboardAuth) digest(token string) []byte {
	// Binding the lookup key to the dashboard password invalidates sessions on rotation.
	mac := hmac.New(sha256.New, []byte(a.password))
	mac.Write([]byte(token))
	return mac.Sum(nil)
}

func (a dashboardAuth) hasSession(r *http.Request) bool {
	return a.sessionDigest(r) != nil
}

func (a dashboardAuth) sessionDigest(r *http.Request) []byte {
	c, err := r.Cookie(sessionCookie(r).Name)
	if a.password == "" || err != nil {
		return nil
	}
	digest := a.digest(c.Value)
	valid, err := a.inbox.DashboardSessionValid(digest, time.Now())
	if err != nil {
		slog.Error("Dashboard session lookup failed", "error", err)
	}
	if !valid {
		return nil
	}
	return digest
}

func browserNavigation(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (a dashboardAuth) basicStatus(w http.ResponseWriter, r *http.Request) int {
	if a.password == "" {
		return http.StatusForbidden
	}
	user, supplied, ok := r.BasicAuth()
	if ok && user == "aloop" && a.passwordMatches(supplied) {
		return http.StatusOK
	}
	// Browsers use the dashboard form. HTTP clients can still negotiate Basic authentication.
	if r.Header.Get("Sec-Fetch-Mode") == "" && !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("WWW-Authenticate", `Basic realm="aloop", charset="UTF-8"`)
	}
	return http.StatusUnauthorized
}

func (a dashboardAuth) status(w http.ResponseWriter, r *http.Request) int {
	if a.hasSession(r) {
		return http.StatusOK
	}
	return a.basicStatus(w, r)
}

func signInTarget(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "" && u.Host == "" {
		if u.Path == "/merged-prs" {
			return &url.URL{Path: u.Path, RawQuery: u.Query().Encode()}
		}
		if id, ok := strings.CutPrefix(u.Path, "/artifacts/"); ok && artifactID.MatchString(id) {
			return &url.URL{Path: u.Path}
		}
		switch u.Path {
		case "/inbox", "/notifications", "/chat", "/chat/steps", "/preferences", "/memory", "/kelos":
			query := u.Query()
			target := &url.URL{Path: u.Path, RawQuery: query.Encode()}
			if target.Path == "/chat" && query.Get("reply") != "" {
				target.Fragment = "compose"
			}
			return target
		}
	}
	return &url.URL{Path: "/chat"}
}

func loginURL(target *url.URL, retry string) string {
	query := url.Values{"next": {target.String()}}
	if retry != "" {
		query.Set("retry", retry)
	}
	return "/login?" + query.Encode()
}

func (a dashboardAuth) register(mux *http.ServeMux) {
	cross := http.NewCrossOriginProtection()
	mux.Handle("POST /login", cross.Handler(http.HandlerFunc(a.login)))
	mux.Handle("POST /logout", cross.Handler(http.HandlerFunc(a.logout)))
}

func (a dashboardAuth) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.password == "" {
		http.Error(w, "Private dashboard access is disabled.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid sign-in form.", http.StatusBadRequest)
		return
	}
	target := signInTarget(r.PostForm.Get("next"))
	remember := r.PostForm.Get("remember") == "on"
	if !a.passwordMatches(r.PostForm.Get("password")) {
		retry := "password"
		if remember {
			retry = "remember"
		}
		http.Redirect(w, r, loginURL(target, retry), http.StatusSeeOther)
		return
	}
	if a.issueSession(w, r, remember) {
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
	}
}

func (a dashboardAuth) issueSession(w http.ResponseWriter, r *http.Request, remember bool) bool {
	now := time.Now()
	lifetime := browserLifetime
	c := sessionCookie(r)
	c.Value = rand.Text()
	if remember {
		lifetime = rememberedLifetime
		c.MaxAge = int(lifetime.Seconds())
		c.Expires = now.Add(lifetime)
	}
	if err := a.inbox.SaveDashboardSession(a.digest(c.Value), now, now.Add(lifetime)); err != nil {
		http.Error(w, "Unable to save the dashboard session.", http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, c)
	return true
}

func (a dashboardAuth) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := sessionCookie(r)
	if stored, err := r.Cookie(c.Name); err == nil {
		if err := a.inbox.DeleteDashboardSession(a.digest(stored.Value)); err != nil {
			http.Error(w, "Unable to sign out.", http.StatusInternalServerError)
			return
		}
	}
	c.MaxAge = -1
	http.SetCookie(w, c)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
