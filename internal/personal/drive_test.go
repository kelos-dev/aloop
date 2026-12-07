package personal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

func TestChatFindsAndReadsGoogleDoc(t *testing.T) {
	const term = `Sam's Q\A`
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/drive/v3/files":
			if r.URL.Query().Has("orderBy") {
				t.Fatal("Drive full-text search does not support orderBy")
			}
			if got := r.URL.Query().Get("q"); got != `trashed = false and mimeType = 'application/vnd.google-apps.document' and (name contains 'Sam\'s Q\\A' or fullText contains 'Sam\'s Q\\A')` {
				t.Fatalf("unexpected Drive query %q", got)
			}
			fmt.Fprint(w, `{"files":[{"id":"archived_agenda","name":"Sam's Q&A","modifiedTime":"2020-01-01T00:00:00Z"}]}`)
		case "/drive/v3/files/archived_agenda/export":
			fmt.Fprint(w, "The meeting was in June.")
		default:
			t.Fatalf("unexpected Google API request: %s", r.URL)
		}
	})
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		turn := input.(map[string]any)
		data, err := json.Marshal(turn["read_results"])
		if err != nil {
			t.Fatal(err)
		}
		var results []struct{ Result string }
		if err := json.Unmarshal(data, &results); err != nil {
			t.Fatal(err)
		}
		switch len(results) {
		case 0:
			return json.Marshal(map[string]any{"tool": "search_google_docs", "args": map[string]string{"query": term}})
		case 1:
			var found []struct{ ID string }
			if err := json.Unmarshal([]byte(results[0].Result), &found); err != nil || len(found) != 1 {
				t.Fatalf("search results: %v", results)
			}
			return json.Marshal(map[string]any{"tool": "read_google_doc", "args": map[string]string{"id": found[0].ID}})
		default:
			return json.Marshal(map[string]string{"answer": results[1].Result})
		}
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	agent, err := aloop.New(inbox, "Help with Google Docs", time.UTC, aloop.PromptTriage(worker), worker, Tools(MailSources{Google: g}, nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("search", "Find Sam's Q&A and tell me when the meeting was.", ""); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer, err := inbox.ChatMessage("answer:user:search")
	if err != nil || answer.Text != "The meeting was in June." {
		t.Fatalf("unexpected chat answer: %+v, %v", answer, err)
	}
}

func TestDriveChangeSignals(t *testing.T) {
	const firstDoc = `{"file":{"id":"doc","name":"Roadmap","mimeType":"application/vnd.google-apps.document","version":"3","webViewLink":"https://docs.google.com/document/d/doc/edit"}}`
	fail := true
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/profile":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/drive/v3/changes/startPageToken":
			fmt.Fprint(w, `{"startPageToken":"start"}`)
		case "/drive/v3/changes":
			q := r.URL.Query()
			if q.Get("supportsAllDrives") != "true" || q.Get("includeItemsFromAllDrives") != "true" || q.Get("includeRemoved") != "false" {
				t.Fatalf("unexpected change request: %v", q)
			}
			switch q.Get("pageToken") {
			case "start":
				fmt.Fprintf(w, `{"nextPageToken":"page2","changes":[%s,{"file":{"mimeType":"application/pdf"}},{"file":{"id":"trashed","name":"Draft","mimeType":"application/vnd.google-apps.document","version":"2","trashed":true}}]}`, firstDoc)
			case "page2":
				if fail {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				fmt.Fprintf(w, `{"newStartPageToken":"end","changes":[%s,%s]}`, firstDoc, strings.Replace(firstDoc, `"3"`, `"4"`, 1))
			case "end":
				fmt.Fprint(w, `{"newStartPageToken":"end"}`)
			default:
				t.Fatalf("unexpected change token: %v", q)
			}
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	})
	path := filepath.Join(t.TempDir(), "inbox")
	inbox, err := aloop.OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func(wantCursor string, wantSignals int) {
		t.Helper()
		cursor, err := inbox.Cursor("drive:me@example.org")
		if err != nil || cursor != wantCursor {
			t.Fatalf("cursor: %q, %v", cursor, err)
		}
		status, err := inbox.Status()
		if err != nil || len(status.Pending) != wantSignals {
			t.Fatalf("signals: %+v, %v", status, err)
		}
		for _, p := range status.Pending {
			if p.Ref == "trashed" && p.Source == "google_doc" && strings.Contains(p.Summary, "moved to trash: Draft") {
				continue
			}
			if p.Source != "google_doc" || p.Ref != "doc" || !strings.Contains(p.Summary, "Roadmap") {
				t.Fatalf("unexpected signal: %+v", p)
			}
		}
	}
	if err := g.Collect(t.Context(), inbox); !errors.Is(err, googleStatus(503)) {
		t.Fatalf("Gmail failure: %v", err)
	}
	check("start", 0)
	if err := g.Collect(t.Context(), inbox); !errors.Is(err, googleStatus(502)) {
		t.Fatalf("page failure: %v", err)
	}
	check("page2", 2)
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, err = aloop.OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	fail = false
	for range 2 {
		if err := g.Collect(t.Context(), inbox); !errors.Is(err, googleStatus(503)) {
			t.Fatalf("Gmail failure: %v", err)
		}
		check("end", 3)
	}
}

func TestDriveSignalsRequireConsent(t *testing.T) {
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gmail/v1/users/me/profile" {
			t.Fatalf("unexpected request: %s", r.URL)
		}
		fmt.Fprint(w, `{"emailAddress":"me@example.org","historyId":"10"}`)
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	if err := g.Collect(t.Context(), inbox); err != nil {
		t.Fatal(err)
	}
	if cursor, err := inbox.Cursor("drive:me@example.org"); cursor != "" || err != nil {
		t.Fatalf("Drive cursor %q: %v", cursor, err)
	}
}

func TestDriveRejectsDocumentSearch(t *testing.T) {
	g := testGoogle(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	_, err := g.listDocs(t.Context(), aloop.Call{Args: map[string]string{"query": "agenda"}})
	var problem aloop.ToolError
	if !errors.As(err, &problem) {
		t.Fatalf("expected a recoverable search error, got %v", err)
	}
}
