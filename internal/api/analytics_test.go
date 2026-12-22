package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

// step is one move in a PR's life, made after waiting.
type step struct {
	wait   time.Duration
	action string
}

var linkN int

// lifecycle adds a PR at the given time and runs steps on it, ticking the
// clock before each one.
func (e *env) lifecycle(at time.Time, body map[string]any, steps ...step) *store.PR {
	e.t.Helper()
	linkN++
	if body == nil {
		body = map[string]any{}
	}
	body["link"] = fmt.Sprintf("https://github.com/acme/api/pull/%d", linkN)
	e.now = at
	pr := e.add(body)
	for _, s := range steps {
		e.tick(s.wait)
		e.move(pr.ID, s.action, 200)
	}
	return pr
}

func (e *env) analytics(query string) *store.Analytics {
	e.t.Helper()
	var a store.Analytics
	if code := e.do("GET", "/api/analytics"+query, nil, &a); code != 200 {
		e.t.Fatalf("analytics%s: status %d", query, code)
	}
	return &a
}

// localMidnight is local midnight n days after t's local day, as the
// analytics window computes it.
func localMidnight(t time.Time, n int) time.Time {
	l := t.Local()
	y, m, d := l.Date()
	return time.Date(y, m, d+n, 0, 0, 0, 0, l.Location())
}

func eq(p *int64, want int64) bool { return p != nil && *p == want }

