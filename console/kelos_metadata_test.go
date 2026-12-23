package console

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kelos-dev/aloop"
)

func metadataFixture(t *testing.T, handler http.HandlerFunc) *KelosMetadataConfig {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/apis/kelos.dev/v1alpha2/namespaces/sample/sessions" ||
			r.URL.Query().Get("limit") != "100" || r.Header.Get("Accept") != "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1" ||
			r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected metadata request %s %s", r.Method, r.URL)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	cfg := &KelosMetadataConfig{Origin: server.URL, TokenFile: filepath.Join(dir, "token"), CAFile: filepath.Join(dir, "ca.crt")}
	if err := os.WriteFile(cfg.TokenFile, []byte("metadata-only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(cfg.CAFile, cert, 0600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestKelosMetadataReporting(t *testing.T) {
	var calls atomic.Int32
	cfg := metadataFixture(t, func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call > 2 {
			if r.Header.Get("Authorization") != "Bearer rotated" {
				t.Error("did not reload the token")
			}
			http.Error(w, "sensitive", 403)
			return
		}
		if r.Header.Get("Authorization") != "Bearer metadata-only" {
			t.Error("wrong metadata credentials")
		}
		switch r.URL.Query().Get("continue") {
		case "":
			io.WriteString(w, `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","metadata":{"continue":"next+page=&"},"items":[
			 {"metadata":{"namespace":"sample","uid":"c","annotations":{"kelos.dev/manager-uid":"b","sensitive":"hidden value"}}},
			 {"metadata":{"namespace":"sample","uid":"replaced","name":"editor-child","annotations":{"kelos.dev/manager-uid":"a"}}}
			]}`)
		case "next+page=&":
			io.WriteString(w, `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","items":[
			 {"metadata":{"namespace":"sample","uid":"b","annotations":{"kelos.dev/manager-uid":"a"}}},
			 {"metadata":{"namespace":"sample","uid":"a","labels":{"kelos.dev/manager-uid":"c"}}}
			]}`)
		default:
			t.Error("unexpected metadata page")
		}
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/api/sessions?namespace=sample" || r.Header.Get("Authorization") != "Bearer console-only" {
			t.Errorf("unexpected Console request %s", r.URL)
		}
		io.WriteString(w, kelosList)
	}))
	defer upstream.Close()
	k, err := NewKelos(KelosConfig{Origin: upstream.URL, PublicOrigin: "https://kelos.example", Namespace: "sample", Metadata: cfg}, "console-only")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	h := testConsole(t, inbox, Config{Password: "password", Kelos: k})
	get := func() string {
		req := httptest.NewRequest("GET", "/kelos?session=docs&namespace=ignored", nil)
		req.SetBasicAuth("aloop", "password")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		body := res.Body.String()
		if res.Code != 200 || !strings.Contains(body, "Editing") || !strings.Contains(body, "Messages are available") {
			t.Fatalf("missing Session details, status %d", res.Code)
		}
		if strings.Count(body, `href="https://kelos.example/namespaces/sample/sessions/docs"`) != 2 ||
			strings.Count(body, `href="https://github.com/example/project/pull/12"`) != 2 {
			t.Fatal("missing Console or PR links")
		}
		for _, bad := range []string{"metadata-only", "console-only", "sensitive", "hidden value", "replaced", "kelos.dev/manager-uid", cfg.Origin, upstream.URL} {
			if strings.Contains(body, bad) {
				t.Errorf("metadata leaked: %s", bad)
			}
		}
		return body
	}
	sessionRequest(h, "GET", "/kelos", nil, nil, "")
	if calls.Load() != 0 {
		t.Fatal("unauthenticated metadata lookup")
	}
	first := get()
	if calls.Load() != 2 || strings.Count(first, "Workers of ") != 2 || !strings.Contains(first, `Workers of review`) || !strings.Contains(first, `Workers of Editing`) || strings.Contains(first, "Circular reporting line") {
		t.Fatal("missing or incorrect UID hierarchy")
	}
	if err := os.WriteFile(cfg.TokenFile, []byte("rotated"), 0600); err != nil {
		t.Fatal(err)
	}
	if body := get(); !strings.Contains(body, "Reporting lines unavailable") || strings.Contains(body, "Workers of ") {
		t.Fatal("expected a flat list after denied metadata access")
	}
}

func TestKelosMetadataLimits(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		calls          int32
	}{
		{"full objects", `{"kind":"SessionList","apiVersion":"kelos.dev/v1alpha2","items":[]}`, 1},
		{"foreign namespace", `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","items":[{"metadata":{"namespace":"other","uid":"b"}}]}`, 1},
		{"too many pages", `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","metadata":{"continue":"more"},"items":[{"metadata":{"namespace":"sample","uid":"b","annotations":{"kelos.dev/manager-uid":"a"}}}]}`, 4},
		{"oversize", `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","items":[]}` + strings.Repeat(" ", 4<<20), 1},
		{"redirect", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			cfg := metadataFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.response == "" {
					http.Redirect(w, r, "/private", 302)
					return
				}
				io.WriteString(w, tc.response)
			})
			m, err := newKelosMetadata(*cfg, "sample")
			if err != nil {
				t.Fatal(err)
			}
			if managers, err := m.managers(t.Context()); err == nil || len(managers) > 0 || calls.Load() != tc.calls {
				t.Fatalf("got %v, %v, %d calls", managers, err, calls.Load())
			}
		})
	}
}

func TestKelosMetadataConfiguration(t *testing.T) {
	for _, cfg := range []KelosMetadataConfig{
		{Origin: "http://example.org", TokenFile: "/token"},
		{Origin: "https://example.org/other", TokenFile: "/token"},
		{Origin: "https://user@example.org", TokenFile: "/token"},
		{Origin: "https://example.org"},
	} {
		if _, err := NewKelos(KelosConfig{Origin: "https://console.example", PublicOrigin: "https://kelos.example", Namespace: "sample", Metadata: &cfg}, "console-only"); err == nil {
			t.Errorf("accepted invalid configuration %+v", cfg)
		}
	}
}
