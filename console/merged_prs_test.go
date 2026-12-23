package console

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/aloop"
)

type githubTransport func(*http.Request) *http.Response

func (f githubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

const fixturePAT = "github_pat_fixture"

func mergeFixture(t *testing.T, repos []string, respond func(repo, after string) string) *MergedPRs {
	t.Helper()
	m, err := NewMergedPRs(repos, fixturePAT, githubTransport(func(r *http.Request) *http.Response {
		if r.Method != "POST" || r.URL.String() != "https://api.github.com/graphql" || r.Header.Get("Authorization") != "Bearer "+fixturePAT {
			t.Fatal("unexpected GitHub request")
		}
		var input struct {
			Query     string
			Variables struct {
				Owner, Name, After string
				Continuation       bool
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || !strings.HasPrefix(input.Query, "query(") ||
			!strings.Contains(input.Query, "states: [MERGED]") || !strings.Contains(input.Query, "mergedAt") || !strings.Contains(input.Query, "UPDATED_AT") {
			t.Fatal("expected a read-only query for merged pull requests")
		}
		v := input.Variables
		if v.Continuation != (v.After != "") || !strings.Contains(input.Query, "latest: pullRequests") {
			t.Fatal("missing history check on continuation")
		}
		body := respond(v.Owner+"/"+v.Name, v.After)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
	}))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func githubPage(repo string, total int, cursor string, nodes ...string) string {
	return githubHistory(repo, total, cursor, "", nodes...)
}

func githubHistory(repo string, total int, cursor, latest string, nodes ...string) string {
	return fmt.Sprintf(`{"data":{"repository":{"nameWithOwner":%q,"latest":{"nodes":[%s]},"pullRequests":{"totalCount":%d,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":%q}}}}}`,
		repo, latest, total, strings.Join(nodes, ","), cursor != "", cursor)
}

func githubPR(number int, stamp string) string {
	return fmt.Sprintf(`{"number":%d,"title":"Fix <layout>","author":{"login":"alice"},"mergedAt":%q,"updatedAt":%q}`, number, stamp, stamp)
}

func TestMergedPRsConfiguration(t *testing.T) {
	for _, repos := range [][]string{nil, {""}, {"one/two/three"}, {"acme/.."}, {"org/repo", "ORG/Repo"}, {"a/b", "a/c", "a/d", "a/e", "a/f", "a/g"}} {
		if _, err := NewMergedPRs(repos, fixturePAT, http.DefaultTransport); err == nil {
			t.Errorf("accepted repositories %q", repos)
		}
	}
	for _, token := range []string{"", "classic", "github_pat_", "github_pat_a\nb"} {
		if _, err := NewMergedPRs([]string{"org/repo"}, token, http.DefaultTransport); err == nil {
			t.Error("accepted invalid token")
		}
	}
}

func TestPrivateMergedPRs(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	before := testConsole(t, inbox, Config{Password: "test"})
	if w := sessionRequest(before, "GET", "/merged-prs", nil, nil, ""); w.Code != 404 {
		t.Fatal("route enabled without configuration")
	}
	calls := 0
	m := mergeFixture(t, []string{"studio/app"}, func(repo, after string) string {
		calls++
		return githubPage(repo, 1, "", githubPR(42, time.Now().UTC().Truncate(24*time.Hour).Format(time.RFC3339)))
	})
	for _, password := range []string{"", fixturePAT} {
		if _, err := New(inbox, Config{Password: password, MergedPRs: m}); err == nil {
			t.Fatal("accepted missing or shared dashboard password")
		}
	}
	h := testConsole(t, inbox, Config{Password: "test", MergedPRs: m})
	target := "/merged-prs?period=week&repo=studio%2Fapp"
	if w := sessionRequest(h, "GET", "/", nil, nil, ""); strings.Contains(w.Body.String(), "merged-prs") {
		t.Fatal("public navigation exposed merge activity")
	}
	start := sessionRequest(h, "GET", target, nil, nil, "")
	if start.Code != 303 || start.Header().Get("Location") != "/login?next="+url.QueryEscape(target) {
		t.Fatal("missing sign-in redirect")
	}
	if w := sessionRequest(h, "GET", start.Header().Get("Location"), nil, nil, ""); strings.Contains(w.Body.String(), "Fix &lt;layout") {
		t.Fatal("leaked private data")
	}
	login := sessionRequest(h, "POST", "/login", url.Values{"next": {target}, "password": {"test"}}, nil, "")
	if login.Header().Get("Location") != target {
		t.Fatal("lost selected period at login")
	}
	cookie := login.Result().Cookies()[0]
	if w := sessionRequest(h, "GET", "/inbox", nil, cookie, ""); !strings.Contains(w.Body.String(), `href="/merged-prs"`) {
		t.Fatal("missing tab")
	}
	if w := sessionRequest(h, "POST", target, nil, cookie, ""); w.Code != 405 || calls != 0 {
		t.Fatal("unexpected GitHub read or dashboard write")
	}
	w := sessionRequest(h, "GET", target, nil, cookie, "")
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || calls != 1 || strings.Contains(body, fixturePAT) || strings.Contains(body, "<layout>") {
		t.Fatal("unexpected private response")
	}
	for _, want := range []string{`href="/merged-prs" aria-current="page"`, `href="/merged-prs?period=week&amp;repo=studio%2Fapp"`, "Fix &lt;layout&gt;", "https://github.com/studio/app/pull/42", "@alice", "UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestMergeCalendar(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		monday     string
		times      []string
		localTimes []string
	}{
		{"2026-03-09", []string{"2026-03-09T04:00:00Z", "2026-03-09T03:59:59Z", "2026-03-08T07:00:00Z", "2026-03-08T06:59:59Z"}, []string{"23:59 EDT", "03:00 EDT", "01:59 EST"}},
		{"2026-11-02", []string{"2026-11-02T05:00:00Z", "2026-11-02T04:59:59Z", "2026-11-01T06:30:00Z", "2026-11-01T05:30:00Z"}, []string{"23:59 EST", "01:30 EST", "01:30 EDT"}},
	} {
		t.Run(tc.monday, func(t *testing.T) {
			now, err := time.ParseInLocation(time.DateOnly, tc.monday, zone)
			if err != nil {
				t.Fatal(err)
			}
			m := mergeFixture(t, []string{"studio/app"}, func(repo, after string) string {
				var nodes []string
				for i, stamp := range tc.times {
					nodes = append(nodes, githubPR(i+1, stamp))
				}
				return githubPage(repo, len(nodes), "", nodes...)
			})
			for _, period := range []string{"day", "week"} {
				v := m.view(t.Context(), url.Values{"period": {period}}, now)
				if len(v.Warnings) != 0 || v.Total != 4 || len(v.Groups) != 2 || v.Groups[0].ID != tc.monday || v.Bars[6].Count != 1 || v.Bars[5].Count != 3 {
					t.Fatalf("unexpected %s groups %+v", period, v.Groups)
				}
				for i, pr := range v.Groups[1].PRs {
					if got := pr.MergedAt.Format("15:04 MST"); got != tc.localTimes[i] {
						t.Errorf("merge %d at %s", i, got)
					}
				}
			}
		})
	}
}

func TestMergeHistory(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	const latest = `{"number":4,"title":"Old merge","mergedAt":"2026-01-01T01:00:00Z","updatedAt":"2027-01-02T10:00:00Z"}`
	calls := 0
	m := mergeFixture(t, []string{"studio/app", "studio/web"}, func(repo, after string) string {
		calls++
		switch {
		case repo == "studio/web":
			return githubPage(repo, 1, "", githubPR(1, "2027-01-01T01:00:00Z"))
		case after == "":
			return githubPage(repo, 4, "next", latest, githubPR(1, "2026-12-27T00:00:00Z"))
		case after == "next":
			return githubHistory(repo, 4, "older", latest, githubPR(2, "2026-12-20T00:00:00Z"))
		case after == "older":
			return githubHistory(repo, 4, "", latest, githubPR(3, "2026-12-19T00:00:00Z"))
		default:
			t.Fatalf("unexpected cursor %q", after)
			return ""
		}
	})
	v := m.view(t.Context(), nil, now)
	if calls != 3 || len(v.Warnings) != 0 || v.Total != 2 || v.Authors != 1 || v.Bars[0].Count != 1 || v.Range != "Dec 27, 2026 – Jan 2, 2027" {
		t.Fatalf("daily totals %d, calls %d, range %s", v.Total, calls, v.Range)
	}
	filtered := m.view(t.Context(), url.Values{"repo": {"studio/app"}}, now)
	if filtered.Total != 1 || calls != 3 {
		t.Fatal("filter missed the cached page")
	}
	earlier := m.view(t.Context(), url.Values{"back": {"1"}, "repo": {"studio/app"}}, now)
	if earlier.Total != 1 || calls != 4 || earlier.Latest != "/merged-prs?repo=studio%2Fapp" {
		t.Fatal("did not extend history for an earlier period")
	}
	weekly := m.view(t.Context(), url.Values{"period": {"week"}}, now)
	if weekly.Total != 4 || calls != 4 || weekly.Bars[6].ID != "2026-12-28" {
		t.Fatal("incorrect weekly cache reuse")
	}
	m.asOf = time.Now().Add(-4 * time.Minute)
	m.view(t.Context(), nil, now)
	if calls != 7 {
		t.Fatal("expired cache was reused")
	}
}

func TestMergeHistoryMovement(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	m := mergeFixture(t, []string{"studio/app"}, func(repo, after string) string {
		if after == "" {
			return githubPage(repo, 4, "next", githubPR(1, "2026-12-24T10:00:00Z"))
		}
		return githubHistory(repo, 4, "older", `{"number":2,"updatedAt":"2027-01-02T11:45:00Z"}`, githubPR(3, "2026-01-01T00:00:00Z"))
	})
	if daily := m.view(t.Context(), nil, now); len(daily.Warnings) != 0 || daily.Total != 0 {
		t.Fatal("unexpected daily result")
	}
	weekly := m.view(t.Context(), url.Values{"period": {"week"}}, now)
	if weekly.Total != 1 || len(weekly.Warnings) != 1 || !strings.Contains(weekly.Warnings[0], mergeIncomplete) {
		t.Fatal("unread PR moved ahead of the cursor without a warning")
	}
}

func TestMergeFailureDiagnostics(t *testing.T) {
	var logs strings.Builder
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	m := mergeFixture(t, []string{"org/app"}, func(repo, after string) string {
		return `{"errors":[{"message":"private details"}]}`
	})
	m.view(t.Context(), nil, time.Now())
	got := logs.String()
	if !strings.Contains(got, "repo=org/app status=200 reason=graphql") || strings.Contains(got, "private details") || strings.Contains(got, fixturePAT) {
		t.Fatal("expected sanitized GitHub diagnostics")
	}
}

func TestMergeListPagination(t *testing.T) {
	m := mergeFixture(t, []string{"studio/app"}, func(repo, after string) string {
		var nodes []string
		for i := 1; i <= 31; i++ {
			nodes = append(nodes, githubPR(i, "2026-12-20T10:00:00Z"))
		}
		return githubPage(repo, 32, "", append(nodes, githubPR(32, "2026-12-19T10:00:00Z"))...)
	})
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	first := m.view(t.Context(), nil, now)
	second := m.view(t.Context(), url.Values{"page": {"2"}}, now)
	if first.Total != 32 || len(first.Groups) != 1 || len(first.Groups[0].PRs) != 30 || first.Groups[0].PRs[29].Number != 2 || first.Next != "/merged-prs?page=2#results" || first.Bars[5].URL != "/merged-prs?page=2#2026-12-19" {
		t.Fatal("incorrect first page, totals or chart link")
	}
	if second.Total != 32 || len(second.Groups) != 2 || second.Groups[0].PRs[0].Number != 1 || second.Next != "" || second.Prev != "/merged-prs#results" {
		t.Fatal("incorrect second page")
	}
}

func TestIncompleteMergeHistory(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	pr := githubPR(1, stamp)
	for _, tc := range []struct {
		name, body, warning string
		count               int
	}{
		{"unmerged", githubPage("org/app", 2, "", pr, `{"number":2,"title":"Closed","closedAt":"2026-12-20T12:00:00Z","mergedAt":null}`), mergeIncomplete, 1},
		{"duplicate", githubPage("org/app", 2, "", pr, pr), mergeIncomplete, 1},
		{"truncated", githubPage("org/app", 3, "", pr), mergeIncomplete, 1},
		{"unexpected repository", githubPage("org/other", 1, "", pr), mergeUnavailable, 0},
		{"rate limited", `{"errors":[{"type":"RATE_LIMITED"}]}`, mergeRateLimit, 0},
		{"denied", `{"errors":[{"message":"private details"}]}`, mergeUnavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mergeFixture(t, []string{"org/app"}, func(repo, after string) string { return tc.body })
			v := m.view(t.Context(), nil, now)
			if v.Total != tc.count || len(v.Warnings) != 1 || v.Warnings[0] != "org/app · "+tc.warning {
				t.Fatalf("count %d, warnings %v", v.Total, v.Warnings)
			}
		})
	}
	calls := 0
	m := mergeFixture(t, []string{"org/app"}, func(repo, after string) string {
		calls++
		return githubHistory(repo, 2000, fmt.Sprint(calls), githubPR(1, stamp), githubPR(calls, stamp))
	})
	v := m.view(t.Context(), nil, now)
	if calls != 12 || v.Total != 12 || len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "history limit") {
		t.Fatalf("calls %d, warnings %v", calls, v.Warnings)
	}
}
