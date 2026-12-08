package ghsync

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// tracked puts a PR in the store with a mark 5 hours ago and returns it
// with its GitHub node.
func tracked(t *testing.T, st *fakeStore, gh *fakeGitHub, status string) (*fakePR, map[string]any) {
	t.Helper()
	p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, status, ago(5*time.Hour))
	id := "PR_1"
	st.SetSyncFields(p.ID, &id, nil, ago(5*time.Hour))
	return p, gh.pr(id, "acme/api", 1, "OPEN")
}

func wantMoves(t *testing.T, st *fakeStore, id int64, moves, status string) {
	t.Helper()
	if got := strings.Join(st.actions(id), ","); got != moves {
		t.Fatalf("moves = %q, want %q", got, moves)
	}
	if got := st.get(id).Status; got != status {
		t.Fatalf("status = %s, want %s", got, status)
	}
}

// TestReviewDecisionTable: each review event from each open status.
func TestReviewDecisionTable(t *testing.T) {
	type event func(n map[string]any)
	review := func(state string) event {
		return func(n map[string]any) { reviewedBy(n, true, state, "sha") }
	}
	rerequest := func(n map[string]any) { timeline(n, "req", "me", false, ago(time.Hour)) }
	removed := func(n map[string]any) { timeline(n, "rm", "me", false, ago(time.Hour)) }
	cases := []struct {
		name   string
		status string
		ev     event
		kind   string
		moves  string
		final  string
	}{
		{"comment, queued", "queued", review("COMMENTED"), evCommented, "pick,comment", "waiting_on_author"},
		{"comment, reviewing", "reviewing", review("COMMENTED"), evCommented, "comment", "waiting_on_author"},
		{"comment, waiting", "waiting_on_author", review("COMMENTED"), "", "", "waiting_on_author"},
		{"changes, queued", "queued", review("CHANGES_REQUESTED"), evChangesRequested, "pick,comment", "waiting_on_author"},
		{"changes, reviewing", "reviewing", review("CHANGES_REQUESTED"), evChangesRequested, "comment", "waiting_on_author"},
		// Approval waits for the merge: the PR is not done yet.
		{"approve, queued", "queued", review("APPROVED"), evApproved, "pick,comment", "waiting_on_author"},
		{"approve, reviewing", "reviewing", review("APPROVED"), evApproved, "comment", "waiting_on_author"},
		{"approve, waiting", "waiting_on_author", review("APPROVED"), "", "", "waiting_on_author"},
		{"dismissed", "reviewing", review("DISMISSED"), "", "", "reviewing"},
		{"draft", "queued", review("PENDING"), "", "", "queued"},
		{"rerequest, waiting", "waiting_on_author", rerequest, evRerequested, "resume", "reviewing"},
		{"rerequest, queued", "queued", rerequest, "", "", "queued"},
		{"rerequest, reviewing", "reviewing", rerequest, "", "", "reviewing"},
		{"removed, queued", "queued", removed, evRequestRemoved, "drop", "dropped"},
		{"removed, reviewing", "reviewing", removed, "", "", "reviewing"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p, n := tracked(t, st, gh, c.status)
			c.ev(n)
			e.RunNow(context.Background())
			wantMoves(t, st, p.ID, c.moves, c.final)
			for _, m := range st.moves {
				if m.Data["source"] != "github" || m.Data["github_event"] != c.kind || m.Data["github_at"] == nil {
					t.Fatalf("move %s data = %v", m.Action, m.Data)
				}
			}
			// A second tick sees nothing new.
			moves := len(st.moves)
			e.RunNow(context.Background())
			if len(st.moves) != moves {
				t.Fatalf("second tick moved again: %v", st.moves[moves:])
			}
		})
	}
}

