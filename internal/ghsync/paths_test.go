package ghsync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

// errStore fails the named store methods.
type errStore struct {
	*fakeStore
	fail map[string]error
}

func newErrStore(fail map[string]error) *errStore {
	return &errStore{fakeStore: newFakeStore(), fail: fail}
}

var errDB = errors.New("disk I/O error")

func (s *errStore) CreatePR(in NewPR) (*PR, error) {
	if err := s.fail["CreatePR"]; err != nil {
		return nil, err
	}
	return s.fakeStore.CreatePR(in)
}

func (s *errStore) MoveWithData(id int64, a, n string, d map[string]any) (*PR, error) {
	if err := s.fail["MoveWithData"]; err != nil {
		return nil, err
	}
	return s.fakeStore.MoveWithData(id, a, n, d)
}

func (s *errStore) FindByRepoNumber(h, r string, n int64) (*PR, error) {
	if err := s.fail["FindByRepoNumber"]; err != nil {
		return nil, err
	}
	return s.fakeStore.FindByRepoNumber(h, r, n)
}

func (s *errStore) ListTrackedGitHub() ([]*PR, error) {
	if err := s.fail["ListTrackedGitHub"]; err != nil {
		return nil, err
	}
	return s.fakeStore.ListTrackedGitHub()
}

func (s *errStore) SetSyncFields(id int64, r, l *string, at string) error {
	if err := s.fail["SetSyncFields"]; err != nil {
		return err
	}
	return s.fakeStore.SetSyncFields(id, r, l, at)
}

func (s *errStore) RecordSyncRun(r SyncRun) error {
	if err := s.fail["RecordSyncRun"]; err != nil {
		return err
	}
	return s.fakeStore.RecordSyncRun(r)
}

func (s *errStore) LastSyncRun() (*SyncRun, error) {
	if err := s.fail["LastSyncRun"]; err != nil {
		return nil, err
	}
	return s.fakeStore.LastSyncRun()
}

func (s *errStore) Setting(k string) (string, error) {
	if err := s.fail["Setting"]; err != nil {
		return "", err
	}
	return s.fakeStore.Setting(k)
}

func (s *errStore) SetSetting(k, v string) error {
	if err := s.fail["SetSetting"]; err != nil {
		return err
	}
	return s.fakeStore.SetSetting(k, v)
}

func engineOn(t *testing.T, st Store) (*Engine, *fakeGitHub, *logBuf) {
	t.Helper()
	gh, srv := newFakeGitHub(t, testToken)
	logs := &logBuf{}
	return New(Config{Store: st, Token: testToken, GitHubURL: srv.URL, DefaultOn: true, Logf: logs.logf}), gh, logs
}

