package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// MergedPRs reads GitHub pull requests for the private dashboard.
type MergedPRs struct {
	repos  []string
	token  string
	client *http.Client

	// A single reader extends the cached histories as older periods are requested.
	reader  chan struct{}
	asOf    time.Time
	history map[string]*mergeHistory
}

var githubRepo = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_.-]{1,100}$`)

// NewMergedPRs requires one to five owner/repository names and a dedicated
// fine-grained GitHub token with read access to pull requests.
func NewMergedPRs(repos []string, token string, transport http.RoundTripper) (*MergedPRs, error) {
	if len(repos) == 0 || len(repos) > 5 || transport == nil {
		return nil, errors.New("merged PRs require 1 to 5 repositories and an HTTP transport")
	}
	if !strings.HasPrefix(token, "github_pat_") || len(token) == len("github_pat_") || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("merged PRs require a fine-grained GitHub personal access token")
	}
	seen := make(map[string]bool)
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if !githubRepo.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") || seen[key] {
			return nil, errors.New("merged PRs require distinct owner/repository names")
		}
		seen[key] = true
	}
	client := &http.Client{
		Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &MergedPRs{repos: append([]string(nil), repos...), token: token, client: client, reader: make(chan struct{}, 1)}, nil
}

type mergedPR struct {
	Repo                string
	Number              int
	Title               string
	Author              struct{ Login string }
	MergedAt, UpdatedAt time.Time
}

type mergeHistory struct {
	prs          map[int]mergedPR
	pages        int
	total        int
	cursor       *string
	oldestUpdate time.Time
	warning      string
}

const mergedQuery = `query($owner: String!, $name: String!, $after: String, $continuation: Boolean!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    pullRequests(first: 100, after: $after, states: [MERGED], orderBy: {field: UPDATED_AT, direction: DESC}) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes { number title author { login } mergedAt updatedAt }
    }
    latest: pullRequests(first: 1, states: [MERGED], orderBy: {field: UPDATED_AT, direction: DESC}) @include(if: $continuation) {
      nodes { number updatedAt }
    }
  }
}`

type mergePage struct {
	TotalCount int
	Nodes      []mergedPR
	PageInfo   *struct {
		HasNextPage bool
		EndCursor   string
	}
}

const (
	mergeUnavailable = "GitHub did not return the pull requests. Check access or try again later."
	mergeRateLimit   = "GitHub rate limit reached. Try again after the limit resets."
	mergeIncomplete  = "GitHub returned incomplete data. Try again later."
)

func (m *MergedPRs) fetch(ctx context.Context, repo string, h *mergeHistory) (*mergePage, string) {
	status := 0
	fail := func(reason, warning string) (*mergePage, string) {
		if ctx.Err() != context.Canceled {
			slog.Warn("Could not read GitHub pull requests", "repo", repo, "status", status, "reason", reason)
		}
		return nil, warning
	}
	owner, name, _ := strings.Cut(repo, "/")
	body, _ := json.Marshal(map[string]any{
		"query":     mergedQuery,
		"variables": map[string]any{"owner": owner, "name": name, "after": h.cursor, "continuation": h.cursor != nil},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.github.com/graphql", bytes.NewReader(body))
	if err != nil {
		return fail("request", mergeUnavailable)
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return fail("transport", mergeUnavailable)
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status == http.StatusTooManyRequests || (status == http.StatusForbidden &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")) {
		return fail("rate_limit", mergeRateLimit)
	}
	var result struct {
		Message string
		Data    struct {
			Repository struct {
				NameWithOwner string
				PullRequests  *mergePage
				Latest        struct{ Nodes []mergedPR }
			}
		}
		Errors []struct{ Type, Message string }
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || json.Unmarshal(data, &result) != nil {
		return fail("response", mergeUnavailable)
	}
	if strings.Contains(strings.ToLower(result.Message), "rate limit") {
		return fail("rate_limit", mergeRateLimit)
	}
	if status != http.StatusOK {
		return fail("http", mergeUnavailable)
	}
	for _, e := range result.Errors {
		if e.Type == "RATE_LIMITED" || strings.Contains(strings.ToLower(e.Message), "rate limit") {
			return fail("rate_limit", mergeRateLimit)
		}
	}
	if len(result.Errors) > 0 {
		return fail("graphql", mergeUnavailable)
	}
	got := result.Data.Repository
	page := got.PullRequests
	if !strings.EqualFold(got.NameWithOwner, repo) || page == nil {
		return fail("repository", mergeUnavailable)
	}
	if page.PageInfo == nil || page.Nodes == nil || len(page.Nodes) > 100 {
		return fail("page", mergeIncomplete)
	}
	// A comment can move an unread PR ahead of the cursor without changing
	// totalCount. Check the newest update in the same request as each continuation.
	if h.cursor != nil {
		if len(got.Latest.Nodes) != 1 {
			return fail("latest", mergeIncomplete)
		}
		latest := got.Latest.Nodes[0]
		if cached, ok := h.prs[latest.Number]; !ok || !cached.UpdatedAt.Equal(latest.UpdatedAt) || page.TotalCount != h.total {
			return fail("history_changed", mergeIncomplete)
		}
	}
	return page, ""
}

func (h *mergeHistory) next(repo string, page *mergePage) {
	h.total = page.TotalCount
	h.pages++
	for _, pr := range page.Nodes {
		if pr.Number <= 0 || pr.MergedAt.IsZero() || pr.UpdatedAt.Before(pr.MergedAt) || pr.Title == "" {
			h.warning = mergeIncomplete
			continue
		}
		if _, duplicate := h.prs[pr.Number]; duplicate || (!h.oldestUpdate.IsZero() && pr.UpdatedAt.After(h.oldestUpdate)) {
			h.warning = mergeIncomplete
		}
		pr.Repo = repo
		h.prs[pr.Number] = pr
		h.oldestUpdate = pr.UpdatedAt
	}
	info := page.PageInfo
	if !info.HasNextPage {
		h.cursor = nil
		if len(h.prs) != h.total {
			h.warning = mergeIncomplete
		}
	} else if len(page.Nodes) == 0 || info.EndCursor == "" || (h.cursor != nil && *h.cursor == info.EndCursor) {
		h.warning = mergeIncomplete
	} else {
		h.cursor = &info.EndCursor
	}
}

// Update order gives a safe stopping point because a merge updates the PR.
// Later edits can move old merges forward, so only mergedAt determines membership.
func (h *mergeHistory) needsPage(start time.Time) bool {
	return h.pages == 0 || h.cursor != nil && !h.oldestUpdate.Before(start)
}

func (m *MergedPRs) load(ctx context.Context, repo string, start time.Time) ([]mergedPR, []string, time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case m.reader <- struct{}{}:
		defer func() { <-m.reader }()
	case <-ctx.Done():
		return nil, []string{mergeUnavailable}, time.Now()
	}
	if time.Since(m.asOf) >= 3*time.Minute {
		m.asOf = time.Now()
		m.history = make(map[string]*mergeHistory)
		for _, name := range m.repos {
			m.history[name] = &mergeHistory{prs: make(map[int]mergedPR)}
		}
	}

	// Take one page per repository per round so a busy one can't starve the rest.
readPages:
	for more := true; more && ctx.Err() == nil; {
		more = false
		for _, name := range m.repos {
			h := m.history[name]
			if repo != "" && repo != name || !h.needsPage(start) || h.warning != "" || h.pages >= 12 {
				continue
			}
			page, warning := m.fetch(ctx, name, h)
			if ctx.Err() != nil {
				break readPages
			}
			if warning == mergeRateLimit {
				for _, other := range m.history {
					if other.warning == "" {
						other.warning = warning
					}
				}
				break readPages
			}
			if warning != "" {
				h.warning = warning
				continue
			}
			h.next(name, page)
			more = true
		}
	}
	var prs []mergedPR
	var warnings []string
	for _, name := range m.repos {
		if repo != "" && repo != name {
			continue
		}
		h := m.history[name]
		if h.needsPage(start) || h.warning == mergeIncomplete {
			warning := h.warning
			if warning == "" && ctx.Err() != nil {
				warning = "GitHub took too long to respond. Refresh to continue."
			} else if warning == "" {
				warning = "Reached the history limit. Older merges may be missing."
			}
			warnings = append(warnings, name+" · "+warning)
		}
		for _, pr := range h.prs {
			if !pr.MergedAt.Before(start) {
				prs = append(prs, pr)
			}
		}
	}
	return prs, warnings, m.asOf
}