// TestReviewEventsInOrder: a review, then a re-request, in one tick: the
// PR goes round once and ends in review.
func TestReviewEventsInOrder(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "queued")
	reviewAt(n, true, "CHANGES_REQUESTED", "a", ago(3*time.Hour), "Please fix")
	timeline(n, "req", "me", false, ago(2*time.Hour))
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "pick,comment,resume", "reviewing")

	// Now the other way round: the re-request came before the review.
	e, st, gh, _ = newEngine(t)
	p, n = tracked(t, st, gh, "waiting_on_author")
	timeline(n, "req", "me", false, ago(3*time.Hour))
	reviewAt(n, true, "COMMENTED", "a", ago(2*time.Hour), "More notes")
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "resume,comment", "waiting_on_author")
}

// TestApproveThenMerge: approval waits on the author; the merge finishes.
func TestApproveThenMerge(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "reviewing")
	reviewedBy(n, true, "APPROVED", "a")
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "comment", "waiting_on_author")
	closeAt(n, "MERGED", ago(time.Minute))
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "comment,done", "done")
}

// TestManualMoveBetweenTicksWins: the user reviews on GitHub, then resumes
// the PR in prq before the next tick. The tick must not move it back.
func TestManualMoveBetweenTicksWins(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "reviewing")
	reviewedBy(n, true, "COMMENTED", "a") // an hour ago
	st.MoveWithData(p.ID, "comment", "", nil)
	st.MoveWithData(p.ID, "resume", "", nil) // by hand, now
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "comment,resume", "reviewing")

	// A re-request after the manual move still counts.
	timeline(n, "req", "me", false, time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z"))
	st.MoveWithData(p.ID, "comment", "", nil)
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "comment,resume,comment,resume", "reviewing")
}

// TestNoMarkNoReviewMoves: a PR sync sees for the first time gets a mark
// and no review moves, however much review history it has.
func TestNoMarkNoReviewMoves(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(5*time.Hour))
	n := gh.pr("PR_1", "acme/api", 1, "OPEN")
	gh.repos["acme/api#1"] = n
	reviewedBy(n, true, "CHANGES_REQUESTED", "a")
	timeline(n, "req", "me", false, ago(30*time.Minute))
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "", "queued")
	if got := st.get(p.ID); got.SyncedAt == nil || got.RemoteID == nil {
		t.Fatalf("mark not set: %+v", got)
	}
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "", "queued")
}

// TestAddedPRDoesNotReplayHistory: a PR sync adds gets its mark at once,
// so an earlier review and request are not taken as news.
func TestAddedPRDoesNotReplayHistory(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	n := gh.pr("PR_9", "acme/api", 9, "OPEN")
	reviewAt(n, true, "COMMENTED", "a", ago(3*time.Hour), "Old notes")
	timeline(n, "req", "me", false, ago(2*time.Hour))
	gh.requested = []map[string]any{n}
	e.RunNow(context.Background())
	if st.count() != 1 || st.get(1).SyncedAt == nil {
		t.Fatalf("PR not added with a mark: %+v", st.get(1))
	}
	e.RunNow(context.Background())
	wantMoves(t, st, 1, "", "queued")
}

// TestThreadReplyIsNotAReview: a reply in a review thread is a COMMENTED
// review with no summary. It must not move the PR. A review with no
// summary but a new line comment still counts, and so does one whose
// comments sync could not all read.
func TestThreadReplyIsNotAReview(t *testing.T) {
	cases := []struct {
		name    string
		total   int
		replies []bool
		moves   string
	}{
		{"one reply", 1, []bool{true}, ""},
		{"five replies", 5, []bool{true, true, true, true, true}, ""},
		{"single line comment", 1, []bool{false}, "comment"},
		{"a reply and a new comment", 2, []bool{true, false}, "comment"},
		{"more comments than read", 6, []bool{true, true, true, true, true}, "comment"},
		{"no comments", 0, nil, "comment"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p, n := tracked(t, st, gh, "reviewing")
			comments(reviewAt(n, true, "COMMENTED", "a", ago(time.Hour), ""), c.total, c.replies...)
			e.RunNow(context.Background())
			if got := strings.Join(st.actions(p.ID), ","); got != c.moves {
				t.Fatalf("moves = %q, want %q", got, c.moves)
			}
		})
	}
}

