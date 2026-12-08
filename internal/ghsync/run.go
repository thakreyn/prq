package ghsync

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

// runResult is what one sync run did.
type runResult struct {
	err           *syncError
	capped        bool // the search hit maxSearchPages
	added, moved  int
	tracked       int
	rateRemaining *int
	token         string // the token used, only so run can scrub it
}

// syncOnce fetches from GitHub, then writes. The fetch happens with no
// database work in progress, so a slow GitHub never holds prq's only
// writer connection.
func (e *Engine) syncOnce(ctx context.Context) runResult {
	var res runResult
	token, err := e.tokenFor(ctx)
	if err != nil {
		res.err = asSyncError(err)
		return res
	}
	res.token = token
	tracked, err := e.cfg.Store.ListTrackedGitHub()
	if err != nil {
		res.err = &syncError{code: CodeOffline, detail: "reading the queue: " + err.Error()}
		return res
	}
	snap, ferr := e.fetch(ctx, token, tracked)
	if se := asSyncErrorOrNil(ferr); se != nil && se.code == CodeTokenInvalid {
		// The token may have been refreshed since we cached it (gh auth
		// refresh): read it again and retry once with a new one.
		e.mu.Lock()
		e.token = ""
		e.mu.Unlock()
		if fresh, err := e.tokenFor(ctx); err == nil && fresh != token {
			res.token = fresh
			snap, ferr = e.fetch(ctx, fresh, tracked)
		}
		if se := asSyncErrorOrNil(ferr); se != nil && se.code == CodeTokenInvalid {
			e.mu.Lock()
			e.token = ""
			e.mu.Unlock()
		}
	}
	if ctx.Err() != nil {
		res.err = &syncError{code: CodeOffline, detail: "stopped"}
		return res
	}
	res.rateRemaining, res.capped = snap.rateRemaining, snap.capped
	e.noteMissing(snap.missing)
	if snap.viewer != "" {
		res.added, res.moved, res.tracked = e.apply(snap, tracked)
	} else {
		res.tracked = len(tracked)
	}
	switch {
	case ferr != nil:
		res.err = asSyncError(ferr)
	case snap.partial != nil:
		res.err = snap.partial
	}
	return res
}

func asSyncErrorOrNil(err error) *syncError {
	if err == nil {
		return nil
	}
	return asSyncError(err)
}

// tokenFor returns the cached token, reading it if there is none.
func (e *Engine) tokenFor(ctx context.Context) (string, error) {
	e.mu.Lock()
	tok := e.token
	e.mu.Unlock()
	if tok != "" {
		return tok, nil
	}
	tok, err := readToken(ctx, e.cfg)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.token = tok
	e.mu.Unlock()
	return tok, nil
}

// snapshot is what one run read from GitHub.
type snapshot struct {
	viewer        string
	requested     []*prNode          // open PRs whose review is requested of the viewer
	byID          map[string]*prNode // tracked PRs, by node ID
	byPR          map[int64]*prNode  // tracked PRs with no remote ID, by prq ID
	rateRemaining *int
	githubNow     string     // GitHub's clock at the first response, or ""
	partial       *syncError // errors that came with data
	missing       []int64    // tracked PRs GitHub could not find, by prq ID
	capped        bool       // more review requests than maxSearchPages read
}

func take[T any](s []T, n int) (head, rest []T) {
	if len(s) <= n {
		return s, nil
	}
	return s[:n], s[n:]
}