func TestStoreErrorsAreLoggedNotFatal(t *testing.T) {
	t.Run("reading the setting falls back to the default", func(t *testing.T) {
		logs := &logBuf{}
		e := New(Config{Store: newErrStore(map[string]error{"Setting": errDB}), DefaultOn: true, Logf: logs.logf})
		if !e.Status().Enabled || !strings.Contains(logs.String(), "reading setting") {
			t.Fatalf("enabled %v, logs %q", e.Status().Enabled, logs.String())
		}
	})
	t.Run("reading the last run", func(t *testing.T) {
		logs := &logBuf{}
		New(Config{Store: newErrStore(map[string]error{"LastSyncRun": errDB}), Logf: logs.logf})
		if !strings.Contains(logs.String(), "reading last run") {
			t.Fatalf("logs %q", logs.String())
		}
		logs = &logBuf{}
		New(Config{Store: newErrStore(map[string]error{"LastSyncRun": fmt.Errorf("%w: run", store.ErrNotFound)}), Logf: logs.logf})
		if logs.String() != "" {
			t.Fatalf("not found is the normal first start, logged %q", logs.String())
		}
	})
	t.Run("saving the setting", func(t *testing.T) {
		e, _, _ := engineOn(t, newErrStore(map[string]error{"SetSetting": errDB}))
		if err := e.SetEnabled(false); !errors.Is(err, errDB) || !e.Status().Enabled {
			t.Fatalf("err %v, enabled %v: a failed save must not change state", err, e.Status().Enabled)
		}
	})
	t.Run("recording the run", func(t *testing.T) {
		e, _, logs := engineOn(t, newErrStore(map[string]error{"RecordSyncRun": errDB}))
		if s := e.RunNow(context.Background()); s.Code != CodeOK || !strings.Contains(logs.String(), "recording run") {
			t.Fatalf("status %+v, logs %q", s, logs.String())
		}
	})
	t.Run("listing the queue", func(t *testing.T) {
		e, gh, _ := engineOn(t, newErrStore(map[string]error{"ListTrackedGitHub": errDB}))
		if s := e.RunNow(context.Background()); s.Code != CodeOffline || gh.requests() != 0 {
			t.Fatalf("status %+v, %d requests", s, gh.requests())
		}
	})
	t.Run("saving sync fields", func(t *testing.T) {
		st := newErrStore(map[string]error{"SetSyncFields": errDB})
		e, gh, logs := engineOn(t, st)
		st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		gh.pr("PR_1", "acme/api", 1, "OPEN")
		gh.requested = []map[string]any{gh.pr("PR_2", "acme/api", 2, "OPEN")}
		st.put("https://github.com/acme/api/pull/2", "acme/api", 2, "done", ago(time.Hour))
		e.RunNow(context.Background())
		if l := logs.String(); !strings.Contains(l, "saving sync fields for PR 1") || !strings.Contains(l, "saving remote ID for PR 2") {
			t.Fatalf("logs %q", l)
		}
	})
	t.Run("a failed drop is retried", func(t *testing.T) {
		st := newErrStore(map[string]error{"MoveWithData": errDB})
		e, gh, logs := engineOn(t, st)
		p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		closeAt(gh.pr("PR_1", "acme/api", 1, "OPEN"), "CLOSED", ago(time.Minute))
		e.RunNow(context.Background())
		if !strings.Contains(logs.String(), "drop PR 1") || st.get(p.ID).SyncedAt != nil {
			t.Fatalf("logs %q, PR %+v", logs.String(), st.get(p.ID))
		}
		delete(st.fail, "MoveWithData")
		e.RunNow(context.Background())
		if st.get(p.ID).Status != "dropped" {
			t.Fatalf("status %s", st.get(p.ID).Status)
		}
	})
	t.Run("adding", func(t *testing.T) {
		for _, c := range []struct {
			method string
			err    error
			logged bool
		}{
			{"FindByRepoNumber", errDB, true},
			{"CreatePR", errDB, true},
			{"CreatePR", fmt.Errorf("%w: duplicate link", store.ErrConflict), false},
		} {
			e, gh, logs := engineOn(t, newErrStore(map[string]error{c.method: c.err}))
			gh.requested = []map[string]any{gh.pr("PR_1", "acme/api", 1, "OPEN")}
			s := e.RunNow(context.Background())
			if s.Added != 0 || (logs.String() != "") != c.logged {
				t.Fatalf("%s %v: added %d, logs %q", c.method, c.err, s.Added, logs.String())
			}
		}
	})
}

func TestAddFieldsFallbacks(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	n := gh.pr("PR_1", "acme/api", 1, "OPEN")
	n["url"], n["author"] = "", nil // deleted account, no URL
	n["timelineItems"] = map[string]any{"nodes": []any{map[string]any{"createdAt": ""}}}
	closed := gh.pr("PR_2", "acme/api", 2, "OPEN")
	closeAt(closed, "CLOSED", ago(time.Minute)) // search can lag; never add a closed PR
	noRepo := gh.pr("PR_3", "", 3, "OPEN")
	gh.requested = []map[string]any{n, closed, noRepo, {"id": ""}} // the last is an Issue: no fields
	s := e.RunNow(context.Background())
	if s.Added != 1 {
		t.Fatalf("added %d, want 1", s.Added)
	}
	p := st.get(1)
	if p.Link != "https://github.com/acme/api/pull/1" || p.Requester != "ghost" || p.CreatedAt == "" {
		t.Fatalf("PR = %+v", p)
	}
}

func TestReviewHelpers(t *testing.T) {
	n := &prNode{}
	if _, ok := n.viewerReview(); ok {
		t.Fatal("no reviews")
	}
	n.ViewerLatestReview = &review{State: "APPROVED"} // over 100 reviews: only this one says so
	if sha, ok := n.viewerReview(); !ok || sha != "" {
		t.Fatalf("got %q %v", sha, ok)
	}
	n.ViewerLatestReview = &review{State: "PENDING"}
	if _, ok := n.viewerReview(); ok {
		t.Fatal("a pending draft is not a review")
	}
	if n.requestedAt("me") != "" {
		t.Fatal("no request events")
	}
}

