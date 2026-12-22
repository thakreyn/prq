package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
)

type env struct {
	t   *testing.T
	st  *store.Store
	srv *httptest.Server
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvSync(t, nil)
}

// newEnvSync is newEnv with a sync engine; nil means sync is not built in.
func newEnvSync(t *testing.T, sync ghsync.Syncer) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, now: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return e.now }
	static := fstest.MapFS{
		"index.html":     {Data: []byte("<h1>prq</h1>")},
		"analytics.html": {Data: []byte("<h1>prq analytics</h1>")},
	}
	e.srv = httptest.NewServer(Handler(st, static, []byte("# prq API"), "Ada", "v1.2.3", sync, nil))
	t.Cleanup(func() { e.srv.Close(); st.Close() })
	return e
}

func (e *env) tick(d time.Duration) { e.now = e.now.Add(d) }

// do sends a request and decodes the JSON reply into out (if not nil).
func (e *env) do(method, path string, body any, out any) int {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode
}

func (e *env) add(body map[string]any) *store.PR {
	e.t.Helper()
	var pr store.PR
	if code := e.do("POST", "/api/prs", body, &pr); code != 201 {
		e.t.Fatalf("add %v: status %d", body, code)
	}
	return &pr
}

func (e *env) move(id int64, action string, want int) *store.PR {
	e.t.Helper()
	var pr store.PR
	if code := e.do("POST", fmt.Sprintf("/api/prs/%d/%s", id, action), nil, &pr); code != want {
		e.t.Fatalf("%s PR %d: status %d, want %d", action, id, code, want)
	}
	return &pr
}

func (e *env) events(id int64) []store.Event {
	e.t.Helper()
	var out struct{ Events []store.Event }
	e.do("GET", fmt.Sprintf("/api/events?pr_id=%d", id), nil, &out)
	return out.Events
}

func ts(t time.Time) string { return t.UTC().Format(store.TimeFormat) }

func TestStateMachineAllowedMoves(t *testing.T) {
	e := newEnv(t)
	pr := e.add(map[string]any{"link": "https://github.com/acme/api/pull/1"})
	if pr.Status != "queued" || pr.PickedAt != nil || pr.ClosedAt != nil {
		t.Fatalf("new PR: %+v", pr)
	}

	e.tick(time.Hour)
	pickedAt := ts(e.now)
	p := e.move(pr.ID, "pick", 200)
	if p.Status != "reviewing" || p.PickedAt == nil || *p.PickedAt != pickedAt {
		t.Fatalf("after pick: %+v", p)
	}

	e.tick(time.Hour)
	p = e.move(pr.ID, "comment", 200)
	if p.Status != "waiting_on_author" {
		t.Fatalf("after comment: %+v", p)
	}

	e.tick(time.Hour)
	p = e.move(pr.ID, "resume", 200)
	if p.Status != "reviewing" || *p.PickedAt != pickedAt {
		t.Fatalf("resume must not reset picked_at: %+v", p)
	}

	e.tick(time.Hour)
	doneAt := ts(e.now)
	p = e.move(pr.ID, "done", 200)
	if p.Status != "done" || p.ClosedAt == nil || *p.ClosedAt != doneAt {
		t.Fatalf("after done: %+v", p)
	}

	e.tick(time.Hour)
	p = e.move(pr.ID, "reopen", 200)
	if p.Status != "queued" || p.ClosedAt != nil || *p.PickedAt != pickedAt {
		t.Fatalf("after reopen: %+v", p)
	}

	e.tick(time.Hour)
	p = e.move(pr.ID, "pick", 200)
	if *p.PickedAt != pickedAt {
		t.Fatalf("second pick must not reset picked_at: %+v", p)
	}
	e.move(pr.ID, "comment", 200)
	p = e.move(pr.ID, "done", 200) // waiting_on_author -> done
	if p.Status != "done" {
		t.Fatalf("done from waiting: %+v", p)
	}

	// drop from each open state
	for _, path := range [][]string{{}, {"pick"}, {"pick", "comment"}} {
		q := e.add(map[string]any{"link": fmt.Sprintf("https://x.test/%d", len(path))})
		for _, a := range path {
			e.move(q.ID, a, 200)
		}
		e.tick(time.Minute)
		d := e.move(q.ID, "drop", 200)
		if d.Status != "dropped" || d.ClosedAt == nil || *d.ClosedAt != ts(e.now) {
			t.Fatalf("drop after %v: %+v", path, d)
		}
		if r := e.move(q.ID, "reopen", 200); r.ClosedAt != nil {
			t.Fatalf("reopen from dropped kept closed_at: %+v", r)
		}
	}

	evs := e.events(pr.ID)
	var types []string
	for i := len(evs) - 1; i >= 0; i-- {
		types = append(types, evs[i].Type)
	}
	want := "[added picked commented resumed done reopened picked commented done]"
	if fmt.Sprint(types) != want {
		t.Fatalf("events %v, want %s", types, want)
	}
	if picked := evs[len(evs)-2]; *picked.FromStatus != "queued" || *picked.ToStatus != "reviewing" {
		t.Fatalf("picked event statuses: %+v", picked)
	}
}