// fetch reads the viewer, the review requests and every tracked PR. The
// first request carries all of it for a typical queue; more go out only for
// further search pages or more than 100 tracked PRs. On an error after the
// first request the snapshot keeps what was read, and apply acts on that.
func (e *Engine) fetch(ctx context.Context, token string, tracked []*PR) (*snapshot, error) {
	c := &client{http: e.http, url: e.cfg.GitHubURL, token: token, now: e.now}
	snap := &snapshot{byID: map[string]*prNode{}, byPR: map[int64]*prNode{}}
	var ids []string
	var lookups []lookup
	byRemote := map[string]int64{}
	e.mu.Lock()
	skip := make(map[int64]bool, len(e.missing))
	for id := range e.missing {
		skip[id] = true
	}
	e.mu.Unlock()
	for _, p := range tracked {
		if skip[p.ID] {
			continue
		}
		if p.RemoteID != nil && *p.RemoteID != "" {
			ids = append(ids, *p.RemoteID)
			byRemote[*p.RemoteID] = p.ID
			continue
		}
		owner, name, ok := strings.Cut(p.Repo, "/")
		if p.Number == nil || !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			continue
		}
		lookups = append(lookups, lookup{prID: p.ID, owner: owner, name: name, number: *p.Number})
	}

	req := request{viewer: true, search: true}
	req.ids, ids = take(ids, nodesBatch)
	req.lookups, lookups = take(lookups, lookupBatch)
	pages := 0
	for {
		res, err := c.do(ctx, req)
		if res != nil && res.rateRemaining != nil {
			snap.rateRemaining = res.rateRemaining
		}
		if res != nil && snap.githubNow == "" {
			snap.githubNow = res.date
		}
		if err != nil {
			return snap, err
		}
		if res.partial != nil && (snap.partial == nil || res.partial.code == CodeRateLimited) {
			snap.partial = res.partial
		}
		for _, m := range res.missing {
			top, _ := m.Path[0].(string)
			if top == "nodes" && len(m.Path) > 1 {
				if i, ok := m.Path[1].(float64); ok && int(i) >= 0 && int(i) < len(req.ids) {
					snap.missing = append(snap.missing, byRemote[req.ids[int(i)]])
				}
			} else if i, err := strconv.Atoi(strings.TrimPrefix(top, "l")); err == nil && i < len(req.lookups) {
				snap.missing = append(snap.missing, req.lookups[i].prID)
			}
		}
		var next request
		if req.viewer {
			var v struct {
				Login string `json:"login"`
			}
			if err := res.field("viewer", &v); err != nil {
				return snap, err
			}
			if v.Login == "" {
				return snap, &syncError{code: CodeOffline, detail: "GitHub did not say who the token belongs to"}
			}
			snap.viewer = v.Login
		}
		if req.search {
			var s struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []*prNode `json:"nodes"`
			}
			if err := res.field("search", &s); err != nil {
				return snap, err
			}
			for _, n := range s.Nodes {
				if n != nil && n.ID != "" {
					snap.requested = append(snap.requested, n)
				}
			}
			pages++
			if s.PageInfo.HasNextPage && s.PageInfo.EndCursor != "" {
				if pages < maxSearchPages {
					next.search, next.after = true, s.PageInfo.EndCursor
				} else {
					snap.capped = true
				}
			}
		}
		if len(req.ids) > 0 {
			var nodes []*prNode
			if err := res.field("nodes", &nodes); err != nil {
				return snap, err
			}
			for _, n := range nodes {
				if n != nil && n.ID != "" { // null: deleted or not visible
					snap.byID[n.ID] = n
				}
			}
		}
		for i, l := range req.lookups {
			var r struct {
				PullRequest *prNode `json:"pullRequest"`
			}
			if err := res.field("l"+itoa(i), &r); err != nil {
				return snap, err
			}
			if r.PullRequest != nil && r.PullRequest.ID != "" {
				snap.byPR[l.prID] = r.PullRequest
			}
		}
		next.ids, ids = take(ids, nodesBatch)
		if len(next.ids) == 0 {
			next.lookups, lookups = take(lookups, lookupBatch)
		}
		if !next.search && len(next.ids) == 0 && len(next.lookups) == 0 {
			return snap, nil
		}
		req = next
	}
}