func findPR(a *store.Analytics, id int64) *store.ClosedPR {
	for _, p := range a.PRs {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func TestAnalyticsLifecycleNumbers(t *testing.T) {
	e := newEnv(t)
	now := e.now
	start := now.Add(-24 * time.Hour)
	pr := e.lifecycle(start, nil,
		step{time.Hour, "pick"},           // wait 1h, review starts
		step{2 * time.Hour, "comment"},    // review 2h
		step{3 * time.Hour, "resume"},     // author 3h
		step{30 * time.Minute, "comment"}, // review +30m
		step{15 * time.Minute, "done"},    // author +15m
	)
	e.now = now
	a := e.analytics("?range=7d")
	p := findPR(a, pr.ID)
	if p == nil {
		t.Fatalf("PR missing: %+v", a.PRs)
	}
	if !eq(p.WaitSeconds, 3600) || p.ReviewSeconds != 9000 || p.AuthorSeconds != 11700 || p.Rounds != 2 ||
		p.TurnaroundSeconds != 3600+9000+11700 {
		t.Fatalf("numbers: wait %v review %d author %d rounds %d turnaround %d",
			p.WaitSeconds, p.ReviewSeconds, p.AuthorSeconds, p.Rounds, p.TurnaroundSeconds)
	}
	var types []string
	for _, s := range p.Timeline {
		types = append(types, s.Type)
	}
	if got := strings.Join(types, ","); got != "added,picked,commented,resumed,commented,done" {
		t.Fatalf("timeline: %s", got)
	}
	if p.Timeline[0].At != ts(start) || p.PickedAt == nil || *p.PickedAt != ts(start.Add(time.Hour)) {
		t.Fatalf("timeline start %s picked %v", p.Timeline[0].At, p.PickedAt)
	}
	if a.Reviewed != 1 || !eq(a.MedianAuthorSeconds, 11700) || !eq(a.MedianReviewSeconds, 9000) {
		t.Fatalf("totals: %+v", a)
	}
}

func TestAnalyticsReopenedUsesLastLifecycle(t *testing.T) {
	e := newEnv(t)
	now := e.now
	pr := e.lifecycle(now.Add(-48*time.Hour), nil,
		step{5 * time.Hour, "pick"},
		step{time.Hour, "comment"},
		step{time.Hour, "done"},
		step{10 * time.Hour, "reopen"},
		step{time.Hour, "pick"},
		step{2 * time.Hour, "done"},
	)
	reopenedAt := now.Add(-48*time.Hour + 17*time.Hour)
	e.now = now
	p := findPR(e.analytics("?range=7d"), pr.ID)
	if p == nil || !eq(p.WaitSeconds, 3600) || p.Rounds != 1 || p.ReviewSeconds != 7200 || p.AuthorSeconds != 0 ||
		p.TurnaroundSeconds != 3*3600 {
		t.Fatalf("reopened PR: %+v", p)
	}
	if p.Timeline[0].Type != "reopened" || p.Timeline[0].At != ts(reopenedAt) || len(p.Timeline) != 3 {
		t.Fatalf("timeline: %+v", p.Timeline)
	}
	if *p.PickedAt != ts(reopenedAt.Add(time.Hour)) {
		t.Fatalf("picked_at should be this lifecycle's pick: %s", *p.PickedAt)
	}
}

func TestAnalyticsDroppedFromQueue(t *testing.T) {
	e := newEnv(t)
	now := e.now
	pr := e.lifecycle(now.Add(-3*time.Hour), nil, step{time.Hour, "drop"})
	e.now = now
	a := e.analytics("?range=7d")
	p := findPR(a, pr.ID)
	if p == nil || p.Status != "dropped" || p.WaitSeconds != nil || p.PickedAt != nil || p.Rounds != 0 || p.TurnaroundSeconds != 3600 {
		t.Fatalf("dropped PR: %+v", p)
	}
	if a.Dropped != 1 || a.Reviewed != 0 || a.MedianWaitSeconds != nil || a.MedianTurnaroundSeconds != nil {
		t.Fatalf("dropped totals: %+v", a)
	}
	for _, b := range a.Buckets {
		if b.Count != 0 {
			t.Fatalf("dropped PR counted in a bucket: %+v", a.Buckets)
		}
	}
}

func TestAnalyticsMedians(t *testing.T) {
	e := newEnv(t)
	now := e.now
	day := now.Add(-24 * time.Hour)
	for i, w := range []time.Duration{time.Hour, 2 * time.Hour, 10 * time.Hour} {
		e.lifecycle(day.Add(time.Duration(i)*time.Minute), map[string]any{"priority": 1},
			step{w, "pick"}, step{w / 2, "done"})
	}
	e.now = now
	a := e.analytics("?range=7d")
	// waits 1h, 2h, 10h -> 2h; reviews 30m, 1h, 5h -> 1h; author all 0.
	if !eq(a.MedianWaitSeconds, 7200) || !eq(a.MedianReviewSeconds, 3600) || !eq(a.MedianAuthorSeconds, 0) ||
		!eq(a.MedianTurnaroundSeconds, 3*3600) {
		t.Fatalf("odd medians: wait %v review %v author %v turnaround %v",
			a.MedianWaitSeconds, a.MedianReviewSeconds, a.MedianAuthorSeconds, a.MedianTurnaroundSeconds)
	}
	e.lifecycle(day.Add(time.Hour), map[string]any{"priority": 1}, step{4 * time.Hour, "pick"}, step{2 * time.Hour, "done"})
	e.now = now
	a = e.analytics("?range=7d")
	// waits 1h, 2h, 4h, 10h -> 3h.
	if !eq(a.MedianWaitSeconds, 3*3600) {
		t.Fatalf("even median wait: %v", a.MedianWaitSeconds)
	}
	if len(a.ByPriority) != 4 || a.ByPriority[1].Count != 4 || !eq(a.ByPriority[1].MedianWaitSeconds, 3*3600) ||
		a.ByPriority[0].Count != 0 || a.ByPriority[0].MedianWaitSeconds != nil {
		t.Fatalf("by_priority: %+v", a.ByPriority)
	}
}

func TestAnalyticsRangeWindow(t *testing.T) {
	e := newEnv(t)
	now := e.now
	from := localMidnight(now, -6)
	quick := []step{{time.Hour, "pick"}, {time.Hour, "done"}}
	slow := []step{{5 * time.Hour, "pick"}, {time.Hour, "done"}}
	in := e.lifecycle(from.Add(-2*time.Hour+time.Minute), nil, quick...) // closed 1m after from
	e.lifecycle(from.Add(-2*time.Hour-time.Minute), nil, quick...)       // closed 1m before: previous period
	e.lifecycle(from.Add(-6*time.Hour-time.Minute), nil, slow...)        // previous period too
	e.lifecycle(from.Add(-7*24*time.Hour-3*time.Hour), nil, quick...)    // before the previous period
	e.now = now
	a := e.analytics("?range=7d")
	if a.From != ts(from) || a.To != ts(now) || a.Days != 7 || a.Range != "7d" {
		t.Fatalf("window: %s..%s days %d", a.From, a.To, a.Days)
	}
	if a.Reviewed != 1 || len(a.PRs) != 1 || a.PRs[0].ID != in.ID {
		t.Fatalf("in window: %d %+v", a.Reviewed, a.PRs)
	}
	// previous waits: 1h and 5h -> 3h.
	if a.ReviewedPrev != 2 || !eq(a.MedianWaitPrevSeconds, 3*3600) {
		t.Fatalf("previous period: %d %v", a.ReviewedPrev, a.MedianWaitPrevSeconds)
	}
	if a = e.analytics(""); a.Range != "30d" || a.Days != 30 || a.Reviewed != 4 {
		t.Fatalf("default range: %s %d reviewed %d", a.Range, a.Days, a.Reviewed)
	}
}

func TestAnalyticsProjectFilter(t *testing.T) {
	e := newEnv(t)
	now := e.now
	quick := []step{{time.Hour, "pick"}, {time.Hour, "done"}}
	e.lifecycle(now.Add(-10*time.Hour), map[string]any{"project": "Alpha", "requester": "lena"}, quick...)
	e.lifecycle(now.Add(-9*time.Hour), map[string]any{"project": "alpha", "requester": "omar"},
		step{time.Hour, "pick"}, step{time.Hour, "comment"}, step{time.Hour, "resume"}, step{time.Hour, "done"})
	e.lifecycle(now.Add(-8*time.Hour), map[string]any{"project": "beta", "requester": "lena"}, quick...)
	e.lifecycle(now.Add(-7*time.Hour), map[string]any{"requester": "lena"}, quick...)
	e.lifecycle(now.Add(-6*time.Hour), map[string]any{"project": "alpha"}, step{time.Hour, "drop"})
	e.now = now

	a := e.analytics("?range=7d")
	if a.Reviewed != 4 || a.Dropped != 1 {
		t.Fatalf("all: %+v", a)
	}
	if len(a.ByProject) != 3 || a.ByProject[0].Project != "Alpha" || a.ByProject[0].Count != 2 ||
		a.ByProject[1].Project != "" || a.ByProject[2].Project != "beta" {
		t.Fatalf("by_project: %+v", a.ByProject)
	}
	if len(a.ByRequester) != 2 || a.ByRequester[0].Requester != "lena" || a.ByRequester[0].Count != 3 ||
		a.ByRequester[1].AvgRounds != 2 {
		t.Fatalf("by_requester: %+v", a.ByRequester)
	}

	a = e.analytics("?range=7d&project=ALPHA")
	if a.Project != "ALPHA" || a.Reviewed != 2 || a.Dropped != 1 || len(a.PRs) != 3 || len(a.ByProject) != 1 {
		t.Fatalf("alpha: %+v", a)
	}
	// projects ignores the filter: both projects, most reviewed first, no "".
	// reviewed_all ignores the filter and, unlike projects, counts the PR with no project.
	if a.ReviewedAll != 4 {
		t.Fatalf("reviewed_all: %d", a.ReviewedAll)
	}
	if len(a.Projects) != 2 || a.Projects[0] != (store.ProjectReviewed{Project: "Alpha", Reviewed: 2}) ||
		a.Projects[1] != (store.ProjectReviewed{Project: "beta", Reviewed: 1}) {
		t.Fatalf("projects: %+v", a.Projects)
	}
	if a = e.analytics("?project=nope"); a.Reviewed != 0 || len(a.PRs) != 0 || len(a.Projects) != 2 {
		t.Fatalf("unknown project: %+v", a)
	}
}

func TestAnalyticsBuckets(t *testing.T) {
	e := newEnv(t)
	now := e.now
	quick := []step{{time.Minute, "pick"}, {time.Minute, "done"}}
	e.lifecycle(localMidnight(now, 0).Add(time.Second), nil, quick...)
	e.lifecycle(localMidnight(now, -6).Add(time.Hour), nil, quick...)  // first day of this week's bucket
	e.lifecycle(localMidnight(now, -7).Add(time.Hour), nil, quick...)  // last day of the previous one
	e.lifecycle(localMidnight(now, -89).Add(time.Hour), nil, quick...) // oldest day of 90d
	e.now = now

	a := e.analytics("?range=7d")
	if a.Bucket != "day" || len(a.Buckets) != 7 || a.Buckets[0].Start != a.From ||
		a.Buckets[6].Start != ts(localMidnight(now, 0)) || a.Buckets[6].Count != 1 || a.Buckets[0].Count != 1 {
		t.Fatalf("7d buckets: %+v", a.Buckets)
	}
	if a = e.analytics("?range=30d"); len(a.Buckets) != 30 || a.Bucket != "day" {
		t.Fatalf("30d buckets: %d %s", len(a.Buckets), a.Bucket)
	}

	a = e.analytics("?range=90d")
	// 90 days = 12 full weeks counted back from today plus a 6-day stub.
	if a.Bucket != "week" || len(a.Buckets) != 13 || a.Buckets[0].Start != ts(localMidnight(now, -89)) ||
		a.Buckets[1].Start != ts(localMidnight(now, -83)) || a.Buckets[12].Start != ts(localMidnight(now, -6)) {
		t.Fatalf("90d buckets: %+v", a.Buckets)
	}
	if a.Buckets[12].Count != 2 || a.Buckets[11].Count != 1 || a.Buckets[0].Count != 1 || a.Reviewed != 4 {
		t.Fatalf("90d counts: %+v", a.Buckets)
	}
}

func TestAnalyticsBadRangeAndPage(t *testing.T) {
	e := newEnv(t)
	for _, r := range []string{"14d", "7", "abc"} {
		var out map[string]string
		if code := e.do("GET", "/api/analytics?range="+r, nil, &out); code != 400 || out["error"] == "" {
			t.Fatalf("range %s: %d %v", r, code, out)
		}
	}
	resp, err := http.Get(e.srv.URL + "/analytics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" || !strings.Contains(string(body), "analytics") {
		t.Fatalf("page: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	a := e.analytics("?range=90d")
	if a.PRs == nil || a.ByProject == nil || a.ByRequester == nil || a.Projects == nil || len(a.ByPriority) != 4 {
		t.Fatalf("empty lists must be []: %+v", a)
	}
}

func TestAnalyticsMedianPR(t *testing.T) {
	e := newEnv(t)
	now := e.now
	day := now.Add(-24 * time.Hour)
	// Turnarounds 2h, 7h and 20h; the middle one has every phase.
	e.lifecycle(day, nil, step{time.Hour, "pick"}, step{time.Hour, "done"})
	mid := e.lifecycle(day.Add(time.Minute), map[string]any{"title": "middle"},
		step{2 * time.Hour, "pick"}, step{time.Hour, "comment"}, step{3 * time.Hour, "resume"}, step{time.Hour, "done"})
	e.lifecycle(day.Add(2*time.Minute), nil, step{18 * time.Hour, "pick"}, step{2 * time.Hour, "done"})
	e.now = now

	a := e.analytics("?range=7d")
	m := a.MedianPR
	if m == nil || m.ID != mid.ID || m.Title != "middle" {
		t.Fatalf("median_pr: %+v", m)
	}
	if m.WaitSeconds != 7200 || m.ReviewSeconds != 7200 || m.AuthorSeconds != 10800 || m.TurnaroundSeconds != 7*3600 {
		t.Fatalf("median_pr phases: %+v", m)
	}
	if m.WaitSeconds+m.ReviewSeconds+m.AuthorSeconds != m.TurnaroundSeconds || !eq(a.MedianTurnaroundSeconds, m.TurnaroundSeconds) {
		t.Fatalf("phases do not add up: %+v vs median %v", m, a.MedianTurnaroundSeconds)
	}
	if a = e.analytics("?range=7d&project=nope"); a.MedianPR != nil {
		t.Fatalf("median_pr with no reviews: %+v", a.MedianPR)
	}
}

// TestAnalyticsRequeued: time back in the queue counts as waiting, so wait,
// review and author time still add up, and a pick that was put back without
// a comment is not a review round.
func TestAnalyticsRequeued(t *testing.T) {
	cases := []struct {
		name                 string
		steps                []step
		wait, review, author int64
		rounds               int
	}{
		{"from reviewing", []step{
			{time.Hour, "pick"}, {10 * time.Minute, "requeue"}, {2 * time.Hour, "pick"}, {30 * time.Minute, "done"},
		}, 3 * 3600, 40 * 60, 0, 1},
		{"from waiting on author", []step{
			{time.Hour, "pick"}, {10 * time.Minute, "comment"}, {time.Hour, "requeue"}, {time.Hour, "pick"}, {30 * time.Minute, "done"},
		}, 2 * 3600, 40 * 60, 3600, 2},
		{"then dropped", []step{
			{time.Hour, "pick"}, {10 * time.Minute, "requeue"}, {time.Hour, "drop"},
		}, 2 * 3600, 10 * 60, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			now := e.now
			pr := e.lifecycle(now.Add(-24*time.Hour), nil, c.steps...)
			e.now = now
			p := findPR(e.analytics("?range=7d"), pr.ID)
			if p == nil || !eq(p.WaitSeconds, c.wait) || p.ReviewSeconds != c.review || p.AuthorSeconds != c.author || p.Rounds != c.rounds {
				t.Fatalf("got %+v", p)
			}
			if sum := c.wait + c.review + c.author; p.TurnaroundSeconds != sum {
				t.Fatalf("turnaround %d, phases add up to %d", p.TurnaroundSeconds, sum)
			}
			if len(p.Timeline) != len(c.steps)+1 {
				t.Fatalf("timeline: %+v", p.Timeline)
			}
		})
	}
}
