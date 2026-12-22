package console

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	maxArtifacts = 32
	maxFiles     = 128
	maxSiteBytes = 4 << 20
)

var (
	artifactID   = regexp.MustCompile(`^[a-f0-9]{32}$`)
	sitePath     = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*$`)
	dnsName      = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	publications = []byte("publications")
	errConflict  = errors.New("publication key already used")
	errRemoved   = errors.New("artifact removed")
	originKey    = []byte("@origin")
	errFull      = errors.New("artifact limit reached")
	errSite      = errors.New("invalid site")
)

// Artifacts stores immutable sites separately from the agent's private inbox.
type Artifacts struct {
	db        *bolt.DB
	token     [32]byte
	origins   map[string]string
	transport http.RoundTripper
	transfers chan struct{}

	mu    sync.Mutex
	views map[string]artifactView
}

// OpenArtifacts opens a private site store. Each optional proxy origin maps
// a publisher-facing name to an operator-approved HTTPS origin.
func OpenArtifacts(path, token string, origins map[string]string) (*Artifacts, error) {
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("artifacts require a publisher token of at least 32 non-space characters")
	}
	a := &Artifacts{
		token:   sha256.Sum256([]byte(token)),
		origins: make(map[string]string), transport: proxyTransport(),
		transfers: make(chan struct{}, 8), views: make(map[string]artifactView),
	}
	for name, origin := range origins {
		host, ok := strings.CutPrefix(origin, "https://")
		if !ok || !dnsName.MatchString(host) || len(host) > 253 ||
			!sitePath.MatchString(name) || strings.Contains(name, "/") || len(name) > 64 {
			return nil, errors.New("artifacts require named HTTPS origins without ports, paths or credentials")
		}
		a.origins[name] = host
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	a.db = db
	return a, nil
}

// Close releases the artifact store after the HTTP server stops.
func (a *Artifacts) Close() error { return a.db.Close() }

func (a *Artifacts) register(mux *http.ServeMux, auth dashboardAuth) (http.Handler, error) {
	if auth.password == "" || sha256.Sum256([]byte(auth.password)) == a.token {
		return nil, errors.New("artifacts require a dashboard password distinct from the publisher token")
	}
	publish := http.NewCrossOriginProtection().Handler(http.HandlerFunc(a.publish))
	mux.Handle("POST /api/artifacts", publish)
	mux.Handle("POST /api/artifacts/proxy/{name}", publish)
	mux.Handle("DELETE /api/artifacts/{id}", publish)
	// Inspect artifact paths before ServeMux can redirect a non-canonical path.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tail, ok := strings.CutPrefix(r.URL.Path, "/artifacts/"); ok {
			a.serve(w, r, auth, tail)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func (a *Artifacts) publish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	digest := sha256.Sum256([]byte(value))
	if !ok || subtle.ConstantTimeCompare(digest[:], a.token[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Publisher token required.", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodDelete {
		a.remove(w, r)
		return
	}

	var files map[string][]byte
	if name := r.PathValue("name"); name != "" {
		if a.origins[name] == "" {
			http.Error(w, "Unknown proxy origin.", http.StatusBadRequest)
			return
		}
		files = map[string][]byte{string(originKey): []byte(name)}
	} else {
		if !a.acquire(w, r) {
			return
		}
		defer func() { <-a.transfers }()
		var err error
		files, err = readSite(w, r)
		if err != nil {
			var limit *http.MaxBytesError
			switch {
			case errors.Is(err, os.ErrDeadlineExceeded):
				http.Error(w, "Artifact upload timed out.", http.StatusRequestTimeout)
			case errors.As(err, &limit):
				http.Error(w, "Site exceeds upload limit.", http.StatusRequestEntityTooLarge)
			default:
				http.Error(w, "Expected a multipart site with index.html and unique relative paths.", http.StatusBadRequest)
			}
			return
		}
	}

	id, err := a.save(r.Header.Get("Idempotency-Key"), files)
	if err == errConflict {
		http.Error(w, "Publication key already used with different content.", http.StatusConflict)
		return
	}
	if err == errRemoved {
		http.Error(w, "Artifact removed.", http.StatusGone)
		return
	}
	if err == errFull {
		http.Error(w, "Delete an artifact to free space.", http.StatusInsufficientStorage)
		return
	}
	if err != nil {
		slog.Error("Could not store artifact", "error", err)
		http.Error(w, "Unable to store artifact.", http.StatusInternalServerError)
		return
	}
	entry := "/artifacts/" + id
	w.Header().Set("Location", entry)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"id": id, "url": entry})
}

func (a *Artifacts) save(requestID string, files map[string][]byte) (string, error) {
	var key [16]byte
	rand.Read(key[:])
	id := hex.EncodeToString(key[:])
	var digest []byte
	if requestID != "" {
		// Hash the validated files in stable name order, independent of multipart boundaries.
		h := sha256.New()
		if err := json.NewEncoder(h).Encode(files); err != nil {
			return "", err
		}
		digest = h.Sum(nil)
	}
	err := a.db.Update(func(tx *bolt.Tx) error {
		if requestID != "" {
			// Commit the receipt with the site. Keep it after deletion so a
			// delayed retry cannot restore a revoked artifact.
			b, err := tx.CreateBucketIfNotExists(publications)
			if err != nil {
				return err
			}
			k := sha256.Sum256([]byte(requestID))
			if receipt := b.Get(k[:]); receipt != nil {
				prior, ok := bytes.CutPrefix(receipt, digest)
				if !ok {
					return errConflict
				}
				if tx.Bucket(prior) == nil {
					return errRemoved
				}
				id = string(prior)
				return nil
			}
			if err := b.Put(k[:], append(digest, id...)); err != nil {
				return err
			}
		}
		count := 0
		if err := tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
			if !bytes.Equal(name, publications) {
				count++
			}
			return nil
		}); err != nil {
			return err
		}
		if count >= maxArtifacts {
			return errFull
		}
		b, err := tx.CreateBucket([]byte(id))
		if err != nil {
			return err
		}
		for name, data := range files {
			if err := b.Put([]byte(name), data); err != nil {
				return err
			}
		}
		return nil
	})
	return id, err
}

func (a *Artifacts) remove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !artifactID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	err := a.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket([]byte(id)) })
	switch err {
	case nil:
		w.WriteHeader(http.StatusNoContent)
	case bolt.ErrBucketNotFound:
		http.NotFound(w, r)
	default:
		slog.Error("Could not delete artifact", "error", err)
		http.Error(w, "Unable to delete artifact.", http.StatusInternalServerError)
	}
}

func (a *Artifacts) acquire(w http.ResponseWriter, r *http.Request) bool {
	// Let parallel page assets queue while leaving time for the transfer within the server's write deadline.
	select {
	case a.transfers <- struct{}{}:
		return true
	case <-r.Context().Done():
		return false
	case <-time.After(3 * time.Second):
		http.Error(w, "Artifact server busy.", http.StatusServiceUnavailable)
		return false
	}
}

// ValidSitePath reports whether a relative file name is safe for the site API.
func ValidSitePath(name string) bool {
	return len(name) <= 256 && sitePath.MatchString(name)
}

func readSite(w http.ResponseWriter, r *http.Request) (map[string][]byte, error) {
	// Keep the deadline while net/http drains any unread body before writing the response.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, maxSiteBytes)
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		// Multipart filenames can be reduced to a basename. Field names retain the full site path.
		name := part.FormName()
		if _, duplicate := files[name]; duplicate || len(files) >= maxFiles || !ValidSitePath(name) {
			return nil, errSite
		}
		files[name], err = io.ReadAll(part)
		if err != nil {
			return nil, err
		}
	}
	if _, ok := files["index.html"]; !ok {
		return nil, errSite
	}
	// The multipart reader stops at the final boundary, before any epilogue.
	_, err = io.Copy(io.Discard, r.Body)
	return files, err
}