// TestRequeue: a picked PR goes back to its old place in the queue, and the
// next pick starts the clock again.
func TestRequeue(t *testing.T) {
	for _, path := range [][]string{{"pick"}, {"pick", "comment"}, {"pick", "comment", "resume"}} {
		t.Run(strings.Join(path, ","), func(t *testing.T) {
			e := newEnv(t)
			first := e.add(map[string]any{"link": "https://github.com/acme/api/pull/1"})
			e.tick(time.Minute)
			e.add(map[string]any{"link": "https://github.com/acme/api/pull/2"})
			var from string
			for _, a := range path {
				e.tick(time.Hour)
				from = e.move(first.ID, a, 200).Status
			}

			e.tick(time.Hour)
			p := e.move(first.ID, "requeue", 200)
			if p.Status != "queued" || p.PickedAt != nil || p.ClosedAt != nil || p.CreatedAt != first.CreatedAt {
				t.Fatalf("after requeue: %+v", p)
			}
			ev := e.events(first.ID)[0]
			if ev.Type != "requeued" || *ev.FromStatus != from || *ev.ToStatus != "queued" {
				t.Fatalf("requeue event: %+v", ev)
			}

			e.tick(time.Hour)
			var next store.PR
			if code := e.do("POST", "/api/prs/pick-next", nil, &next); code != 200 || next.ID != first.ID {
				t.Fatalf("pick-next: status %d, PR %d, want PR %d", code, next.ID, first.ID)
			}
			if next.PickedAt == nil || *next.PickedAt != ts(e.now) {
				t.Fatalf("picked_at after picking again: %+v", next)
			}
		})
	}
}

func TestRequeueForbidden(t *testing.T) {
	e := newEnv(t)
	for i, path := range [][]string{{}, {"pick", "done"}, {"drop"}} {
		pr := e.add(map[string]any{"link": fmt.Sprintf("https://github.com/acme/api/pull/%d", i+1)})
		for _, a := range path {
			e.move(pr.ID, a, 200)
		}
		before := len(e.events(pr.ID))
		e.move(pr.ID, "requeue", 409)
		if after := len(e.events(pr.ID)); after != before {
			t.Errorf("requeue after %v wrote an event", path)
		}
	}
}

