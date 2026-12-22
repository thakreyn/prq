package store

import (
	"math"
	"sort"
	"strings"
	"time"
)

// Ranges are the windows GET /api/analytics accepts, in days.
var Ranges = map[string]int{"7d": 7, "30d": 30, "90d": 90}

// Analytics is the response of GET /api/analytics: how the reviews closed in
// a window went, from the PR rows and the event log.
type Analytics struct {
	Range                   string            `json:"range"`
	Days                    int               `json:"days"`
	Bucket                  string            `json:"bucket"`
	From                    string            `json:"from"`
	To                      string            `json:"to"`
	Project                 string            `json:"project"`
	Reviewed                int               `json:"reviewed"`
	ReviewedAll             int               `json:"reviewed_all"`
	ReviewedPrev            int               `json:"reviewed_prev"`
	Dropped                 int               `json:"dropped"`
	MedianWaitSeconds       *int64            `json:"median_wait_seconds"`
	MedianWaitPrevSeconds   *int64            `json:"median_wait_prev_seconds"`
	MedianReviewSeconds     *int64            `json:"median_review_seconds"`
	MedianAuthorSeconds     *int64            `json:"median_author_seconds"`
	MedianTurnaroundSeconds *int64            `json:"median_turnaround_seconds"`
	MedianPR                *MedianPR         `json:"median_pr"`
	Buckets                 []Bucket          `json:"buckets"`
	ByPriority              []PriorityStats   `json:"by_priority"`
	ByProject               []ProjectStats    `json:"by_project"`
	ByRequester             []RequesterStats  `json:"by_requester"`
	Projects                []ProjectReviewed `json:"projects"`
	PRs                     []*ClosedPR       `json:"prs"`
}

// MedianPR is the done PR with the median turnaround (the lower middle one
// when there is an even number), split into its phases. Unlike the separate
// medians, its phases add up to its turnaround.
type MedianPR struct {
	ID                int64  `json:"id"`
	Title             string `json:"title"`
	WaitSeconds       int64  `json:"wait_seconds"`
	ReviewSeconds     int64  `json:"review_seconds"`
	AuthorSeconds     int64  `json:"author_seconds"`
	TurnaroundSeconds int64  `json:"turnaround_seconds"`
}

type Bucket struct {
	Start string `json:"start"`
	Count int    `json:"count"`
}

type PriorityStats struct {
	Priority                int    `json:"priority"`
	Count                   int    `json:"count"`
	MedianWaitSeconds       *int64 `json:"median_wait_seconds"`
	MedianTurnaroundSeconds *int64 `json:"median_turnaround_seconds"`
}

type ProjectStats struct {
	Project                 string `json:"project"`
	Count                   int    `json:"count"`
	MedianTurnaroundSeconds *int64 `json:"median_turnaround_seconds"`
}

type RequesterStats struct {
	Requester string  `json:"requester"`
	Count     int     `json:"count"`
	AvgRounds float64 `json:"avg_rounds"`
}

type ProjectReviewed struct {
	Project  string `json:"project"`
	Reviewed int    `json:"reviewed"`
}

// Step is one point on a PR's timeline.
type Step struct {
	Type string `json:"type"`
	At   string `json:"at"`
}

// ClosedPR is a done or dropped PR with the numbers of its latest lifecycle.
type ClosedPR struct {
	ID                int64   `json:"id"`
	Link              string  `json:"link"`
	Repo              string  `json:"repo"`
	Number            *int64  `json:"number"`
	Title             string  `json:"title"`
	Project           *string `json:"project"`
	Priority          int     `json:"priority"`
	Requester         string  `json:"requester"`
	Status            string  `json:"status"`
	CreatedAt         string  `json:"created_at"`
	PickedAt          *string `json:"picked_at"`
	ClosedAt          string  `json:"closed_at"`
	WaitSeconds       *int64  `json:"wait_seconds"`
	ReviewSeconds     int64   `json:"review_seconds"`
	AuthorSeconds     int64   `json:"author_seconds"`
	Rounds            int     `json:"rounds"`
	TurnaroundSeconds int64   `json:"turnaround_seconds"`
	Timeline          []Step  `json:"timeline"`

	closed time.Time
}

// localDay returns local midnight of the day n days after t's day.
func localDay(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d+n, 0, 0, 0, 0, t.Location())
}

func parseTS(v string) time.Time {
	t, _ := time.Parse(TimeFormat, v)
	return t
}

