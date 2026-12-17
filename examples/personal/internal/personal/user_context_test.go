package personal

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGoogleUserContext(t *testing.T) {
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			if q.Get("labelIds") != "INBOX" || !strings.HasPrefix(q.Get("q"), "after:") || q.Get("maxResults") != "5" {
				t.Errorf("unexpected Gmail filter: %v", q)
			}
			fmt.Fprint(w, `{"messages":[{"id":"one"},{"id":"gone"}],"nextPageToken":"more"}`)
		case "/gmail/v1/users/me/messages/one":
			if q.Get("format") != "metadata" {
				t.Error("expected Gmail metadata only")
			}
			fmt.Fprint(w, `{"labelIds":["INBOX"],"snippet":"Review Friday","payload":{"headers":[{"name":"From","value":"Maya"},{"name":"Subject","value":"Indigo"}]}}`)
		case "/gmail/v1/users/me/messages/gone":
			w.WriteHeader(http.StatusNotFound)
		case "/drive/v3/files":
			if !strings.Contains(q.Get("q"), googleDocMIME) || !strings.Contains(q.Get("q"), "modifiedTime >") || q.Get("orderBy") != "modifiedTime desc" || q.Get("pageSize") != "5" {
				t.Errorf("unexpected Docs filter: %v", q)
			}
			fmt.Fprint(w, `{"files":[{"name":"Indigo launch plan","modifiedTime":"2026-12-15T10:00:00Z"}]}`)
		case calendarPath:
			start, _ := time.Parse(time.RFC3339, q.Get("timeMin"))
			end, _ := time.Parse(time.RFC3339, q.Get("timeMax"))
			if end.Sub(start) != 7*24*time.Hour || q.Get("maxResults") != "5" || q.Get("singleEvents") != "true" {
				t.Errorf("unexpected calendar filter: %v", q)
			}
			fmt.Fprint(w, `{"items":[{"summary":"Indigo review","start":{"date":"2026-12-18"}},{"status":"cancelled","summary":"Old meeting"}]}`)
		default:
			t.Errorf("unexpected read %s", r.URL)
		}
	})
	g.Current().calendar = true
	got := g.UserContext(t.Context()).Data.(googleContext)
	if got.Account != "me@example.org" || len(got.Mail) != 1 || !strings.HasPrefix(got.Mail[0], "gmail:me@example.org:one ") || !strings.Contains(got.Mail[0], "Maya. Subject Indigo. Review Friday") ||
		len(got.Docs) != 1 || got.Docs[0] != "2026-12-15T10:00:00Z Indigo launch plan" ||
		len(got.Events) != 1 || got.Events[0] != "2026-12-18 Indigo review" {
		t.Fatalf("unexpected context: %+v", got)
	}
}

func TestUserContextUsesCurrentGrants(t *testing.T) {
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/drive/v3/files":
			fmt.Fprint(w, `{"files":[{"name":"Project notes"}]}`)
		default:
			t.Errorf("unexpected read %s", r.URL)
		}
	})
	sample := g.UserContext(t.Context())
	if len(sample.Unavailable) != 1 || sample.Unavailable[0] != "Gmail" {
		t.Fatalf("missing Gmail failure: %+v", sample)
	}
	got := sample.Data.(googleContext)
	if len(got.Mail) != 0 || len(got.Docs) != 1 {
		t.Fatalf("missing partial context: %+v", got)
	}
	g.Current().drive = false
	if got := g.UserContext(t.Context()); got.Data != nil {
		t.Fatalf("context after removing Docs access: %+v", got)
	}
	g.current.Store(nil)
	if got := g.UserContext(t.Context()); got.Data != nil {
		t.Fatalf("disconnected context: %+v", got)
	}
}

func TestUserContextDiscardsReplacedGrant(t *testing.T) {
	var g *GoogleConnection
	g = testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/drive/v3/files" {
			g.current.Store(&Google{email: "other@example.org"})
			fmt.Fprint(w, `{"files":[{"name":"Private notes"}]}`)
			return
		}
		fmt.Fprint(w, `{}`)
	})
	if got := g.UserContext(t.Context()); got.Data != nil {
		t.Fatalf("context crossed accounts: %+v", got)
	}
}

func TestMemoryScopeFollowsGoogleGrant(t *testing.T) {
	var g *GoogleConnection
	local := g.MemoryScope()
	g = &GoogleConnection{}
	seen := map[string]bool{local: true}
	for _, account := range []*Google{
		{email: "one@example.org"},
		{email: "one@example.org", drive: true},
		{email: "one@example.org", calendar: true},
		{email: "one@example.org", drive: true, calendar: true},
		{email: "two@example.org"},
	} {
		g.current.Store(account)
		scope := g.MemoryScope()
		if scope == "" || seen[scope] {
			t.Fatal("memory scope shared across accounts or grants")
		}
		seen[scope] = true
	}
	g.current.Store(nil)
	if local == "" || g.MemoryScope() != local {
		t.Fatal("expected local memory without a connected account")
	}
}