func TestStateMachineForbiddenMoves(t *testing.T) {
	e := newEnv(t)
	queued := e.add(map[string]any{"link": "https://github.com/acme/api/pull/1"})
	done := e.add(map[string]any{"link": "https://github.com/acme/api/pull/2"})
	e.move(done.ID, "pick", 200)
	e.move(done.ID, "done", 200)

	cases := []struct {
		pr     *store.PR
		action string
	}{
		{queued, "comment"}, {queued, "resume"}, {queued, "done"}, {queued, "reopen"},
		{done, "pick"}, {done, "comment"}, {done, "resume"}, {done, "done"}, {done, "drop"},
	}
	for _, c := range cases {
		before := len(e.events(c.pr.ID))
		var body map[string]any
		code := e.do("POST", fmt.Sprintf("/api/prs/%d/%s", c.pr.ID, c.action), nil, &body)
		if code != 409 || body["error"] == nil {
			t.Errorf("%s on PR %d: status %d body %v, want 409", c.action, c.pr.ID, code, body)
		}
		if after := len(e.events(c.pr.ID)); after != before {
			t.Errorf("%s on PR %d wrote an event (%d -> %d)", c.action, c.pr.ID, before, after)
		}
	}
	if code := e.do("POST", fmt.Sprintf("/api/prs/%d/approve", queued.ID), nil, nil); code != 404 {
		t.Errorf("unknown action: status %d, want 404", code)
	}
	if code := e.do("POST", "/api/prs/999/pick", nil, nil); code != 404 {
		t.Errorf("missing PR: status %d, want 404", code)
	}
}

func TestCreateParsesLinks(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		link, repo string
		number     any
	}{
		{"https://github.com/acme/api/pull/481", "acme/api", 481},
		{"https://github.com/acme/api/pull/482/files", "acme/api", 482},
		{"https://gitlab.com/acme/platform/billing/-/merge_requests/17", "acme/platform/billing", 17},
		{"https://git.corp.example/team/svc/-/merge_requests/3", "team/svc", 3},
		{"https://bitbucket.org/acme/web/pull-requests/9", "acme/web", 9},
		{"https://example.com/review/5", "", nil},
	}
	for _, c := range cases {
		var raw map[string]any
		if code := e.do("POST", "/api/prs", map[string]any{"link": c.link}, &raw); code != 201 {
			t.Fatalf("%s: status %d", c.link, code)
		}
		var want any
		if c.number != nil {
			want = float64(c.number.(int))
		}
		if raw["repo"] != c.repo || raw["number"] != want {
			t.Errorf("%s: repo %v number %v, want %q %v", c.link, raw["repo"], raw["number"], c.repo, c.number)
		}
	}
	// Explicit values win.
	pr := e.add(map[string]any{"link": "https://github.com/acme/api/pull/7", "repo": "other/repo", "number": 70})
	if pr.Repo != "other/repo" || *pr.Number != 70 {
		t.Errorf("explicit repo/number ignored: %+v", pr)
	}
	// Defaults.
	if pr.Priority != 2 || pr.Status != "queued" || pr.Project != nil || len(pr.Tags) != 0 {
		t.Errorf("defaults: %+v", pr)
	}
}

func TestCreateValidationAndDuplicate(t *testing.T) {
	e := newEnv(t)
	for _, body := range []map[string]any{
		{},
		{"link": "   "},
		{"link": "https://a.test/1", "priority": 4},
		{"link": "https://a.test/1", "priority": -1},
		{"link": "https://a.test/1", "project": "x", "project_type": "secret"},
	} {
		var out map[string]any
		if code := e.do("POST", "/api/prs", body, &out); code != 400 || out["error"] == nil {
			t.Errorf("%v: status %d %v, want 400", body, code, out)
		}
	}

	first := e.add(map[string]any{"link": "https://github.com/acme/api/pull/1", "title": "first"})
	var dup struct {
		Error string
		PR    store.PR
	}
	if code := e.do("POST", "/api/prs", map[string]any{"link": "https://github.com/acme/api/pull/1", "title": "again"}, &dup); code != 409 {
		t.Fatalf("duplicate: status %d", code)
	}
	if dup.Error == "" || dup.PR.ID != first.ID || dup.PR.Title != "first" {
		t.Fatalf("duplicate body: %+v", dup)
	}
}