// Analytics reports on PRs closed in the last rng ("7d", "30d" or "90d";
// "" means "30d"), optionally within one project (matched ignoring case).
func (s *Store) Analytics(rng, project string) (*Analytics, error) {
	if rng == "" {
		rng = "30d"
	}
	days, ok := Ranges[rng]
	if !ok {
		return nil, invalid("range must be 7d, 30d or 90d")
	}
	now := s.Now()
	local := now.Local()
	from := localDay(local, 1-days)
	prevFrom := localDay(local, 1-2*days)
	utc := func(t time.Time) string { return t.UTC().Format(TimeFormat) }

	a := &Analytics{
		Range: rng, Days: days, Bucket: "day",
		From: utc(from), To: utc(now), Project: project,
		Buckets: []Bucket{}, ByProject: []ProjectStats{}, ByRequester: []RequesterStats{},
		Projects: []ProjectReviewed{}, PRs: []*ClosedPR{},
	}

	// Bucket starts, oldest first.
	var starts []time.Time
	if days <= 30 {
		for i := 0; i < days; i++ {
			starts = append(starts, localDay(local, 1-days+i))
		}
	} else {
		a.Bucket = "week"
		for n := -6; ; n -= 7 {
			st := localDay(local, n)
			if !st.After(from) {
				starts = append(starts, from)
				break
			}
			starts = append(starts, st)
		}
		for i, j := 0, len(starts)-1; i < j; i, j = i+1, j-1 {
			starts[i], starts[j] = starts[j], starts[i]
		}
	}
	for _, st := range starts {
		a.Buckets = append(a.Buckets, Bucket{Start: utc(st)})
	}

	prs, err := s.closedPRs(utc(prevFrom), utc(now))
	if err != nil {
		return nil, err
	}

	var waits, waitsPrev, reviews, authors, turns []int64
	var done []*ClosedPR
	prio := make([]struct{ waits, turns []int64 }, 4)
	byProject := map[string][]int64{}
	type req struct{ count, rounds int }
	byReq := map[string]*req{}
	reviewed := map[string]int{}
	for _, p := range prs {
		inWindow := !p.closed.Before(from)
		if inWindow && p.Status == "done" {
			a.ReviewedAll++
			if p.Project != nil {
				reviewed[*p.Project]++
			}
		}
		if project != "" && (p.Project == nil || !strings.EqualFold(*p.Project, project)) {
			continue
		}
		if !inWindow {
			if p.Status == "done" {
				a.ReviewedPrev++
				if p.WaitSeconds != nil {
					waitsPrev = append(waitsPrev, *p.WaitSeconds)
				}
			}
			continue
		}
		a.PRs = append(a.PRs, p)
		if p.Status == "dropped" {
			a.Dropped++
			continue
		}
		a.Reviewed++
		done = append(done, p)
		if p.WaitSeconds != nil {
			waits = append(waits, *p.WaitSeconds)
			prio[p.Priority].waits = append(prio[p.Priority].waits, *p.WaitSeconds)
		}
		reviews = append(reviews, p.ReviewSeconds)
		authors = append(authors, p.AuthorSeconds)
		turns = append(turns, p.TurnaroundSeconds)
		prio[p.Priority].turns = append(prio[p.Priority].turns, p.TurnaroundSeconds)
		name := ""
		if p.Project != nil {
			name = *p.Project
		}
		byProject[name] = append(byProject[name], p.TurnaroundSeconds)
		r := byReq[p.Requester]
		if r == nil {
			r = &req{}
			byReq[p.Requester] = r
		}
		r.count++
		r.rounds += p.Rounds
		i := sort.Search(len(starts), func(i int) bool { return starts[i].After(p.closed) }) - 1
		if i >= 0 {
			a.Buckets[i].Count++
		}
	}

	a.MedianWaitSeconds = median(waits)
	a.MedianWaitPrevSeconds = median(waitsPrev)
	a.MedianReviewSeconds = median(reviews)
	a.MedianAuthorSeconds = median(authors)
	a.MedianTurnaroundSeconds = median(turns)
	if len(done) > 0 {
		sort.SliceStable(done, func(i, j int) bool { return done[i].TurnaroundSeconds < done[j].TurnaroundSeconds })
		m := done[(len(done)-1)/2]
		a.MedianPR = &MedianPR{ID: m.ID, Title: m.Title, ReviewSeconds: m.ReviewSeconds,
			AuthorSeconds: m.AuthorSeconds, TurnaroundSeconds: m.TurnaroundSeconds}
		if m.WaitSeconds != nil {
			a.MedianPR.WaitSeconds = *m.WaitSeconds
		}
	}
	for i, ps := range prio {
		a.ByPriority = append(a.ByPriority, PriorityStats{
			Priority: i, Count: len(ps.turns),
			MedianWaitSeconds: median(ps.waits), MedianTurnaroundSeconds: median(ps.turns),
		})
	}
	for name, ts := range byProject {
		a.ByProject = append(a.ByProject, ProjectStats{Project: name, Count: len(ts), MedianTurnaroundSeconds: median(ts)})
	}
	sort.Slice(a.ByProject, func(i, j int) bool {
		x, y := a.ByProject[i], a.ByProject[j]
		return x.Count > y.Count || x.Count == y.Count && x.Project < y.Project
	})
	for name, r := range byReq {
		avg := math.Round(float64(r.rounds)/float64(r.count)*100) / 100
		a.ByRequester = append(a.ByRequester, RequesterStats{Requester: name, Count: r.count, AvgRounds: avg})
	}
	sort.Slice(a.ByRequester, func(i, j int) bool {
		x, y := a.ByRequester[i], a.ByRequester[j]
		return x.Count > y.Count || x.Count == y.Count && x.Requester < y.Requester
	})
	for name, n := range reviewed {
		a.Projects = append(a.Projects, ProjectReviewed{Project: name, Reviewed: n})
	}
	sort.Slice(a.Projects, func(i, j int) bool {
		x, y := a.Projects[i], a.Projects[j]
		return x.Reviewed > y.Reviewed || x.Reviewed == y.Reviewed && x.Project < y.Project
	})
	return a, nil
}