// apply writes what the snapshot calls for, one short store call per
// change. It re-reads the tracked PRs first, so each decision starts from
// the status the user left the PR in, even if they moved it while the
// fetch was in flight. It returns PRs added, PRs moved (by review events,
// a merge or close, or a reopen) and the number of tracked PRs after the
// run.
func (e *Engine) apply(snap *snapshot, before []*PR) (added, moved, tracked int) {
	st := e.cfg.Store
	prs, err := st.ListTrackedGitHub()
	if err != nil {
		e.cfg.Logf("github sync: reading the queue: %v", err)
		return 0, 0, 0
	}
	tracked = len(prs)
	now := snap.githubNow
	if now == "" {
		now = e.now().Format(store.TimeFormat)
	}
	still := make(map[int64]bool, len(prs))
	for _, p := range prs {
		still[p.ID] = true
	}
	for _, p := range before {
		if !still[p.ID] {
			// The user closed it while the fetch was in flight: they got
			// there first, so the close counts as handled.
			if n := snap.node(p); n != nil {
				e.markHandled(p, n)
			}
		}
	}
	for _, p := range prs {
		n := snap.node(p)
		if n == nil {
			continue
		}
		didMove, closed := e.update(p, n, snap.viewer, now)
		if didMove {
			moved++
		}
		if closed {
			tracked--
		}
	}
	for _, n := range snap.requested {
		switch e.add(n, snap.viewer, now) {
		case addedPR:
			added++
			tracked++
		case reopenedPR:
			moved++
			tracked++
		}
	}
	return added, moved, tracked
}

// update brings one tracked PR in line with GitHub. It reports whether
// sync moved the PR, and whether the PR left the open queue.
//
// The mark, saved as synced_at, is a GitHub time: the PR's updatedAt in
// the last snapshot sync fully handled. Sync acts only on GitHub changes
// after it, comparing GitHub times with GitHub times, so neither local
// edits (which bump updated_at) nor a fast or slow local clock can hide a
// merge. Once sync has acted on a close, the mark is past it, so a PR the
// user reopens stays open. The mark only advances once the moves have
// gone through or the state machine refused them (the user got there
// first); after any other failure the next tick tries again.
//
// Review events (review.go) also skip anything at or before the user's
// last state move, so a review that a tick sees after the user resumed
// the PR by hand does not move it back. A PR with no mark yet gets one,
// and no review moves: what happened before sync first saw it is history.
func (e *Engine) update(p *PR, n *prNode, viewer, now string) (moved, closed bool) {
	sha, reviewed := n.viewerReview()
	dirty := p.RemoteID == nil || *p.RemoteID != n.ID || p.SyncedAt == nil
	lastSHA := p.LastReviewSHA
	if sha != "" && (lastSHA == nil || *lastSHA != sha) {
		lastSHA, dirty = &sha, true
	}
	mark := safeMark(latest(n.UpdatedAt, n.CreatedAt), now)

	status := p.Status
	for _, ev := range n.reviewEvents(viewer, floor(p)) {
		dirty = true
		data := map[string]any{"source": "github", "github_event": ev.kind, "github_at": ev.at}
		did, next, ok := e.moves(p.ID, steps(ev.kind, status), data)
		if !ok {
			return moved, false
		}
		moved = moved || did
		status = next(status)
	}

	if n.State == "CLOSED" || n.State == "MERGED" {
		at := n.ClosedAt
		if n.MergedAt != "" {
			at = n.MergedAt
		}
		if p.SyncedAt == nil || newer(at, *p.SyncedAt) {
			cur := *p
			cur.Status = status
			var handled bool
			closed, handled = e.close(&cur, n, at, reviewed)
			if !handled {
				return moved, false
			}
			moved = moved || closed
			dirty = true
		}
		mark = latest(mark, at)
	}
	if p.SyncedAt != nil {
		mark = latest(mark, *p.SyncedAt) // never move the mark back
	}
	if dirty && mark != "" {
		id := n.ID
		if err := e.cfg.Store.SetSyncFields(p.ID, &id, lastSHA, mark); err != nil {
			e.cfg.Logf("github sync: saving sync fields for PR %d: %v", p.ID, err)
		}
	}
	return moved, closed
}

