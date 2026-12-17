package personal

import (
	"context"
	"encoding/base64"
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

const gmailMessages = "/gmail/v1/users/me/messages"

func TestE2EChatReadsGmailWithoutNotification(t *testing.T) {
	const query = `from:maya@example.org subject:"출장 일정" before:2024/01/01`
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case gmailMessages:
			if q.Get("maxResults") != "10" || q.Get("q") != query || q.Has("labelIds") {
				t.Fatalf("unexpected search: %v", q)
			}
			fmt.Fprint(w, `{"messages":[{"id":"archived"}]}`)
		case gmailMessages + "/archived":
			switch q.Get("format") {
			case "metadata":
				fmt.Fprint(w, `{"labelIds":["IMPORTANT"],"snippet":"See itinerary","payload":{"headers":[{"name":"Subject","value":"출장 일정"}]}}`)
			case "raw":
				raw := "From: Maya <maya@example.org>\r\nSubject: 출장 일정\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n부산행 열차는 10시 30분에 출발합니다."
				fmt.Fprintf(w, `{"raw":%q}`, base64.RawURLEncoding.EncodeToString([]byte(raw)))
			default:
				t.Fatalf("unexpected format: %v", q)
			}
		default:
			t.Fatalf("unexpected request: %v", r.URL)
		}
	})
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	worker := modelFunc(func(_ context.Context, _ string, input any) (json.RawMessage, error) {
		var turn struct {
			Tools   map[string]struct{ Lookup bool }
			Results []struct{ Result string } `json:"read_results"`
		}
		data, err := json.Marshal(input)
		if err != nil || json.Unmarshal(data, &turn) != nil {
			t.Fatal("invalid chat turn")
		}
		for _, name := range []string{"list_recent_gmail", "search_gmail", "search_gmail_page", "read_gmail_message"} {
			if !turn.Tools[name].Lookup {
				t.Fatalf("missing chat lookup %s", name)
			}
		}
		switch len(turn.Results) {
		case 0:
			return json.Marshal(map[string]any{"tool": "search_gmail", "args": map[string]string{"query": query}})
		case 1:
			var result struct{ Messages []gmailPreview }
			if err := json.Unmarshal([]byte(turn.Results[0].Result), &result); err != nil || len(result.Messages) != 1 || result.Messages[0].Subject != "출장 일정" || result.Messages[0].ID != "gmail:me@example.org:archived" {
				t.Fatalf("search results: %+v", turn.Results)
			}
			return json.Marshal(map[string]any{"tool": "read_gmail_message", "args": map[string]string{"id": result.Messages[0].ID, "offset": "0"}})
		default:
			if !strings.Contains(turn.Results[1].Result, "부산행 열차는 10시 30분에 출발합니다.") {
				t.Fatalf("missing body: %+v", turn.Results)
			}
			return json.RawMessage(`{"answer":"10시 30분"}`), nil
		}
	})
	agent, err := aloop.New(inbox, "Manage my mail", time.UTC, aloop.PromptTriage(worker), worker, Tools(MailSources{Google: g}, nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.SendChat("search", "2023년에 Maya가 보낸 출장 일정에서 부산행 열차는 몇 시에 출발해?", ""); err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer, err := inbox.ChatMessage("answer:user:search")
	if err != nil || answer.Text != "10시 30분" {
		t.Fatalf("answer: %+v, %v", answer, err)
	}
	if s, err := inbox.Status(); err != nil || s.Received != 0 {
		t.Fatalf("lookup published signals: %+v, %v", s, err)
	}
	if cursor, err := inbox.Cursor("gmail:me@example.org"); err != nil || cursor != "" {
		t.Fatalf("lookup moved cursor: %q, %v", cursor, err)
	}
}

func TestGmailInboxPages(t *testing.T) {
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == gmailMessages {
			if q.Get("labelIds") != "INBOX" || q.Has("q") {
				t.Fatalf("unexpected inbox filter: %v", q)
			}
			switch q.Get("pageToken") + "/" + q.Get("maxResults") {
			case "/10":
				fmt.Fprint(w, `{"messages":[{"id":"gone"},{"id":"moved"},{"id":"a"}],"nextPageToken":"more"}`)
			case "more/9":
				fmt.Fprint(w, `{"messages":[{"id":"b"},{"id":"c"},{"id":"d"},{"id":"e"},{"id":"f"},{"id":"g"},{"id":"h"},{"id":"i"},{"id":"j"}],"nextPageToken":"older"}`)
			case "older/10":
				fmt.Fprint(w, `{"messages":[{"id":"k"}]}`)
			default:
				t.Fatalf("unexpected page: %v", q)
			}
			return
		}
		if q.Get("format") != "metadata" {
			t.Fatal("inbox listing requested a body")
		}
		switch r.URL.Path {
		case gmailMessages + "/gone":
			w.WriteHeader(http.StatusNotFound)
		case gmailMessages + "/moved":
			fmt.Fprint(w, `{"labelIds":["SENT"]}`)
		default:
			fmt.Fprint(w, `{"labelIds":["INBOX","UNREAD"],"snippet":"Details","payload":{"headers":[{"name":"from","value":"Maya"},{"name":"Subject","value":"Agenda"},{"name":"Date","value":"Thu, 17 Dec 2026 11:00:00 +0900"}]}}`)
		}
	})
	list := func(args map[string]string, ids string) string {
		t.Helper()
		data, err := g.listGmail(t.Context(), aloop.Call{Args: args})
		var page struct {
			Messages             []gmailPreview
			Query, NextPageToken string
		}
		if err != nil || json.Unmarshal([]byte(data), &page) != nil || len(page.Messages) != len(ids) || page.Query != "in:inbox" {
			t.Fatalf("inbox: %s, %v", data, err)
		}
		for i, msg := range page.Messages {
			if msg.ID != "gmail:me@example.org:"+string(ids[i]) || msg.From != "Maya" || msg.Subject != "Agenda" || !msg.Unread || msg.Date == "" || msg.Snippet != "Details" {
				t.Fatalf("unexpected message %d: %+v", i, msg)
			}
		}
		return page.NextPageToken
	}
	next := list(nil, "abcdefghij")
	if next != "older" || list(map[string]string{"query": "in:inbox", "page_token": next}, "k") != "" {
		t.Fatal("incorrect page token")
	}
}