func TestCreateProjectsAndTagsCaseInsensitive(t *testing.T) {
	e := newEnv(t)
	a := e.add(map[string]any{"link": "https://a.test/1", "project": "Storefront", "project_type": "internal",
		"tags": []string{"Backend", " hotfix ", "", "backend"}})
	b := e.add(map[string]any{"link": "https://a.test/2", "project": "storefront", "project_type": "personal",
		"tags": []string{"BACKEND"}})
	if *a.Project != "Storefront" || *b.Project != "Storefront" {
		t.Fatalf("project names: %v %v", *a.Project, *b.Project)
	}
	if fmt.Sprint(a.Tags) != "[Backend hotfix]" || fmt.Sprint(b.Tags) != "[Backend]" {
		t.Fatalf("tags: %v %v", a.Tags, b.Tags)
	}
	var ps struct{ Projects []store.Project }
	e.do("GET", "/api/projects", nil, &ps)
	if len(ps.Projects) != 1 || ps.Projects[0].Type != "internal" || ps.Projects[0].OpenCount != 2 {
		t.Fatalf("projects: %+v", ps.Projects)
	}
	var tags struct{ Tags []store.Tag }
	e.do("GET", "/api/tags", nil, &tags)
	if len(tags.Tags) != 2 {
		t.Fatalf("tags: %+v", tags.Tags)
	}
	if code := e.do("POST", "/api/projects", map[string]any{"name": "STOREFRONT"}, nil); code != 409 {
		t.Errorf("duplicate project: status %d, want 409", code)
	}
	if code := e.do("POST", "/api/tags", map[string]any{"name": "HotFix"}, nil); code != 409 {
		t.Errorf("duplicate tag: status %d, want 409", code)
	}
}

func TestQueueOrderAndPickNext(t *testing.T) {
	e := newEnv(t)
	add := func(link string, prio int, project string) *store.PR {
		e.tick(time.Minute)
		return e.add(map[string]any{"link": link, "priority": prio, "project": project})
	}
	low := add("https://a.test/low", 3, "alpha")
	normal1 := add("https://a.test/n1", 2, "beta")
	urgent := add("https://a.test/urgent", 0, "alpha")
	normal2 := add("https://a.test/n2", 2, "alpha")

	var list struct{ PRs []store.PR }
	e.do("GET", "/api/prs?status=queued", nil, &list)
	var got []int64
	for _, p := range list.PRs {
		got = append(got, p.ID)
	}
	if want := []int64{urgent.ID, normal1.ID, normal2.ID, low.ID}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("queue order %v, want %v", got, want)
	}

	var p store.PR
	if code := e.do("POST", "/api/prs/pick-next", nil, &p); code != 200 || p.ID != urgent.ID || p.Status != "reviewing" {
		t.Fatalf("pick-next: %d %+v", code, p)
	}
	if code := e.do("POST", "/api/prs/pick-next?project=ALPHA", nil, &p); code != 200 || p.ID != normal2.ID {
		t.Fatalf("pick-next alpha: %d %+v, want PR %d", code, p, normal2.ID)
	}
	if code := e.do("POST", "/api/prs/pick-next?project=alpha", nil, &p); code != 200 || p.ID != low.ID {
		t.Fatalf("pick-next alpha 2: %d %+v", code, p)
	}
	if code := e.do("POST", "/api/prs/pick-next?project=alpha", nil, nil); code != 404 {
		t.Fatalf("empty alpha queue: status %d, want 404", code)
	}
	if code := e.do("POST", "/api/prs/pick-next", nil, &p); code != 200 || p.ID != normal1.ID {
		t.Fatalf("pick-next last: %d %+v", code, p)
	}
	if code := e.do("POST", "/api/prs/pick-next", nil, nil); code != 404 {
		t.Fatalf("empty queue: status %d, want 404", code)
	}
}

