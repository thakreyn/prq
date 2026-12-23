package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return now }
	t.Cleanup(func() { st.Close() })
	return st
}

func mustCreate(t *testing.T, st *Store, in NewPR) *PR {
	t.Helper()
	pr, err := st.CreatePR(in)
	if err != nil {
		t.Fatalf("create %s: %v", in.Link, err)
	}
	return pr
}

func eventData(t *testing.T, st *Store, prID int64, typ string) map[string]any {
	t.Helper()
	evs, err := st.ListEvents(EventFilter{PRID: prID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == typ {
			var m map[string]any
			if err := json.Unmarshal(e.Data, &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	t.Fatalf("PR %d has no %s event", prID, typ)
	return nil
}

func TestFindByRepoNumber(t *testing.T) {
	st := newStore(t)
	gitlab := mustCreate(t, st, NewPR{Link: "https://gitlab.com/acme/shop/-/merge_requests/481"})
	files := mustCreate(t, st, NewPR{Link: "https://github.com/Acme/Shop/pull/481/files"})
	mustCreate(t, st, NewPR{Link: "http://github.com/acme/shop/pull/481"}) // a second, later copy
	mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/482"})
	if gitlab.Repo != "acme/shop" || *gitlab.Number != 481 {
		t.Fatalf("gitlab link parsed as %q %v", gitlab.Repo, gitlab.Number)
	}

	for _, c := range []struct{ host, repo string }{
		{"github.com", "acme/shop"}, {"GitHub.com", "ACME/shop"}, {"www.github.com", "Acme/Shop"},
	} {
		got, err := st.FindByRepoNumber(c.host, c.repo, 481)
		if err != nil || got.ID != files.ID {
			t.Errorf("FindByRepoNumber(%q, %q) = %+v, %v; want PR %d", c.host, c.repo, got, err, files.ID)
		}
	}

	// The http:// copy matches too, when it is the only one.
	if err := st.DeletePR(files.ID); err != nil {
		t.Fatal(err)
	}
	got, err := st.FindByRepoNumber("github.com", "acme/shop", 481)
	if err != nil || got.Link != "http://github.com/acme/shop/pull/481" {
		t.Fatalf("http link: %+v, %v", got, err)
	}

	got, err = st.FindByRepoNumber("gitlab.com", "acme/shop", 481)
	if err != nil || got.ID != gitlab.ID {
		t.Fatalf("gitlab: %+v, %v", got, err)
	}
	for _, c := range []struct {
		host, repo string
		n          int64
	}{
		{"bitbucket.org", "acme/shop", 481}, {"github.com", "acme/other", 481}, {"github.com", "acme/shop", 999},
	} {
		if _, err := st.FindByRepoNumber(c.host, c.repo, c.n); !errors.Is(err, ErrNotFound) {
			t.Errorf("FindByRepoNumber(%q, %q, %d): %v, want ErrNotFound", c.host, c.repo, c.n, err)
		}
	}
	// Repo and number come from the link, not from columns a person can
	// override on add or by PATCH.
	renamed := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/7/files", Repo: ptr("shop-frontend")})
	got, err = st.FindByRepoNumber("github.com", "acme/shop", 7)
	if err != nil || got.ID != renamed.ID {
		t.Fatalf("overridden repo: %+v, %v", got, err)
	}
	patched := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/8"})
	if _, err := st.UpdatePR(patched.ID, Patch{SetNumber: true, Number: ptr(int64(80)), Repo: ptr("other")}); err != nil {
		t.Fatal(err)
	}
	if got, err = st.FindByRepoNumber("github.com", "acme/shop", 8); err != nil || got.ID != patched.ID {
		t.Fatalf("patched repo and number: %+v, %v", got, err)
	}
	if _, err = st.FindByRepoNumber("github.com", "other", 80); !errors.Is(err, ErrNotFound) {
		t.Fatalf("matched on overridden columns: %v", err)
	}
	// "/48" is in ".../pull/481": the prefilter keeps it, the parsed link rejects it.
	if _, err = st.FindByRepoNumber("github.com", "acme/shop", 48); !errors.Is(err, ErrNotFound) {
		t.Fatalf("number prefix matched: %v", err)
	}

	// A GitLab link alone never matches a GitHub lookup.
	st2 := newStore(t)
	mustCreate(t, st2, NewPR{Link: "https://gitlab.com/acme/shop/-/merge_requests/481"})
	if _, err := st2.FindByRepoNumber("github.com", "acme/shop", 481); !errors.Is(err, ErrNotFound) {
		t.Fatalf("gitlab link matched github.com: %v", err)
	}
}

func TestListTrackedGitHub(t *testing.T) {
	st := newStore(t)
	queued := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/1"})
	reviewing := mustCreate(t, st, NewPR{Link: "github.com/acme/shop/pull/2"})
	waiting := mustCreate(t, st, NewPR{Link: "https://www.github.com/acme/shop/pull/3"})
	done := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/4"})
	dropped := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/5"})
	mustCreate(t, st, NewPR{Link: "https://gitlab.com/acme/shop/-/merge_requests/6"})
	mustCreate(t, st, NewPR{Link: "https://example.com/review/7"})
	for _, m := range []struct {
		id      int64
		actions []string
	}{
		{reviewing.ID, []string{"pick"}},
		{waiting.ID, []string{"pick", "comment"}},
		{done.ID, []string{"pick", "done"}},
		{dropped.ID, []string{"drop"}},
	} {
		for _, a := range m.actions {
			if _, err := st.Move(m.id, a, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := st.ListTrackedGitHub()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, p := range got {
		ids[p.ID] = true
	}
	if len(got) != 3 || !ids[queued.ID] || !ids[reviewing.ID] || !ids[waiting.ID] {
		t.Fatalf("tracked = %v", ids)
	}
}

func TestMoveWithData(t *testing.T) {
	st := newStore(t)
	pr := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/1"})

	if _, err := st.Move(pr.ID, "pick", "by hand"); err != nil {
		t.Fatal(err)
	}
	if d := eventData(t, st, pr.ID, "picked"); len(d) != 0 {
		t.Fatalf("Move stored data %v, want {}", d)
	}
	out, err := st.MoveWithData(pr.ID, "comment", "", map[string]any{"source": "github", "review_id": "R_1"})
	if err != nil || out.Status != "waiting_on_author" {
		t.Fatalf("MoveWithData: %+v, %v", out, err)
	}
	if d := eventData(t, st, pr.ID, "commented"); d["source"] != "github" || d["review_id"] != "R_1" {
		t.Fatalf("event data = %v", d)
	}
	if _, err := st.MoveWithData(pr.ID, "pick", "", map[string]any{"source": "github"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("forbidden move: %v, want ErrConflict", err)
	}
}

func TestCreatePRFromSync(t *testing.T) {
	st := newStore(t)
	pr := mustCreate(t, st, NewPR{
		Link:      "https://github.com/acme/shop/pull/9",
		RemoteID:  ptr("PR_kwDO9"),
		Source:    "github",
		CreatedAt: "2026-10-27T08:30:00+02:00",
	})
	if pr.CreatedAt != "2026-10-27T06:30:00Z" || pr.UpdatedAt != "2026-10-28T12:00:00Z" {
		t.Fatalf("times: created %s updated %s", pr.CreatedAt, pr.UpdatedAt)
	}
	if pr.RemoteID == nil || *pr.RemoteID != "PR_kwDO9" {
		t.Fatalf("remote_id = %v", pr.RemoteID)
	}
	d := eventData(t, st, pr.ID, "added")
	if d["source"] != "github" || d["link"] != pr.Link {
		t.Fatalf("added data = %v", d)
	}
	// The event stays at now, so agents polling /api/events?since= see it.
	evs, _ := st.ListEvents(EventFilter{PRID: pr.ID})
	if evs[0].CreatedAt != "2026-10-28T12:00:00Z" {
		t.Fatalf("added event at %s, want now", evs[0].CreatedAt)
	}
	// A request time in the future (clock skew) is clamped to now.
	future := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/13", CreatedAt: "2026-10-29T00:00:00Z"})
	if future.CreatedAt != "2026-10-28T12:00:00Z" {
		t.Fatalf("future created_at = %s, want now", future.CreatedAt)
	}

	// A person's add is unchanged: no source, created now.
	manual := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/10"})
	if _, ok := eventData(t, st, manual.ID, "added")["source"]; ok || manual.CreatedAt != "2026-10-28T12:00:00Z" {
		t.Fatalf("manual add: %+v", manual)
	}

	if _, err := st.CreatePR(NewPR{Link: "https://github.com/acme/shop/pull/11", RemoteID: ptr("PR_kwDO9")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate remote id: %v, want ErrConflict", err)
	}
	if _, err := st.CreatePR(NewPR{Link: "https://github.com/acme/shop/pull/12", CreatedAt: "yesterday"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad created_at: %v, want ErrInvalid", err)
	}
}

func TestSetSyncFields(t *testing.T) {
	st := newStore(t)
	pr := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/1"})
	other := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/2"})
	evs, _ := st.ListEvents(EventFilter{PRID: pr.ID})

	if err := st.SetSyncFields(pr.ID, ptr("PR_1"), ptr("abc"), "2026-10-28T13:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSyncFields(pr.ID, nil, nil, "2026-10-28T14:00:00Z"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetPR(pr.ID)
	if *got.RemoteID != "PR_1" || *got.LastReviewSHA != "abc" || *got.SyncedAt != "2026-10-28T14:00:00Z" {
		t.Fatalf("sync fields: %v %v %v", *got.RemoteID, *got.LastReviewSHA, *got.SyncedAt)
	}
	if got.UpdatedAt != pr.UpdatedAt {
		t.Fatalf("updated_at changed: %s -> %s", pr.UpdatedAt, got.UpdatedAt)
	}
	if after, _ := st.ListEvents(EventFilter{PRID: pr.ID}); len(after) != len(evs) {
		t.Fatalf("SetSyncFields wrote %d events", len(after)-len(evs))
	}
	// "" is like nil: stored as '' it would clash on the unique index.
	for _, id := range []int64{pr.ID, other.ID, other.ID} {
		if err := st.SetSyncFields(id, ptr(""), ptr(""), ""); err != nil {
			t.Fatalf("empty fields on PR %d: %v", id, err)
		}
	}
	if got, _ := st.GetPR(pr.ID); *got.RemoteID != "PR_1" || *got.LastReviewSHA != "abc" {
		t.Fatalf("empty values changed fields: %v %v", *got.RemoteID, *got.LastReviewSHA)
	}
	if got, _ := st.GetPR(other.ID); got.RemoteID != nil {
		t.Fatalf("empty remote id stored as %q", *got.RemoteID)
	}
	if err := st.SetSyncFields(other.ID, ptr("PR_1"), nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("taken remote id: %v, want ErrConflict", err)
	}
	if err := st.SetSyncFields(999, nil, nil, "2026-10-28T14:00:00Z"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing PR: %v, want ErrNotFound", err)
	}
}

func TestSyncRuns(t *testing.T) {
	st := newStore(t)
	if r, err := st.LastSyncRun(); r != nil || err != nil {
		t.Fatalf("empty: %v, %v", r, err)
	}
	if err := st.RecordSyncRun(SyncRun{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no code: %v", err)
	}
	for i := 0; i < keepSyncRuns+20; i++ {
		r := SyncRun{
			StartedAt:  fmt.Sprintf("2026-10-28T12:%02d:00Z", i%60),
			FinishedAt: fmt.Sprintf("2026-10-28T12:%02d:01Z", i%60),
			Code:       "ok",
			Added:      i,
		}
		if i == keepSyncRuns+19 {
			r.Code, r.Error, r.RateRemaining = "offline", "dial tcp: timeout", ptr(4999)
		}
		if err := st.RecordSyncRun(r); err != nil {
			t.Fatal(err)
		}
	}
	var n, minAdded int
	if err := st.db.QueryRow(`SELECT count(*), min(added) FROM sync_runs`).Scan(&n, &minAdded); err != nil {
		t.Fatal(err)
	}
	if n != keepSyncRuns || minAdded != 20 {
		t.Fatalf("kept %d rows from added=%d, want %d from 20", n, minAdded, keepSyncRuns)
	}
	r, err := st.LastSyncRun()
	if err != nil || r.Code != "offline" || r.Error != "dial tcp: timeout" || r.Added != keepSyncRuns+19 ||
		r.RateRemaining == nil || *r.RateRemaining != 4999 {
		t.Fatalf("last run: %+v, %v", r, err)
	}
}

// A forbidden move, as sync may attempt after a stale fetch, writes nothing.
func TestMoveWithDataForbiddenWritesNoEvent(t *testing.T) {
	st := newStore(t)
	pr := mustCreate(t, st, NewPR{Link: "https://github.com/acme/shop/pull/1"})
	if _, err := st.MoveWithData(pr.ID, "done", "", map[string]any{"source": "github"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued to done: %v, want ErrConflict", err)
	}
	if evs, _ := st.ListEvents(EventFilter{PRID: pr.ID}); len(evs) != 1 {
		t.Fatalf("events after a forbidden move = %d, want 1 (added)", len(evs))
	}
}

// TestLastManualMoves: only state moves sync did not make count, and only
// for the PRs asked for.
func TestLastManualMoves(t *testing.T) {
	st := newStore(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	at := func(m int) { t2 := now.Add(time.Duration(m) * time.Minute); st.Now = func() time.Time { return t2 } }
	a := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/1"})
	b := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/2"})
	c := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/3"})

	at(1)
	if _, err := st.Move(a.ID, "pick", ""); err != nil {
		t.Fatal(err)
	}
	at(2) // a sync move later on: does not count
	if _, err := st.MoveWithData(a.ID, "comment", "", map[string]any{"source": "github"}); err != nil {
		t.Fatal(err)
	}
	at(3) // an agent's move through the API, with other data: counts
	if _, err := st.MoveWithData(b.ID, "drop", "", map[string]any{"by": "agent"}); err != nil {
		t.Fatal(err)
	}
	at(4) // an edit, not a move: does not count
	p := 0
	if _, err := st.UpdatePR(c.ID, Patch{Priority: &p}); err != nil {
		t.Fatal(err)
	}

	got, err := st.LastManualMoves(a.ID, b.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{a.ID: "2026-10-28T12:01:00Z", b.ID: "2026-10-28T12:03:00Z"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got, err = st.LastManualMoves(b.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[b.ID] != want[b.ID] {
		t.Fatalf("for b and c: got %v", got)
	}
}

// TestListApprovedGitHub: only github.com PRs whose latest done was sync
// acting on an approval, not before since.
func TestListApprovedGitHub(t *testing.T) {
	st := newStore(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return now }
	approved := map[string]any{"source": "github", "github_event": "review_approved"}
	merged := map[string]any{"source": "github", "github_event": "merged"}
	finish := func(link string, data map[string]any) *PR {
		pr := mustCreate(t, st, NewPR{Link: link})
		for _, a := range []string{"pick", "done"} {
			if _, err := st.MoveWithData(pr.ID, a, "", data); err != nil {
				t.Fatal(err)
			}
		}
		return pr
	}
	finish("https://github.com/acme/api/pull/1", approved) // an hour before since
	now = now.Add(time.Hour)
	since := now.Format(TimeFormat)
	want := finish("https://github.com/acme/api/pull/2", approved)
	finish("https://github.com/acme/api/pull/3", merged)
	finish("https://github.com/acme/api/pull/4", nil)
	finish("https://gitlab.com/acme/api/-/merge_requests/5", approved)
	again := finish("https://github.com/acme/api/pull/6", approved)
	for _, a := range []string{"reopen", "pick", "done"} { // then finished by hand
		if _, err := st.Move(again.ID, a, ""); err != nil {
			t.Fatal(err)
		}
	}
	back := finish("https://github.com/acme/api/pull/7", approved)
	if _, err := st.Move(back.ID, "reopen", ""); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListApprovedGitHub(since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != want.ID {
		t.Fatalf("got %d PRs %+v, want only PR %d", len(got), got, want.ID)
	}
}

// TestLastManualReopens: only the user's reopens count, not sync's and not
// other moves.
func TestLastManualReopens(t *testing.T) {
	st := newStore(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	a := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/1"})
	b := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/2"})
	github := map[string]any{"source": "github"}
	for i, m := range []struct {
		id     int64
		action string
		data   map[string]any
	}{
		{a.ID, "drop", nil}, {a.ID, "reopen", nil}, {a.ID, "pick", nil}, // a: minute 2
		{b.ID, "drop", nil}, {b.ID, "reopen", github},
	} {
		at := now.Add(time.Duration(i+1) * time.Minute)
		st.Now = func() time.Time { return at }
		if _, err := st.MoveWithData(m.id, m.action, "", m.data); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.LastManualReopens(a.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[int64]string{a.ID: "2026-10-28T12:02:00Z"}); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestRequeueIsAManualMove: without this, sync would replay a GitHub review
// older than the requeue and take the PR out of the queue again.
func TestRequeueIsAManualMove(t *testing.T) {
	st := newStore(t)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	at := func(m int) { t2 := now.Add(time.Duration(m) * time.Minute); st.Now = func() time.Time { return t2 } }
	a := mustCreate(t, st, NewPR{Link: "https://github.com/acme/api/pull/1"})
	for i, action := range []string{"pick", "requeue"} {
		at(i + 1)
		if _, err := st.Move(a.ID, action, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.LastManualMoves(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-10-28T12:02:00Z"; got[a.ID] != want {
		t.Fatalf("last manual move %q, want the requeue at %s", got[a.ID], want)
	}
}