// TestOlderReviewIsNotLost: a line comment, then a thread reply or a
// draft, before the next tick. The line comment still moves the PR.
func TestOlderReviewIsNotLost(t *testing.T) {
	for _, later := range []string{"reply", "draft"} {
		t.Run(later, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p, n := tracked(t, st, gh, "reviewing")
			comments(reviewAt(n, true, "COMMENTED", "a", ago(2*time.Hour), ""), 1, false)
			if later == "reply" {
				comments(reviewAt(n, true, "COMMENTED", "a", ago(time.Hour), ""), 1, true)
			} else {
				reviewAt(n, true, "PENDING", "a", ago(time.Hour), "")
			}
			e.RunNow(context.Background())
			wantMoves(t, st, p.ID, "comment", "waiting_on_author")
		})
	}
}

// TestOldReviewOutsideRecentIsAReply: a review with no summary that is not
// among the last 20 COMMENTED reviews is treated as a reply: sync cannot
// tell, and must not invent a move.
func TestOldReviewOutsideRecentIsAReply(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "reviewing")
	reviewAt(n, true, "COMMENTED", "a", ago(time.Hour), "")
	n["recent"] = map[string]any{"nodes": []any{}}
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "", "reviewing")
}

// TestOwnPRNotMoved: reviews by the viewer on a PR they wrote move nothing.
func TestOwnPRNotMoved(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "reviewing")
	n["author"] = map[string]any{"login": "Me"}
	reviewedBy(n, true, "COMMENTED", "a")
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "", "reviewing")
}

// TestRequestRemovedRules: a removal drops a queued PR only if the viewer
// has not reviewed and was not asked again after it.
func TestRequestRemovedRules(t *testing.T) {
	cases := []struct {
		name  string
		setup func(n map[string]any)
		moves string
		final string
	}{
		{"reviewed earlier", func(n map[string]any) {
			reviewAt(n, true, "COMMENTED", "a", ago(10*time.Hour), "Notes") // before the mark
			timeline(n, "rm", "me", false, ago(time.Hour))
		}, "", "queued"},
		{"asked again after", func(n map[string]any) {
			timeline(n, "rm", "me", false, ago(2*time.Hour))
			timeline(n, "req", "me", false, ago(time.Hour))
		}, "", "queued"},
		{"someone else removed", func(n map[string]any) {
			timeline(n, "rm", "bob", false, ago(time.Hour))
		}, "", "queued"},
		{"team removed", func(n map[string]any) {
			timeline(n, "rm", "core", true, ago(time.Hour))
		}, "", "queued"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p, n := tracked(t, st, gh, "queued")
			c.setup(n)
			e.RunNow(context.Background())
			wantMoves(t, st, p.ID, c.moves, c.final)
		})
	}
}

// TestWhoseRequestCounts: only a request that names the viewer resumes. A
// request to someone else or to a team never does: code owner rules add
// teams on their own.
func TestWhoseRequestCounts(t *testing.T) {
	cases := []struct {
		name  string
		setup func(n map[string]any)
		moves string
	}{
		{"other person", func(n map[string]any) { timeline(n, "req", "bob", false, ago(time.Hour)) }, ""},
		{"team only", func(n map[string]any) { timeline(n, "req", "core", true, ago(time.Hour)) }, ""},
		{"viewer", func(n map[string]any) { timeline(n, "req", "me", false, ago(time.Hour)) }, "resume"},
		{"team, viewer named before", func(n map[string]any) {
			timeline(n, "req", "me", false, ago(10*time.Hour))
			timeline(n, "req", "core", true, ago(time.Hour))
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p, n := tracked(t, st, gh, "waiting_on_author")
			c.setup(n)
			e.RunNow(context.Background())
			if got := strings.Join(st.actions(p.ID), ","); got != c.moves {
				t.Fatalf("moves = %q, want %q", got, c.moves)
			}
		})
	}
}

