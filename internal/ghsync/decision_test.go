package ghsync

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestDecisionTable is the full phase 1 table: what sync does to a PR in
// the queue for each GitHub state, starting from each prq status.
func TestDecisionTable(t *testing.T) {
	cases := []struct {
		name     string
		status   string // in prq
		ghState  string // OPEN, CLOSED or MERGED
		reviewed bool   // the viewer submitted a review
		want     []string
		final    string
	}{
		{"open, queued", "queued", "OPEN", false, nil, "queued"},
		{"open, reviewed, waiting", "waiting_on_author", "OPEN", true, nil, "waiting_on_author"},
		{"merged after review, queued", "queued", "MERGED", true, []string{"pick", "done"}, "done"},
		{"merged after review, reviewing", "reviewing", "MERGED", true, []string{"done"}, "done"},
		{"merged after review, waiting", "waiting_on_author", "MERGED", true, []string{"done"}, "done"},
		{"merged without review, queued", "queued", "MERGED", false, []string{"drop"}, "dropped"},
		{"merged without review, reviewing", "reviewing", "MERGED", false, []string{"drop"}, "dropped"},
		{"closed after review, reviewing", "reviewing", "CLOSED", true, []string{"done"}, "done"},
		{"closed while queued with a review", "queued", "CLOSED", true, []string{"pick", "done"}, "done"},
		{"closed without review, queued", "queued", "CLOSED", false, []string{"drop"}, "dropped"},
		{"closed without review, waiting", "waiting_on_author", "CLOSED", false, []string{"drop"}, "dropped"},
		// The user already finished or dropped it: not tracked, left alone.
		{"user marked it done", "done", "MERGED", true, nil, "done"},
		{"user dropped it", "dropped", "CLOSED", false, nil, "dropped"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, c.status, ago(5*time.Hour))
			id := "PR_1"
			st.SetSyncFields(p.ID, &id, nil, ago(5*time.Hour))
			n := gh.pr(id, "acme/api", 1, "OPEN")
			if c.reviewed {
				reviewedBy(n, true, "COMMENTED", "sha")
			}
			if c.ghState != "OPEN" {
				closeAt(n, c.ghState, ago(time.Hour))
			}
			e.RunNow(context.Background())
			if got := st.actions(p.ID); strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("moves = %v, want %v", got, c.want)
			}
			if got := st.get(p.ID).Status; got != c.final {
				t.Fatalf("status = %s, want %s", got, c.final)
			}
			for _, m := range st.moves {
				if m.Data["source"] != "github" || m.Data["github_state"] != strings.ToLower(c.ghState) {
					t.Fatalf("move %s data = %v", m.Action, m.Data)
				}
			}
		})
	}
}

// TestScenarioRequestToDone runs ticks against the fake GitHub as a PR
// goes from review requested to merged.
func TestScenarioRequestToDone(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	ctx := context.Background()
	n := gh.pr("PR_S", "acme/api", 42, "OPEN")
	requested := ago(2 * time.Hour)
	n["timelineItems"] = map[string]any{"nodes": []any{map[string]any{"createdAt": requested, "requestedReviewer": map[string]any{"login": "me"}}}}

	// Tick 1: review requested, so it is added.
	gh.requested = []map[string]any{n}
	if s := e.RunNow(ctx); s.Added != 1 || s.Tracked != 1 {
		t.Fatalf("tick 1: %+v", s)
	}
	p := st.get(1)
	if p.Source != "github" || p.Status != "queued" || p.CreatedAt != requested {
		t.Fatalf("tick 1 PR: %+v", p)
	}

	// Tick 2: nothing changed: no writes, no moves.
	sets := st.syncSets
	if s := e.RunNow(ctx); s.Added != 0 || st.syncSets != sets || len(st.moves) != 0 {
		t.Fatalf("tick 2: %+v, %d writes", s, st.syncSets-sets)
	}

	// Tick 3: the user reviews on GitHub; the request goes away. Phase 1
	// makes no move but keeps the review's commit for phase 2.
	gh.requested = nil
	reviewedBy(n, true, "CHANGES_REQUESTED", "abc123")
	n["updatedAt"] = ago(time.Hour)
	e.RunNow(ctx)
	if p := st.get(1); len(st.moves) != 0 || p.LastReviewSHA == nil || *p.LastReviewSHA != "abc123" {
		t.Fatalf("tick 3: moves %v, PR %+v", st.moves, p)
	}

	// Tick 4: merged. Still queued in prq, so pick, then done.
	closeAt(n, "MERGED", ago(time.Minute))
	if s := e.RunNow(ctx); s.Tracked != 0 {
		t.Fatalf("tick 4: %+v", s)
	}
	if got := st.actions(1); strings.Join(got, ",") != "pick,done" {
		t.Fatalf("moves = %v", got)
	}
	for _, m := range st.moves {
		if m.Data["source"] != "github" || m.Data["github_state"] != "merged" || m.Data["github_at"] == nil {
			t.Fatalf("event data = %v", m.Data)
		}
	}

	// Tick 5: nothing more to do.
	e.RunNow(ctx)
	if len(st.moves) != 2 || len(st.runs) != 5 {
		t.Fatalf("moves %d, runs %d", len(st.moves), len(st.runs))
	}
	for _, r := range st.runs {
		if r.Code != CodeOK {
			t.Fatalf("run = %+v", r)
		}
	}
}
