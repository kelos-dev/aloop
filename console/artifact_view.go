package console

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const viewCookie = "__Secure-aloop-asset"

var policyHost = regexp.MustCompile(`^[a-zA-Z0-9.\[\]:-]+$`)

type artifactView struct {
	prefix  string
	session []byte
	expires time.Time
}

func (a *Artifacts) enter(w http.ResponseWriter, r *http.Request, auth dashboardAuth, id string) {
	session := auth.sessionDigest(r)
	if session == nil {
		http.Redirect(w, r, loginURL(signInTarget(r.URL.Path), ""), http.StatusSeeOther)
		return
	}
	var exists bool
	err := a.db.View(func(tx *bolt.Tx) error {
		exists = tx.Bucket([]byte(id)) != nil
		return nil
	})
	if err != nil {
		slog.Error("Could not look up artifact", "error", err)
		http.Error(w, "Unable to read artifact.", http.StatusInternalServerError)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}

	// An opaque sandbox makes cross-site asset requests. Bind a separate
	// cookie to an unpredictable path so knowing a site's ID cannot authorize
	// a third-party script include. The path alone never grants access.
	prefix := "/artifacts/" + id + "/" + rand.Text() + "/"
	token := rand.Text()
	now := time.Now()
	expires := now.Add(10 * time.Minute)
	a.mu.Lock()
	for key, v := range a.views {
		if !now.Before(v.expires) {
			delete(a.views, key)
		}
	}
	if len(a.views) >= 1024 {
		a.mu.Unlock()
		http.Error(w, "Too many active views.", http.StatusTooManyRequests)
		return
	}
	a.views[token] = artifactView{prefix, session, expires}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: viewCookie, Value: token, Path: prefix, HttpOnly: true,
		Secure: true, SameSite: http.SameSiteNoneMode, Expires: expires,
	})
	http.Redirect(w, r, prefix, http.StatusSeeOther)
}

func (a *Artifacts) serve(w http.ResponseWriter, r *http.Request, auth dashboardAuth, tail string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Only GET and HEAD are supported.", http.StatusMethodNotAllowed)
		return
	}
	id, rest, viewing := strings.Cut(tail, "/")
	if !artifactID.MatchString(id) || r.URL.RawPath != "" || !policyHost.MatchString(r.Host) {
		http.NotFound(w, r)
		return
	}
	// A script runs under the including page's CSP. Deny dashboard includes
	// and clients without Fetch Metadata, even with a valid asset cookie.
	dest := r.Header.Get("Sec-Fetch-Dest")
	mode := r.Header.Get("Sec-Fetch-Mode")
	site := r.Header.Get("Sec-Fetch-Site")
	document := dest == "document" && mode == "navigate"
	// Firefox attributes background images to the linked stylesheet's origin.
	image := dest == "image" && (site == "cross-site" || site == "same-origin")
	asset := mode == "no-cors" && (image || (dest == "script" || dest == "style") && site == "cross-site")
	if r.Header.Get("Service-Worker") != "" || (!document && !(viewing && asset)) {
		http.Error(w, "Open the artifact in a browser.", http.StatusForbidden)
		return
	}
	if !viewing {
		a.enter(w, r, auth, id)
		return
	}
	_, name, ok := strings.Cut(rest, "/")
	if !ok || (name != "" && !validSitePath(strings.TrimSuffix(name, "/"))) {
		http.NotFound(w, r)
		return
	}
	prefix := strings.TrimSuffix(r.URL.Path, name)
	if !a.canView(r, auth, prefix, document) {
		http.Error(w, "Reopen the original artifact link.", http.StatusForbidden)
		return
	}
	scheme := "https://"
	if !sessionCookie(r).Secure {
		scheme = "http://"
	}
	source := scheme + r.Host + prefix
	h.Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' "+source+"; style-src 'unsafe-inline' "+source+"; img-src data: "+source+"; worker-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	a.content(w, r, id, name)
}

func (a *Artifacts) canView(r *http.Request, auth dashboardAuth, prefix string, document bool) bool {
	c, err := r.Cookie(viewCookie)
	if err != nil {
		return false
	}
	a.mu.Lock()
	view := a.views[c.Value]
	a.mu.Unlock()
	now := time.Now()
	if view.prefix != prefix || !now.Before(view.expires) {
		return false
	}
	if document {
		return bytes.Equal(auth.sessionDigest(r), view.session)
	}
	valid, err := auth.inbox.DashboardSessionValid(view.session, now)
	if err != nil {
		slog.Error("Artifact session lookup failed", "error", err)
	}
	return err == nil && valid
}

func (a *Artifacts) content(w http.ResponseWriter, r *http.Request, id, name string) {
	if !a.acquire(w, r) {
		return
	}
	defer func() { <-a.transfers }()
	var data []byte
	var proxy string
	err := a.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(id))
		if b == nil {
			return nil
		}
		proxy = string(b.Get(originKey))
		if proxy == "" {
			if name == "" || strings.HasSuffix(name, "/") {
				name += "index.html"
			}
			data = bytes.Clone(b.Get([]byte(name)))
		}
		return nil
	})
	if err != nil {
		slog.Error("Could not read artifact", "error", err)
		http.Error(w, "Unable to read artifact.", http.StatusInternalServerError)
		return
	}
	if a.origins[proxy] != "" {
		a.proxy(w, r, proxy, name)
		return
	}
	if data == nil {
		http.NotFound(w, r)
		return
	}
	typ := mime.TypeByExtension(path.Ext(name))
	if typ == "" {
		typ = "application/octet-stream"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodGet {
		w.Write(data)
	}
}
