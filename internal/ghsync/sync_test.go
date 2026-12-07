package ghsync

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAddsRequestedPR(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	requested := ago(3 * time.Hour)
	n := gh.pr("PR_1", "acme/api", 481, "OPEN")
	n["timelineItems"] = map[string]any{"nodes": []any{
		map[string]any{"createdAt": ago(5 * time.Hour), "requestedReviewer": map[string]any{"login": "bob"}},
		map[string]any{"createdAt": requested, "requestedReviewer": map[string]any{"login": "me"}},
		map[string]any{"createdAt": ago(time.Hour), "requestedReviewer": map[string]any{"slug": "team"}},
	}}
	gh.requested = []map[string]any{n}

	s := e.RunNow(context.Background())
	if s.Code != CodeOK || s.State != "ok" || s.Added != 1 || s.Tracked != 1 {
		t.Fatalf("status = %+v", s)
	}
	if st.count() != 1 {
		t.Fatalf("store has %d PRs, want 1", st.count())
	}
	p := st.get(1)
	if p.Link != "https://github.com/acme/api/pull/481" || p.Repo != "acme/api" || *p.Number != 481 ||
		p.Title != "Title of PR_1" || p.Requester != "alice" || p.Source != "github" ||
		p.RemoteID == nil || *p.RemoteID != "PR_1" || p.CreatedAt != requested {
		t.Fatalf("added PR = %+v", p)
	}
	if s.LastRun == nil || s.NextRun == nil {
		t.Fatalf("want last and next run, got %+v", s)
	}
	if len(st.runs) != 1 || st.runs[0].Code != CodeOK || st.runs[0].Added != 1 || st.runs[0].RateRemaining == nil {
		t.Fatalf("runs = %+v", st.runs)
	}
	if gh.requests() != 1 {
		t.Fatalf("one tick sent %d requests, want 1", gh.requests())
	}

	// A second tick finds it already there: no add, no writes.
	sets := st.syncSets
	s = e.RunNow(context.Background())
	if s.Added != 0 || st.count() != 1 || st.syncSets != sets {
		t.Fatalf("second run: status %+v, %d PRs, %d writes", s, st.count(), st.syncSets-sets)
	}
}

func TestFilesLinkIsNotDuplicated(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	// Added by hand before sync existed, as a /files link with odd case.
	st.put("https://github.com/acme/api/pull/5/files", "Acme/API", 5, "queued", ago(time.Hour))
	gh.requested = []map[string]any{gh.pr("PR_5", "acme/api", 5, "OPEN")}

	s := e.RunNow(context.Background())
	if s.Code != CodeOK || s.Added != 0 || s.Tracked != 1 {
		t.Fatalf("status = %+v", s)
	}
	if st.count() != 1 {
		t.Fatalf("store has %d PRs, want 1", st.count())
	}
	if p := st.get(1); p.RemoteID == nil || *p.RemoteID != "PR_5" || p.SyncedAt == nil {
		t.Fatalf("remote ID not backfilled: %+v", p)
	}
	if !strings.Contains(gh.queries[0], "l0: repository(") {
		t.Fatalf("want a lookup by owner/name/number in the first request:\n%s", gh.queries[0])
	}
}

func TestClosedWithoutReviewDrops(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p := st.put("https://github.com/acme/api/pull/7", "acme/api", 7, "reviewing", ago(2*time.Hour))
	n := gh.pr("PR_7", "acme/api", 7, "CLOSED")
	n["closedAt"] = ago(time.Hour)
	// Someone else reviewed; the viewer did not.
	reviewedBy(n, false, "APPROVED", "abc")

	s := e.RunNow(context.Background())
	if got := st.actions(p.ID); len(got) != 1 || got[0] != "drop" {
		t.Fatalf("moves = %v, want [drop]", got)
	}
	if st.get(p.ID).Status != "dropped" || s.Tracked != 0 {
		t.Fatalf("status %s, tracked %d", st.get(p.ID).Status, s.Tracked)
	}
	if d := st.moves[0].Data; d["source"] != "github" || d["github_state"] != "closed" {
		t.Fatalf("event data = %v", d)
	}
}

func TestClosedAfterReviewCompletes(t *testing.T) {
	cases := []struct {
		from  string
		state string
		want  []string
	}{
		{"queued", "MERGED", []string{"pick", "done"}},
		{"reviewing", "CLOSED", []string{"done"}},
		{"waiting_on_author", "MERGED", []string{"done"}},
	}
	for _, c := range cases {
		t.Run(c.from, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p := st.put("https://github.com/acme/api/pull/8", "acme/api", 8, c.from, ago(3*time.Hour))
			n := gh.pr("PR_8", "acme/api", 8, c.state)
			n["closedAt"] = ago(time.Hour)
			if c.state == "MERGED" {
				n["mergedAt"] = ago(time.Hour)
			}
			reviewedBy(n, true, "COMMENTED", "sha1")

			e.RunNow(context.Background())
			if got := st.actions(p.ID); strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("moves = %v, want %v", got, c.want)
			}
			got := st.get(p.ID)
			if got.Status != "done" || got.LastReviewSHA == nil || *got.LastReviewSHA != "sha1" {
				t.Fatalf("PR = %+v", got)
			}
			for _, m := range st.moves {
				if m.Data["source"] != "github" {
					t.Fatalf("move %s has data %v", m.Action, m.Data)
				}
			}
		})
	}
}

