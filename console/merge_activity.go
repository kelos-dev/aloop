package console

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type mergeView struct {
	Weekly                                      bool
	DailyURL, WeeklyURL, Earlier, Later, Latest string
	URL, Range, Zone                            string
	Filters                                     []repoFilter
	Warnings                                    []string
	AsOf                                        time.Time
	Total, Authors                              int
	Bars, Groups                                []mergePeriod
	Page, Pages                                 int
	Prev, Next                                  string
}

type repoFilter struct {
	Label, URL string
	Selected   bool
}

type mergePeriod struct {
	ID, Label, Tick, URL string
	Count, Height        int
	PRs                  []mergedPR
}

func mergeURL(weekly bool, back int, repo string, page int) string {
	q := url.Values{}
	if weekly {
		q.Set("period", "week")
	}
	if back > 0 {
		q.Set("back", strconv.Itoa(back))
	}
	if repo != "" {
		q.Set("repo", repo)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	return (&url.URL{Path: "/merged-prs", RawQuery: q.Encode()}).String()
}

// Use date-only values for calendar arithmetic. Local days can be shorter or
// longer than 24 hours and some time zones even skip midnight.
func mergeDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func dateRange(start, end time.Time) string {
	if start.Equal(end) {
		return start.Format("Jan 2, 2006")
	}
	format := "Jan 2"
	if start.Year() != end.Year() {
		format = "Jan 2, 2006"
	}
	return start.Format(format) + " – " + end.Format("Jan 2, 2006")
}

func (m *MergedPRs) view(ctx context.Context, query url.Values, now time.Time) mergeView {
	weekly := query.Get("period") == "week"
	v := mergeView{Weekly: weekly, Zone: now.Location().String()}
	repo := query.Get("repo")
	if !slices.Contains(m.repos, repo) {
		repo = ""
	}
	today := mergeDate(now)
	end := today
	days, windows := 1, 14
	if weekly {
		days, windows = 7, 2
		end = today.AddDate(0, 0, (7-int(today.Weekday()))%7)
	}
	back, err := strconv.Atoi(query.Get("back"))
	if err != nil || back < 0 || back >= windows {
		back = 0
	}
	v.DailyURL = mergeURL(false, back*days, repo, 1)
	v.WeeklyURL = mergeURL(true, back*days/7, repo, 1)
	if back+1 < windows {
		v.Earlier = mergeURL(weekly, back+1, repo, 1)
	}
	if back > 0 {
		v.Later = mergeURL(weekly, back-1, repo, 1)
		v.Latest = mergeURL(weekly, 0, repo, 1)
	}
	v.Filters = append(v.Filters, repoFilter{"All repositories", mergeURL(weekly, back, "", 1), repo == ""})
	for _, name := range m.repos {
		v.Filters = append(v.Filters, repoFilter{name, mergeURL(weekly, back, name, 1), repo == name})
	}
	end = end.AddDate(0, 0, -back*7*days)
	start := end.AddDate(0, 0, 1-7*days)
	if end.After(today) {
		end = today
	}
	v.Range = dateRange(start, end)
	for i := 0; i < 7; i++ {
		date := start.AddDate(0, 0, i*days)
		p := mergePeriod{ID: date.Format(time.DateOnly), Label: date.Format("Monday, Jan 2"), Tick: date.Format("Mon")}
		if weekly {
			last := date.AddDate(0, 0, 6)
			if last.After(end) {
				last = end
			}
			p.Label, p.Tick = dateRange(date, last), date.Format("Jan 2")
		}
		v.Bars = append(v.Bars, p)
	}

	// Include the full first local date at every UTC offset.
	prs, warnings, asOf := m.load(ctx, repo, start.AddDate(0, 0, -1))
	v.Warnings, v.AsOf = warnings, asOf.In(now.Location())
	authors := map[string]bool{}
	for _, pr := range prs {
		pr.MergedAt = pr.MergedAt.In(now.Location())
		date := mergeDate(pr.MergedAt)
		if date.Before(start) || date.After(end) || pr.MergedAt.After(now) {
			continue
		}
		i := int(date.Sub(start)/(24*time.Hour)) / days
		p := &v.Bars[i]
		p.PRs = append(p.PRs, pr)
		p.Count++
		v.Total++
		if pr.Author.Login != "" {
			authors[strings.ToLower(pr.Author.Login)] = true
		}
	}
	v.Authors = len(authors)
	page, _ := strconv.Atoi(query.Get("page"))
	v.paginate(page, back, repo)
	return v
}

func (v *mergeView) paginate(page, back int, repo string) {
	const size = 30
	v.Pages = max(1, (v.Total+size-1)/size)
	v.Page = max(1, min(page, v.Pages))
	v.URL = mergeURL(v.Weekly, back, repo, v.Page)
	if v.Page > 1 {
		v.Prev = mergeURL(v.Weekly, back, repo, v.Page-1) + "#results"
	}
	if v.Page < v.Pages {
		v.Next = mergeURL(v.Weekly, back, repo, v.Page+1) + "#results"
	}
	peak := 1
	for _, p := range v.Bars {
		peak = max(peak, p.Count)
	}
	offset, first := 0, (v.Page-1)*size
	for i := len(v.Bars) - 1; i >= 0; i-- {
		p := &v.Bars[i]
		if p.Count == 0 {
			continue
		}
		p.Height = max(3, p.Count*80/peak)
		p.URL = mergeURL(v.Weekly, back, repo, offset/size+1) + "#" + p.ID
		from, to := max(0, first-offset), min(p.Count, first+size-offset)
		if from < to {
			slices.SortFunc(p.PRs, func(a, b mergedPR) int {
				return cmp.Or(b.MergedAt.Compare(a.MergedAt), strings.Compare(a.Repo, b.Repo), cmp.Compare(b.Number, a.Number))
			})
			p.PRs = p.PRs[from:to]
			v.Groups = append(v.Groups, *p)
		}
		offset += p.Count
	}
}