func TestTimeHelpers(t *testing.T) {
	if newer("junk", "2026-01-01T00:00:00Z") || !newer("2026-01-01T00:00:00Z", "junk") {
		t.Fatal("newer with unreadable times")
	}
	if latest("junk", "") != "" || latest("2026-01-02T00:00:00Z", "2026-01-01T00:00:00Z") != "2026-01-02T00:00:00Z" ||
		latest("junk", "2026-01-01T00:00:00+02:00") != "2025-12-31T22:00:00Z" {
		t.Fatal("latest")
	}
	if jitter(5) != 0 || jitter(time.Second) >= 100*time.Millisecond {
		t.Fatal("jitter")
	}
	for d, want := range map[time.Duration]string{0: "a moment", 40 * time.Second: "40s", 4 * time.Minute: "4m", 65 * time.Minute: "1h5m"} {
		if got := roundDur(d); got != want {
			t.Errorf("roundDur(%v) = %q, want %q", d, got, want)
		}
	}
	if (&syncError{code: "x"}).Error() != "x" || (&syncError{code: "x", detail: "y"}).Error() != "x: y" {
		t.Fatal("Error")
	}
	if code, msg, _ := describe(&syncError{code: "future_code", detail: "d"}, time.Now(), time.Now(), false); code != "future_code" || msg != "future_code: d" {
		t.Fatalf("unknown code: %s %s", code, msg)
	}
}

func TestEnvTokenMessages(t *testing.T) {
	now := time.Now()
	for _, code := range []string{CodeTokenInvalid, CodeNoAccess} {
		_, msg, fix := describe(&syncError{code: code}, now, now, true)
		if fix != nil || !strings.Contains(msg, "PRQ_GITHUB_TOKEN") {
			t.Errorf("%s: %q, %+v: gh commands do not fix an env token", code, msg, fix)
		}
	}
}