func TestPendingReviewDoesNotCount(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	p := st.put("https://github.com/acme/api/pull/9", "acme/api", 9, "reviewing", ago(3*time.Hour))
	n := gh.pr("PR_9", "acme/api", 9, "CLOSED")
	n["closedAt"] = ago(time.Hour)
	reviewedBy(n, true, "PENDING", "sha")
	e.RunNow(context.Background())
	if got := st.actions(p.ID); len(got) != 1 || got[0] != "drop" {
		t.Fatalf("moves = %v, want [drop]", got)
	}
}

func TestStaleFetchDoesNotUndoManualMove(t *testing.T) {
	t.Run("reopened after sync closed it", func(t *testing.T) {
		e, st, gh, _ := newEngine(t)
		p := st.put("https://github.com/acme/api/pull/10", "acme/api", 10, "reviewing", ago(5*time.Hour))
		n := gh.pr("PR_10", "acme/api", 10, "CLOSED")
		n["closedAt"] = ago(4 * time.Hour)
		e.RunNow(context.Background()) // sync drops it
		if st.get(p.ID).Status != "dropped" {
			t.Fatalf("first run should drop, got %s", st.get(p.ID).Status)
		}
		// The user reopens it; GitHub still says closed, as before.
		if _, err := st.MoveWithData(p.ID, "reopen", "", nil); err != nil {
			t.Fatal(err)
		}
		e.RunNow(context.Background())
		e.RunNow(context.Background())
		if got := st.get(p.ID).Status; got != "queued" {
			t.Fatalf("sync undid the reopen: status %s, moves %v", got, st.actions(p.ID))
		}
	})

	t.Run("picked after a close sync had not seen", func(t *testing.T) {
		e, st, gh, _ := newEngine(t)
		// Closed on GitHub an hour ago; the user picked it since.
		p := st.put("https://github.com/acme/api/pull/11", "acme/api", 11, "reviewing", ago(10*time.Minute))
		n := gh.pr("PR_11", "acme/api", 11, "CLOSED")
		n["closedAt"] = ago(time.Hour)
		e.RunNow(context.Background())
		if got := st.actions(p.ID); len(got) != 0 {
			t.Fatalf("moves = %v, want none", got)
		}
	})

	t.Run("moved while the fetch was in flight", func(t *testing.T) {
		e, st, gh, logs := newEngine(t)
		p := st.put("https://github.com/acme/api/pull/12", "acme/api", 12, "waiting_on_author", ago(3*time.Hour))
		n := gh.pr("PR_12", "acme/api", 12, "CLOSED")
		n["closedAt"] = ago(time.Hour)
		reviewedBy(n, true, "APPROVED", "sha")
		// The user resumes it from the dashboard while GitHub is answering.
		// done would still be allowed, so only re-reading the PR after the
		// fetch keeps sync from acting on a close the user has seen.
		gh.onRequest = func() { st.MoveWithData(p.ID, "resume", "", nil) }
		s := e.RunNow(context.Background())
		if got := st.actions(p.ID); len(got) != 1 || got[0] != "resume" {
			t.Fatalf("moves = %v, want only the user's resume", got)
		}
		if s.Code != CodeOK || logs.String() != "" {
			t.Fatalf("want a quiet skip, got %+v, logs %q", s, logs.String())
		}
	})
}

func TestNodesBatchedAndSearchPaged(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	for i := int64(1); i <= 150; i++ {
		p := st.put("https://github.com/acme/api/pull/"+itoa64(i), "acme/api", i, "queued", ago(time.Hour))
		id := "N" + itoa64(i)
		st.SetSyncFields(p.ID, &id, nil, ago(time.Hour))
		gh.pr(id, "acme/api", i, "OPEN")
	}
	for i := int64(200); i < 205; i++ {
		gh.requested = append(gh.requested, gh.pr("N"+itoa64(i), "acme/web", i, "OPEN"))
	}
	gh.pageSize = 3
	s := e.RunNow(context.Background())
	if s.Code != CodeOK || s.Added != 5 || s.Tracked != 155 {
		t.Fatalf("status = %+v", s)
	}
	// Request 1: viewer, search page 1, 100 IDs. Request 2: search page 2, 50 IDs.
	if gh.requests() != 2 {
		t.Fatalf("%d requests, want 2", gh.requests())
	}
	if ids := gh.vars[0]["ids"].([]any); len(ids) != 100 {
		t.Fatalf("first batch has %d IDs", len(ids))
	}
	if gh.vars[1]["after"] != "c3" || len(gh.vars[1]["ids"].([]any)) != 50 {
		t.Fatalf("second request vars = %v", gh.vars[1])
	}
}

func TestPartialSSOKeepsOtherOrgsSyncing(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	st.put("https://github.com/locked/repo/pull/1", "locked/repo", 1, "queued", ago(time.Hour))
	gh.requested = []map[string]any{gh.pr("PR_OK", "open/repo", 2, "OPEN")}
	gh.partial = []gqlError{{Type: "FORBIDDEN", Message: "Resource protected by organization SAML enforcement."}}
	gh.header = map[string][]string{"X-Github-Sso": {"partial-results; organizations=123"}}

	s := e.RunNow(context.Background())
	if s.Code != CodeSSORequired || s.State != "warn" || s.Fix == nil || s.Fix.URL != ssoDocsURL {
		t.Fatalf("status = %+v", s)
	}
	if s.Added != 1 || st.count() != 2 {
		t.Fatalf("other orgs should still sync: added %d, %d PRs", s.Added, st.count())
	}
}