// moves makes actions in order on PR id. A move the state machine refuses
// means the user got there first: the rest of the actions are skipped and
// ok stays true. Any other failure returns ok false, so the mark stays and
// the next tick tries again. did reports whether any move went through;
// next maps the status before to the status after.
func (e *Engine) moves(id int64, actions []string, data map[string]any) (did bool, next func(string) string, ok bool) {
	final := ""
	next = func(s string) string {
		if final != "" {
			return final
		}
		return s
	}
	for _, action := range actions {
		pr, err := e.cfg.Store.MoveWithData(id, action, "", data)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return did, next, true
			}
			e.cfg.Logf("github sync: %s PR %d: %v", action, id, err)
			return did, next, false
		}
		did, final = true, pr.Status
	}
	return did, next, true
}

// node finds a tracked PR in the snapshot.
func (s *snapshot) node(p *PR) *prNode {
	if n := s.byPR[p.ID]; n != nil {
		return n
	}
	if p.RemoteID != nil {
		return s.byID[*p.RemoteID]
	}
	return nil
}

// markHandled moves the mark past a close the user dealt with themselves,
// so a later reopen in prq is not undone.
func (e *Engine) markHandled(p *PR, n *prNode) {
	if n.State != "CLOSED" && n.State != "MERGED" {
		return
	}
	mark := latest(latest(n.UpdatedAt, n.ClosedAt), n.MergedAt)
	if p.SyncedAt != nil {
		mark = latest(mark, *p.SyncedAt)
	}
	if mark == "" {
		return
	}
	id := n.ID
	if err := e.cfg.Store.SetSyncFields(p.ID, &id, p.LastReviewSHA, mark); err != nil {
		e.cfg.Logf("github sync: saving sync fields for PR %d: %v", p.ID, err)
	}
}

// safeMark is the mark for a PR whose updatedAt is u, read when GitHub's
// clock showed now. GitHub times have whole seconds, so while the second
// of u is not over, more can happen on the PR with the same time; a mark
// of u would hide it for good. The mark is then one second earlier. The
// next tick sees what happened in that second again: a single event finds
// the PR already moved and does nothing.
func safeMark(u, now string) string {
	if u == "" || newer(now, u) {
		return u
	}
	t, err := time.Parse(time.RFC3339, u)
	if err != nil {
		return u
	}
	return t.Add(-time.Second).UTC().Format(store.TimeFormat)
}

// latest returns the later of two times in store.TimeFormat, skipping
// unreadable ones ("" if both are).
func latest(a, b string) string {
	a, b = storeTime(a), storeTime(b)
	if a == "" || (b != "" && newer(b, a)) {
		return b
	}
	return a
}

// newer reports whether time a is after time b. An unreadable a counts as
// never, an unreadable b as the distant past.
func newer(a, b string) bool {
	ta, err := time.Parse(time.RFC3339, a)
	if err != nil {
		return false
	}
	tb, err := time.Parse(time.RFC3339, b)
	if err != nil {
		return true
	}
	return ta.After(tb)
}

// close moves a PR that was merged or closed on GitHub: done if the viewer
// reviewed it (picking it first if still queued), dropped otherwise.
// handled is false only when a move failed for a reason other than the
// state machine refusing it; a refusal means the user got there first and
// is skipped quietly.
func (e *Engine) close(p *PR, n *prNode, at string, reviewed bool) (closed, handled bool) {
	state := strings.ToLower(n.State)
	data := map[string]any{"source": "github", "github_state": state, "github_event": state, "github_at": at}
	steps := []string{"drop"}
	if reviewed {
		steps = []string{"done"}
		if p.Status == "queued" {
			steps = []string{"pick", "done"}
		}
	}
	did, next, ok := e.moves(p.ID, steps, data)
	if !ok {
		return false, false
	}
	s := next(p.Status)
	return did && (s == "done" || s == "dropped"), true
}

// addResult is what add did with a requested PR.
type addResult int

const (
	addNothing addResult = iota
	addedPR
	reopenedPR
)