func TestFetchEdgeCases(t *testing.T) {
	t.Run("PRs that cannot be looked up are skipped", func(t *testing.T) {
		e, st, gh, _ := newEngine(t)
		st.put("https://github.com/acme/pull/1", "acme", 1, "queued", ago(time.Hour))   // no owner/name
		st.put("https://github.com/a/b/c/pull/1", "a/b/c", 1, "queued", ago(time.Hour)) // too many parts
		p := st.put("https://github.com/acme/api/pull/9", "acme/api", 9, "queued", ago(time.Hour))
		st.mu.Lock()
		p.Number = nil
		st.mu.Unlock()
		e.RunNow(context.Background())
		if strings.Contains(gh.queries[0], "l0:") {
			t.Fatalf("looked up a PR without owner/name/number:\n%s", gh.queries[0])
		}
	})
	t.Run("more than 25 lookups", func(t *testing.T) {
		e, st, gh, _ := newEngine(t)
		for i := int64(1); i <= 30; i++ {
			st.put("https://github.com/acme/api/pull/"+itoa64(i), "acme/api", i, "queued", ago(time.Hour))
			gh.pr("N"+itoa64(i), "acme/api", i, "OPEN")
		}
		e.RunNow(context.Background())
		if gh.requests() != 2 || !strings.Contains(gh.queries[1], "l4:") || strings.Contains(gh.queries[1], "viewer { login }") {
			t.Fatalf("%d requests:\n%s", gh.requests(), gh.queries[len(gh.queries)-1])
		}
		for i := int64(1); i <= 30; i++ {
			if st.get(i).RemoteID == nil {
				t.Fatalf("PR %d not backfilled", i)
			}
		}
	})
	t.Run("a node GitHub cannot find", func(t *testing.T) {
		e, st, gh, logs := newEngine(t)
		p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		id := "GONE"
		st.SetSyncFields(p.ID, &id, nil, ago(time.Hour))
		gh.partial = []gqlError{{Type: "NOT_FOUND", Path: []any{"nodes", 0.0}}}
		if s := e.RunNow(context.Background()); s.Code != CodeOK || !strings.Contains(logs.String(), "can't find PR 1") {
			t.Fatalf("status %+v, logs %q", s, logs.String())
		}
	})
	bad := func(body string) func(w http.ResponseWriter) bool {
		return func(w http.ResponseWriter) bool { w.Write([]byte(body)); return true }
	}
	for name, body := range map[string]string{
		"no viewer":       `{"data":{"viewer":{"login":""}}}`,
		"viewer mangled":  `{"data":{"viewer":"me"}}`,
		"search mangled":  `{"data":{"viewer":{"login":"me"},"search":7}}`,
		"nodes mangled":   `{"data":{"viewer":{"login":"me"},"search":null,"nodes":{}}}`,
		"lookup mangled":  `{"data":{"viewer":{"login":"me"},"search":null,"l0":[]}}`,
		"empty data":      `{"data":{}}`,
		"not json":        `<html>`,
		"only per-PR err": `{"errors":[{"type":"NOT_FOUND","path":["l0"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, st, gh, _ := newEngine(t)
			p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
			if name == "nodes mangled" {
				id := "X"
				st.SetSyncFields(p.ID, &id, nil, ago(time.Hour))
			}
			gh.fail = bad(body)
			s := e.RunNow(context.Background())
			want := CodeOffline
			if name == "only per-PR err" {
				want = CodeNoAccess
			}
			if s.Code != want {
				t.Fatalf("status %+v, want %s", s, want)
			}
		})
	}
	t.Run("graphql rate limit in a 200", func(t *testing.T) {
		e, _, gh, _ := newEngine(t)
		gh.fail = bad(`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`)
		if s := e.RunNow(context.Background()); s.Code != CodeRateLimited {
			t.Fatalf("status %+v", s)
		}
	})
	t.Run("bad GitHub URL", func(t *testing.T) {
		e := New(Config{Store: newFakeStore(), Token: testToken, GitHubURL: "http://bad host", DefaultOn: true, Logf: func(string, ...any) {}})
		if s := e.RunNow(context.Background()); s.Code != CodeOffline {
			t.Fatalf("status %+v", s)
		}
	})
}

func TestLogsOnStateChanges(t *testing.T) {
	e, _, gh, logs := newEngine(t)
	gh.fail = func(w http.ResponseWriter) bool { w.WriteHeader(502); return true }
	e.RunNow(context.Background())
	e.RunNow(context.Background())
	if strings.Count(logs.String(), "offline") != 1 {
		t.Fatalf("an error should be logged once, not every tick: %q", logs.String())
	}
	gh.fail = nil
	e.RunNow(context.Background())
	if !strings.Contains(logs.String(), "ok again") {
		t.Fatalf("logs %q", logs.String())
	}
}

func TestRaceBranches(t *testing.T) {
	t.Run("queue unreadable after the fetch", func(t *testing.T) {
		st := newErrStore(map[string]error{})
		e, gh, logs := engineOn(t, st)
		gh.requested = []map[string]any{gh.pr("PR_1", "acme/api", 1, "OPEN")}
		gh.onRequest = func() { st.fakeStore.mu.Lock(); st.fail["ListTrackedGitHub"] = errDB; st.fakeStore.mu.Unlock() }
		if s := e.RunNow(context.Background()); s.Added != 0 || !strings.Contains(logs.String(), "reading the queue") {
			t.Fatalf("status %+v, logs %q", s, logs.String())
		}
	})
	t.Run("user closes an open PR mid-fetch", func(t *testing.T) {
		e, st, gh, _ := newEngine(t)
		p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		gh.pr("PR_1", "acme/api", 1, "OPEN")
		gh.onRequest = func() { st.MoveWithData(p.ID, "drop", "", nil) }
		sets := st.syncSets
		e.RunNow(context.Background())
		if st.syncSets != sets {
			t.Fatal("nothing on GitHub to mark as handled")
		}
	})
	t.Run("user closes it mid-fetch, mark kept and saving fails", func(t *testing.T) {
		st := newErrStore(map[string]error{})
		e, gh, logs := engineOn(t, st)
		p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		id, mark := "PR_1", ago(30*time.Second)
		st.SetSyncFields(p.ID, &id, nil, mark) // later than GitHub's times below
		n := gh.pr(id, "acme/api", 1, "OPEN")
		closeAt(n, "CLOSED", ago(time.Minute))
		gh.onRequest = func() {
			st.fakeStore.MoveWithData(p.ID, "drop", "", nil)
			st.fakeStore.mu.Lock()
			st.fail["SetSyncFields"] = errDB
			st.fakeStore.mu.Unlock()
		}
		e.RunNow(context.Background())
		if !strings.Contains(logs.String(), "saving sync fields for PR 1") || *st.get(p.ID).SyncedAt != mark {
			t.Fatalf("logs %q", logs.String())
		}
	})
	t.Run("no usable time on a closed node", func(t *testing.T) {
		e, st, _, _ := newEngine(t)
		p := &PR{ID: 1}
		e.markHandled(p, &prNode{ID: "X", State: "CLOSED"})
		if st.syncSets != 0 {
			t.Fatal("wrote a mark with no time")
		}
	})
	t.Run("state machine refuses the move", func(t *testing.T) {
		st := newErrStore(map[string]error{"MoveWithData": fmt.Errorf("%w: cannot drop", store.ErrConflict)})
		e, gh, logs := engineOn(t, st)
		p := st.put("https://github.com/acme/api/pull/1", "acme/api", 1, "queued", ago(time.Hour))
		closeAt(gh.pr("PR_1", "acme/api", 1, "OPEN"), "CLOSED", ago(time.Minute))
		e.RunNow(context.Background())
		if logs.String() != "" || st.get(p.ID).SyncedAt == nil {
			t.Fatalf("a refusal is quiet and counts as handled: logs %q, PR %+v", logs.String(), st.get(p.ID))
		}
	})
}