func TestGmailLookupErrors(t *testing.T) {
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case gmailMessages:
			w.WriteHeader(http.StatusBadRequest)
		case gmailMessages + "/gone":
			w.WriteHeader(http.StatusNotFound)
		case gmailMessages + "/denied":
			w.WriteHeader(http.StatusForbidden)
		case gmailMessages + "/temporary":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Fatalf("unexpected request: %v", r.URL)
		}
	})
	check := func(_ string, err error) {
		t.Helper()
		var problem aloop.ToolError
		if !errors.As(err, &problem) {
			t.Fatalf("expected worker-visible error, got %v", err)
		}
	}
	read := func(id, offset string) (string, error) {
		return g.readGmailMessage(t.Context(), aloop.Call{Args: map[string]string{"id": id, "offset": offset}})
	}
	check(g.listGmail(t.Context(), aloop.Call{Args: map[string]string{"query": "bad"}}))
	check(read("gmail:other@example.org:id", "0"))
	check(read("gmail:me@example.org:../profile", "0"))
	check(read("gmail:me@example.org:id", "-1"))
	check(read("gmail:me@example.org:gone", "0"))
	check(read("gmail:me@example.org:denied", "0"))
	if _, err := read("gmail:me@example.org:temporary", "0"); !errors.Is(err, googleStatus(503)) {
		t.Fatalf("expected retryable error, got %v", err)
	}
	g.current.Store(nil)
	check(g.listGmail(t.Context(), aloop.Call{}))
	check(read("gmail:me@example.org:id", "0"))
}

func TestReadLongGmail(t *testing.T) {
	prefix := strings.Repeat("a", mailBodyLimit-1)
	raw := "Subject: Meeting\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + prefix + "서울역"
	g := testGoogle(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != gmailMessages+"/long" || r.URL.Query().Get("format") != "raw" {
			t.Fatalf("unexpected request: %v", r.URL)
		}
		fmt.Fprintf(w, `{"raw":%q}`, base64.URLEncoding.EncodeToString([]byte(raw)))
	})
	entry := aloop.Entry{ID: "gmail:me@example.org:long", Source: "email", Ref: "long"}
	mail := MailSources{Google: g}
	first, err := mail.read(t.Context(), aloop.Call{Entry: entry})
	if err != nil || !strings.Contains(first, prefix+"\n[Message continues.") || !strings.HasSuffix(first, entry.ID+" and offset 16383.]") {
		t.Fatalf("expected continuation before first Korean character, got %d bytes, %v", len(first), err)
	}
	last, err := g.readGmailMessage(t.Context(), aloop.Call{Args: map[string]string{"id": entry.ID, "offset": "16383"}})
	if err != nil || !strings.HasSuffix(last, "\n\n서울역") {
		t.Fatalf("unexpected continuation: %q, %v", last, err)
	}
}