// add queues a PR whose review is requested, unless prq already has it.
// Matching is on (host, repo, number), never the link: a hand-added
// ".../pull/5/files" link is the same PR.
//
// A new PR gets its mark at once, so its first tick does not take its
// history for news. If prq has the PR as done or dropped and the viewer's
// review was requested after the floor (the mark, and the user's last
// state move), it is reopened: a request the user had already seen when
// they dropped it never brings it back.
func (e *Engine) add(n *prNode, viewer, now string) addResult {
	st := e.cfg.Store
	if n.State != "OPEN" || n.Number <= 0 || n.Repository.NameWithOwner == "" {
		return addNothing
	}
	repo := n.Repository.NameWithOwner
	mark := safeMark(latest(n.UpdatedAt, n.CreatedAt), now)
	existing, err := st.FindByRepoNumber("github.com", repo, n.Number)
	if err == nil {
		return e.addExisting(existing, n, viewer, mark)
	}
	if !errors.Is(err, store.ErrNotFound) {
		e.cfg.Logf("github sync: looking up %s#%d: %v", repo, n.Number, err)
		return addNothing
	}
	link := n.URL
	if link == "" {
		link = "https://github.com/" + repo + "/pull/" + itoa64(n.Number)
	}
	requester := "ghost" // GitHub's name for a deleted account
	if n.Author != nil && n.Author.Login != "" {
		requester = n.Author.Login
	}
	p, err := st.CreatePR(NewPR{
		Link:      link,
		Repo:      repo,
		Number:    n.Number,
		Title:     n.Title,
		Requester: requester,
		RemoteID:  n.ID,
		Source:    "github",
		CreatedAt: storeTime(n.requestedAt(viewer)),
	})
	if err != nil {
		if !errors.Is(err, store.ErrConflict) {
			e.cfg.Logf("github sync: adding %s#%d: %v", repo, n.Number, err)
		}
		return addNothing
	}
	if mark != "" {
		sha, _ := n.viewerReview()
		if err := st.SetSyncFields(p.ID, nil, &sha, mark); err != nil {
			e.cfg.Logf("github sync: saving sync fields for PR %d: %v", p.ID, err)
		}
	}
	return addedPR
}

// addExisting handles a requested PR prq already has: it backfills the
// remote ID, and reopens a done or dropped PR whose review was requested
// again.
func (e *Engine) addExisting(p *PR, n *prNode, viewer, mark string) addResult {
	st := e.cfg.Store
	id := n.ID
	if p.Status != "done" && p.Status != "dropped" {
		if p.RemoteID == nil && mark != "" {
			if err := st.SetSyncFields(p.ID, &id, p.LastReviewSHA, mark); err != nil {
				e.cfg.Logf("github sync: saving remote ID for PR %d: %v", p.ID, err)
			}
		}
		return addNothing
	}
	f := latest(ptrStr(p.SyncedAt), p.LastManualMove)
	if f == "" || (n.Author != nil && strings.EqualFold(n.Author.Login, viewer)) {
		// Never seen by sync, never moved by hand: set the mark only.
		if p.SyncedAt == nil && mark != "" {
			if err := st.SetSyncFields(p.ID, &id, p.LastReviewSHA, mark); err != nil {
				e.cfg.Logf("github sync: saving sync fields for PR %d: %v", p.ID, err)
			}
		}
		return addNothing
	}
	var at string
	for _, t := range n.viewerRequests(viewer) {
		if newer(t, f) {
			at = latest(at, t)
		}
	}
	if at == "" {
		return addNothing
	}
	data := map[string]any{"source": "github", "github_event": evRerequested, "github_at": at}
	did, _, ok := e.moves(p.ID, []string{"reopen"}, data)
	if !ok {
		return addNothing
	}
	if mark = latest(mark, ptrStr(p.SyncedAt)); mark != "" {
		if err := st.SetSyncFields(p.ID, &id, p.LastReviewSHA, mark); err != nil {
			e.cfg.Logf("github sync: saving sync fields for PR %d: %v", p.ID, err)
		}
	}
	if did {
		return reopenedPR
	}
	return addNothing
}

func ptrStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// storeTime converts a GitHub timestamp to store.TimeFormat, or "" if it
// cannot be read.
func storeTime(v string) string {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return ""
	}
	return t.UTC().Format(store.TimeFormat)
}