// closedPRs loads the done and dropped PRs closed in [since, until] with
// their lifecycle numbers, newest closed_at first. Events come from one query.
func (s *Store) closedPRs(since, until string) ([]*ClosedPR, error) {
	const where = `p.status IN ('done','dropped') AND p.closed_at >= ? AND p.closed_at <= ?`
	rows, err := s.db.Query(`SELECT p.id, p.link, p.repo, p.number, p.title, pj.name, p.priority,
		p.requester, p.status, p.created_at, p.closed_at
		FROM prs p LEFT JOIN projects pj ON pj.id = p.project_id
		WHERE `+where+`
		ORDER BY p.closed_at DESC, p.id DESC`, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ClosedPR
	byID := map[int64]*ClosedPR{}
	for rows.Next() {
		p := &ClosedPR{}
		if err := rows.Scan(&p.ID, &p.Link, &p.Repo, &p.Number, &p.Title, &p.Project, &p.Priority,
			&p.Requester, &p.Status, &p.CreatedAt, &p.ClosedAt); err != nil {
			return nil, err
		}
		p.closed = parseTS(p.ClosedAt)
		out = append(out, p)
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	evs, err := s.db.Query(`SELECT pr_id, type, created_at FROM events
		WHERE type IN ('reopened','requeued','picked','commented','resumed','done','dropped')
		AND pr_id IN (SELECT p.id FROM prs p WHERE `+where+`)
		ORDER BY pr_id, created_at, id`, since, until)
	if err != nil {
		return nil, err
	}
	defer evs.Close()
	steps := map[int64][]Step{}
	for evs.Next() {
		var id int64
		var st Step
		if err := evs.Scan(&id, &st.Type, &st.At); err != nil {
			return nil, err
		}
		steps[id] = append(steps[id], st)
	}
	if err := evs.Err(); err != nil {
		return nil, err
	}
	for id, p := range byID {
		p.lifecycle(steps[id])
	}
	return out, nil
}

// lifecycle fills in the numbers of the PR's latest lifecycle: from its last
// reopen (or creation) to its close. evs are in order.
func (p *ClosedPR) lifecycle(evs []Step) {
	start := Step{Type: "added", At: p.CreatedAt}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type == "reopened" {
			start, evs = evs[i], evs[i+1:]
			break
		}
	}
	p.Timeline = append([]Step{start}, evs...)
	startT := parseTS(start.At)
	// End at the closing event when there is one, so that wait, review and
	// author time add up to the turnaround; fall back to closed_at.
	end := p.closed
	if n := len(evs); n > 0 && (evs[n-1].Type == "done" || evs[n-1].Type == "dropped") {
		end = parseTS(evs[n-1].At)
	}
	p.TurnaroundSeconds = int64(end.Sub(startT).Seconds())

	state := "queued"
	since := startT
	var waited int64 // all time in the queue, also after a requeue
	for _, e := range evs {
		t := parseTS(e.At)
		d := int64(t.Sub(since).Seconds())
		switch state {
		case "queued":
			waited += d
		case "reviewing":
			p.ReviewSeconds += d
		case "waiting_on_author":
			p.AuthorSeconds += d
		}
		switch e.Type {
		case "picked", "resumed":
			if e.Type == "picked" && p.PickedAt == nil {
				p.WaitSeconds = &waited
				at := e.At
				p.PickedAt = &at
			}
			p.Rounds++
			state = "reviewing"
		case "commented":
			state = "waiting_on_author"
		case "requeued":
			if state == "reviewing" {
				p.Rounds-- // put back without a comment: not a review round
			}
			state = "queued"
		default: // done, dropped
			state = "closed"
		}
		since = t
	}
}