func TestPatch(t *testing.T) {
	e := newEnv(t)
	pr := e.add(map[string]any{"link": "https://github.com/acme/api/pull/1", "title": "old",
		"project": "alpha", "tags": []string{"a", "b"}})

	var out store.PR
	if code := e.do("PATCH", fmt.Sprintf("/api/prs/%d", pr.ID), map[string]any{"priority": 0, "note": "boss asked"}, &out); code != 200 || out.Priority != 0 {
		t.Fatalf("patch priority: %d %+v", code, out)
	}
	evs := e.events(pr.ID)
	if evs[0].Type != "priority_changed" || string(evs[0].Data) != `{"from":2,"to":0}` || evs[0].Note != "boss asked" {
		t.Fatalf("priority event: %+v data %s", evs[0], evs[0].Data)
	}
	if len(evs) != 2 {
		t.Fatalf("priority-only patch wrote %d events, want 2 (added + priority_changed)", len(evs))
	}

	e.tick(time.Minute)
	if code := e.do("PATCH", fmt.Sprintf("/api/prs/%d", pr.ID), map[string]any{
		"title": "new", "tags": []string{"c", "A"}, "project": nil, "number": nil}, &out); code != 200 {
		t.Fatalf("patch fields: %d", code)
	}
	if out.Title != "new" || fmt.Sprint(out.Tags) != "[a c]" || out.Project != nil || out.Number != nil || out.UpdatedAt != ts(e.now) {
		t.Fatalf("patched PR: %+v", out)
	}
	evs = e.events(pr.ID)
	if evs[0].Type != "updated" || len(evs) != 3 {
		t.Fatalf("events after field patch: %+v", evs)
	}
	var data map[string]struct{ From, To any }
	json.Unmarshal(evs[0].Data, &data)
	if data["title"].From != "old" || data["title"].To != "new" ||
		fmt.Sprint(data["tags"].From) != "[a b]" || fmt.Sprint(data["tags"].To) != "[a c]" ||
		data["project"].From != "alpha" || data["project"].To != nil ||
		data["number"].From != float64(1) || data["number"].To != nil {
		t.Fatalf("updated data: %s", evs[0].Data)
	}
	if _, ok := data["priority"]; ok {
		t.Fatalf("updated event must not carry priority: %s", evs[0].Data)
	}

	// A patch that changes nothing writes no event.
	e.do("PATCH", fmt.Sprintf("/api/prs/%d", pr.ID), map[string]any{"title": "new"}, nil)
	if n := len(e.events(pr.ID)); n != 3 {
		t.Fatalf("no-op patch wrote an event: %d events", n)
	}

	for _, body := range []map[string]any{{"status": "done"}, {"priority": 9}, {"link": ""}, {"project": "x", "project_type": "nope"}} {
		if code := e.do("PATCH", fmt.Sprintf("/api/prs/%d", pr.ID), body, nil); code != 400 {
			t.Errorf("patch %v: status %d, want 400", body, code)
		}
	}
	other := e.add(map[string]any{"link": "https://a.test/other"})
	if code := e.do("PATCH", fmt.Sprintf("/api/prs/%d", other.ID), map[string]any{"link": pr.Link}, nil); code != 409 {
		t.Errorf("patch to duplicate link: status %d, want 409", code)
	}
	if code := e.do("PATCH", "/api/prs/999", map[string]any{"title": "x"}, nil); code != 404 {
		t.Errorf("patch missing: status %d, want 404", code)
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	pr := e.add(map[string]any{"link": "https://a.test/1"})
	e.move(pr.ID, "pick", 200)
	if code := e.do("DELETE", fmt.Sprintf("/api/prs/%d", pr.ID), nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code := e.do("GET", fmt.Sprintf("/api/prs/%d", pr.ID), nil, nil); code != 404 {
		t.Fatalf("get after delete: %d", code)
	}
	if n := len(e.events(pr.ID)); n != 0 {
		t.Fatalf("events left after delete: %d", n)
	}
	if code := e.do("DELETE", fmt.Sprintf("/api/prs/%d", pr.ID), nil, nil); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
}

func queryCount(e *env) int {
	e.t.Helper()
	var res store.QueryResult
	if code := e.do("POST", "/api/query", map[string]any{"sql": "SELECT count(*) AS n FROM prs"}, &res); code != 200 {
		e.t.Fatalf("count query: %d", code)
	}
	return int(res.Rows[0][0].(float64))
}

func TestQueryIsReadOnly(t *testing.T) {
	e := newEnv(t)
	e.add(map[string]any{"link": "https://github.com/acme/api/pull/1", "title": "hello"})
	e.add(map[string]any{"link": "https://github.com/acme/api/pull/2"})

	var res store.QueryResult
	if code := e.do("POST", "/api/query", map[string]any{"sql": "SELECT prs.id, title, data FROM prs JOIN events ON events.pr_id = prs.id WHERE prs.id = 1"}, &res); code != 200 {
		t.Fatalf("select: %d", code)
	}
	if fmt.Sprint(res.Columns) != "[id title data]" || len(res.Rows) != 1 || res.Rows[0][1] != "hello" {
		t.Fatalf("select result: %+v", res)
	}

	for _, sql := range []string{
		"DELETE FROM prs",
		"INSERT INTO tags (name, created_at) VALUES ('x', 'y')",
		"UPDATE prs SET title = 'pwned'",
		"DROP TABLE prs",
		"PRAGMA query_only = 0",
		"DELETE FROM prs",
		"CREATE TABLE t (x)",
	} {
		var out map[string]any
		code := e.do("POST", "/api/query", map[string]any{"sql": sql}, &out)
		if sql == "PRAGMA query_only = 0" {
			continue // allowed or not, the next DELETE must still fail
		}
		if code != 400 || out["error"] == nil {
			t.Errorf("%q: status %d %v, want 400", sql, code, out)
		}
	}
	if n := queryCount(e); n != 2 {
		t.Fatalf("prs count after write attempts: %d, want 2", n)
	}
	var pr store.PR
	e.do("GET", "/api/prs/1", nil, &pr)
	if pr.Title != "hello" {
		t.Fatalf("title changed: %+v", pr)
	}
	var tags struct{ Tags []store.Tag }
	e.do("GET", "/api/tags", nil, &tags)
	if len(tags.Tags) != 0 {
		t.Fatalf("insert went through: %+v", tags)
	}
}

func TestQueryRowCap(t *testing.T) {
	e := newEnv(t)
	var res store.QueryResult
	sql := "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 6000) SELECT i FROM n"
	if code := e.do("POST", "/api/query", map[string]any{"sql": sql}, &res); code != 200 || len(res.Rows) != store.MaxQueryRows {
		t.Fatalf("row cap: %d, %d rows", code, len(res.Rows))
	}
}

func TestSummary(t *testing.T) {
	e := newEnv(t)
	// Wednesday 2026-10-28 12:00 UTC is "now"; tests run with TZ=UTC unless
	// the machine says otherwise, so derive the week start the same way.
	e.now = time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC) // previous week, Tuesday

	mk := func(link, project string) *store.PR {
		return e.add(map[string]any{"link": link, "project": project})
	}
	lastWeek := mk("https://a.test/lw", "alpha")
	e.tick(time.Hour)
	e.move(lastWeek.ID, "pick", 200) // wait 1h
	e.tick(2 * time.Hour)
	e.move(lastWeek.ID, "done", 200) // review 2h

	e.now = time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
	thisWeek := mk("https://a.test/tw", "alpha")
	e.tick(3 * time.Hour)
	e.move(thisWeek.ID, "pick", 200) // wait 3h
	e.tick(4 * time.Hour)
	e.move(thisWeek.ID, "comment", 200)
	e.move(thisWeek.ID, "done", 200) // review 4h

	dropped := mk("https://a.test/dr", "beta")
	e.tick(5 * time.Hour)
	e.move(dropped.ID, "pick", 200) // wait 5h
	e.move(dropped.ID, "drop", 200) // not throughput, not review

	mk("https://a.test/q1", "alpha")
	mk("https://a.test/q2", "beta")
	r := mk("https://a.test/r", "beta")
	e.move(r.ID, "pick", 200) // wait 0
	w := mk("https://a.test/w", "beta")
	e.move(w.ID, "pick", 200) // wait 0
	e.move(w.ID, "comment", 200)

	var s store.Summary
	e.do("GET", "/api/summary", nil, &s)
	wantWeek := ts(store.WeekStart(e.now.Local()))
	if s.Queued != 2 || s.Reviewing != 1 || s.WaitingOnAuthor != 1 || s.DoneThisWeek != 1 || s.WeekStart != wantWeek {
		t.Fatalf("summary counts: %+v (week start want %s)", s, wantWeek)
	}
	// waits: 1h, 3h, 5h, 0, 0 -> median 1h. reviews: 2h, 4h -> median 3h.
	if s.MedianWaitSeconds == nil || *s.MedianWaitSeconds != 3600 || s.MedianReviewSeconds == nil || *s.MedianReviewSeconds != 3*3600 {
		t.Fatalf("medians: wait %v review %v", s.MedianWaitSeconds, s.MedianReviewSeconds)
	}

	e.do("GET", "/api/summary?project=Alpha", nil, &s)
	if s.Queued != 1 || s.Reviewing != 0 || s.DoneThisWeek != 1 || *s.MedianWaitSeconds != 2*3600 {
		t.Fatalf("alpha summary: %+v wait %v", s, *s.MedianWaitSeconds)
	}

	// Older than 30 days drops out of the medians.
	e.now = e.now.Add(60 * 24 * time.Hour)
	e.do("GET", "/api/summary", nil, &s)
	if s.MedianWaitSeconds != nil || s.MedianReviewSeconds != nil || s.DoneThisWeek != 0 {
		t.Fatalf("stale summary: %+v", s)
	}
}

func TestWeekStartIsMondayLocal(t *testing.T) {
	loc := time.FixedZone("IST", 5*3600+1800)
	cases := map[time.Time]string{
		time.Date(2026, 10, 31, 10, 0, 0, 0, loc): "2026-10-25T18:30:00Z", // Saturday
		time.Date(2026, 10, 26, 0, 0, 0, 0, loc):  "2026-10-25T18:30:00Z", // Monday midnight
		time.Date(2026, 11, 1, 23, 59, 0, 0, loc): "2026-10-25T18:30:00Z", // Sunday
		time.Date(2026, 11, 2, 0, 0, 0, 0, loc):   "2026-11-01T18:30:00Z", // next Monday
	}
	for now, want := range cases {
		if got := ts(store.WeekStart(now)); got != want {
			t.Errorf("WeekStart(%v) = %s, want %s", now, got, want)
		}
	}
}

func TestConfigName(t *testing.T) {
	e := newEnv(t) // default name "Ada", as if from -name / PRQ_NAME
	get := func() string {
		t.Helper()
		var c map[string]any
		if code := e.do("GET", "/api/config", nil, &c); code != 200 {
			t.Fatalf("GET /api/config: %d", code)
		}
		n, _ := c["name"].(string)
		return n
	}
	put := func(body any) (int, map[string]any) {
		t.Helper()
		var c map[string]any
		return e.do("PUT", "/api/config", body, &c), c
	}

	if got := get(); got != "Ada" {
		t.Fatalf("default name = %q, want Ada", got)
	}
	// A saved name wins over the default, and is trimmed.
	if code, c := put(map[string]any{"name": "  Grace Hopper "}); code != 200 || c["name"] != "Grace Hopper" {
		t.Fatalf("PUT Grace: %d %v", code, c)
	}
	if got := get(); got != "Grace Hopper" {
		t.Fatalf("after PUT, name = %q", got)
	}
	// Characters that broke the old install step are fine here.
	for _, n := range []string{"O'Neil", "A&B <x>", `Jo$hn \1 |`, "Zoë 李"} {
		if code, c := put(map[string]any{"name": n}); code != 200 || c["name"] != n {
			t.Fatalf("PUT %q: %d %v", n, code, c)
		}
	}
	// The saved name lives in the database: a fresh handler on the same store sees it.
	srv := httptest.NewServer(Handler(e.st, fstest.MapFS{}, nil, "Ada", "dev", nil, nil))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/config")
	if err != nil {
		t.Fatal(err)
	}
	var again map[string]any
	json.NewDecoder(res.Body).Decode(&again)
	res.Body.Close()
	if again["name"] != "Zoë 李" {
		t.Fatalf("after restart, name = %q", again["name"])
	}
	// Clearing it brings back the default.
	if code, c := put(map[string]any{"name": "   "}); code != 200 || c["name"] != "Ada" {
		t.Fatalf("PUT empty: %d %v", code, c)
	}
	if got := get(); got != "Ada" {
		t.Fatalf("after clear, name = %q, want Ada", got)
	}

	// Bad input is rejected and changes nothing.
	long := strings.Repeat("é", 81)
	for _, body := range []any{
		map[string]any{"name": long},
		map[string]any{"name": "Ada\nLovelace"},
		map[string]any{"name": 42},
		map[string]any{},
		nil,
	} {
		if code, _ := put(body); code != 400 {
			t.Errorf("PUT %v: %d, want 400", body, code)
		}
	}
	if code, _ := put(map[string]any{"name": strings.Repeat("é", 80)}); code != 200 {
		t.Errorf("PUT 80 characters: %d, want 200", code)
	}
}

func TestConfigWithoutName(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(Handler(e.st, fstest.MapFS{}, nil, "", "dev", nil, nil))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/config")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var cfg map[string]any
	if err := json.NewDecoder(res.Body).Decode(&cfg); err != nil || res.StatusCode != 200 {
		t.Fatalf("config: %d %v", res.StatusCode, err)
	}
	if name, ok := cfg["name"]; !ok || name != "" {
		t.Fatalf(`config = %v, want {"name": ""}`, cfg)
	}
}

func TestMiscEndpoints(t *testing.T) {
	e := newEnv(t)
	var health struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if code := e.do("GET", "/api/health", nil, &health); code != 200 || !health.OK || health.Version != "v1.2.3" {
		t.Fatalf("health: %d %v", code, health)
	}
	var cfg map[string]any
	if code := e.do("GET", "/api/config", nil, &cfg); code != 200 || cfg["name"] != "Ada" {
		t.Fatalf("config: %d %v", code, cfg)
	}
	var nf map[string]string
	if code := e.do("GET", "/api/nope", nil, &nf); code != 404 || nf["error"] == "" {
		t.Fatalf("unknown api path: %d %v", code, nf)
	}
	resp, err := http.Get(e.srv.URL + "/api/docs")
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/markdown; charset=utf-8" {
		t.Fatalf("docs: %v %v", err, resp)
	}
	resp, err = http.Get(e.srv.URL + "/")
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %v %v", err, resp)
	}
	var list struct{ PRs []store.PR }
	if code := e.do("GET", "/api/prs?status=bogus", nil, nil); code != 400 {
		t.Fatalf("bad status filter: %d", code)
	}
	if code := e.do("GET", "/api/prs", nil, &list); code != 200 || list.PRs == nil {
		t.Fatalf("empty list must be []: %d %+v", code, list)
	}
}

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}