// TestReopen: a done or dropped PR comes back only for a request made
// after the mark and after the user's own close.
func TestReopen(t *testing.T) {
	ctx := context.Background()

	// Dropped by hand while still requested: the old request is no reason
	// to bring it back, on this tick or later ones.
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "queued")
	timeline(n, "req", "me", false, ago(time.Hour))
	gh.requested = []map[string]any{n}
	st.MoveWithData(p.ID, "drop", "", nil)
	e.RunNow(ctx)
	e.RunNow(ctx)
	wantMoves(t, st, p.ID, "drop", "dropped")

	// The author asks again after the drop: reopened, once.
	timeline(n, "req", "me", false, time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z"))
	if s := e.RunNow(ctx); s.Tracked != 1 {
		t.Fatalf("status = %+v", s)
	}
	wantMoves(t, st, p.ID, "drop,reopen", "queued")
	if m := st.moves[1]; m.Data["source"] != "github" || m.Data["github_event"] != evRerequested {
		t.Fatalf("reopen data = %v", m.Data)
	}
	e.RunNow(ctx)
	wantMoves(t, st, p.ID, "drop,reopen", "queued")

	// Dropped by hand, then a team is requested: it stays dropped.
	e, st, gh, _ = newEngine(t)
	p, n = tracked(t, st, gh, "queued")
	timeline(n, "req", "me", false, ago(time.Hour))
	gh.requested = []map[string]any{n}
	st.MoveWithData(p.ID, "drop", "", nil)
	timeline(n, "req", "security", true, time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z"))
	e.RunNow(ctx)
	wantMoves(t, st, p.ID, "drop", "dropped")

	// Dropped by sync (request removed), then requested again: reopened.
	e, st, gh, _ = newEngine(t)
	p, n = tracked(t, st, gh, "queued")
	timeline(n, "rm", "me", false, ago(2*time.Hour))
	e.RunNow(ctx)
	wantMoves(t, st, p.ID, "drop", "dropped")
	timeline(n, "req", "me", false, ago(time.Hour))
	gh.requested = []map[string]any{n}
	e.RunNow(ctx)
	wantMoves(t, st, p.ID, "drop,reopen", "queued")
}

// TestSameSecondEventNotLost: a review in the same second as the fetch,
// after GitHub's answer, must not fall behind the mark.
func TestSameSecondEventNotLost(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p, n := tracked(t, st, gh, "reviewing")
	// GitHub's clock (the Date header) is t0; the PR changed this second.
	t0 := time.Now().UTC().Truncate(time.Second)
	now := t0.Format("2006-01-02T15:04:05Z")
	gh.header = http.Header{"Date": {t0.Format(http.TimeFormat)}}
	// A request a second earlier makes the tick save a mark (a no-op move
	// while reviewing); then something else changed the PR this second.
	timeline(n, "req", "me", false, t0.Add(-time.Second).Format("2006-01-02T15:04:05Z"))
	n["updatedAt"] = now
	e.RunNow(context.Background())
	if m := st.get(p.ID).SyncedAt; m == nil || !newer(now, *m) {
		t.Fatalf("mark = %v, want before %s", m, now)
	}
	// The review lands in the same second, after the fetch. The next
	// fetch is in a later second.
	reviewAt(n, true, "COMMENTED", "a", now, "Notes")
	gh.header = http.Header{"Date": {t0.Add(time.Second).Format(http.TimeFormat)}}
	e.RunNow(context.Background())
	wantMoves(t, st, p.ID, "comment", "waiting_on_author")
}

func TestSafeMark(t *testing.T) {
	cases := []struct{ u, now, want string }{
		{"2026-12-08T10:00:00Z", "2026-12-08T10:00:01Z", "2026-12-08T10:00:00Z"},
		{"2026-12-08T10:00:00Z", "2026-12-08T10:00:00Z", "2026-12-08T09:59:59Z"},
		{"2026-12-08T10:00:05Z", "2026-12-08T10:00:00Z", "2026-12-08T10:00:04Z"}, // clocks disagree
		{"", "2026-12-08T10:00:00Z", ""},
	}
	for _, c := range cases {
		if got := safeMark(c.u, c.now); got != c.want {
			t.Errorf("safeMark(%q, %q) = %q, want %q", c.u, c.now, got, c.want)
		}
	}
}
