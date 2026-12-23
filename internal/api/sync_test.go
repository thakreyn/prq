package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
)

// fakeSyncer records calls and returns canned statuses.
type fakeSyncer struct {
	mu      sync.Mutex
	status  ghsync.Status
	after   ghsync.Status // what RunNow returns and becomes
	runs    int
	runCtx  context.Context
	enabled []bool
	err     error // returned by SetEnabled
	offErr  error // returned by SetEnabled(false) only, to fail a rollback
}

func (f *fakeSyncer) Status() ghsync.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeSyncer) RunNow(ctx context.Context) ghsync.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	f.runCtx = ctx
	f.status = f.after
	return f.status
}

func (f *fakeSyncer) SetEnabled(on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if !on && f.offErr != nil {
		return f.offErr
	}
	f.enabled = append(f.enabled, on)
	f.status.Enabled = on
	if on {
		f.status.State, f.status.Code = "ok", ghsync.CodeOK
	} else {
		f.status.State, f.status.Code = "off", ghsync.CodeDisabled
	}
	return nil
}

func str(s string) *string { return &s }

func TestSyncStatusAndRun(t *testing.T) {
	f := &fakeSyncer{
		status: ghsync.Status{
			Enabled: true, State: "error", Code: ghsync.CodeTokenInvalid,
			Message: "Your GitHub token expired or was revoked.",
			Fix:     &ghsync.Fix{Command: "gh auth refresh"},
			LastRun: str("2026-10-28T11:58:00Z"), NextRun: str("2026-10-28T12:02:00Z"),
			Tracked: 3,
		},
		after: ghsync.Status{
			Enabled: true, State: "ok", Code: ghsync.CodeOK, Message: "Synced.",
			LastRun: str("2026-10-28T12:00:00Z"), NextRun: str("2026-10-28T12:02:00Z"),
			Tracked: 4, Added: 1,
		},
	}
	e := newEnvSync(t, f)

	var got ghsync.Status
	if code := e.do("GET", "/api/sync", nil, &got); code != 200 {
		t.Fatalf("GET /api/sync: %d", code)
	}
	if got.Code != ghsync.CodeTokenInvalid || got.State != "error" || got.Fix == nil || got.Fix.Command != "gh auth refresh" || got.Tracked != 3 {
		t.Fatalf("GET /api/sync = %+v", got)
	}

	var sum struct {
		Queued int           `json:"queued"`
		Sync   ghsync.Status `json:"sync"`
	}
	e.add(map[string]any{"link": "https://github.com/acme/api/pull/1"})
	if code := e.do("GET", "/api/summary", nil, &sum); code != 200 || sum.Queued != 1 || sum.Sync.Code != ghsync.CodeTokenInvalid {
		t.Fatalf("summary: %d %+v", code, sum)
	}

	got = ghsync.Status{}
	if code := e.do("POST", "/api/sync/run", nil, &got); code != 200 {
		t.Fatalf("POST /api/sync/run: %d", code)
	}
	if f.runs != 1 || f.runCtx == nil {
		t.Fatalf("RunNow called %d times", f.runs)
	}
	if got.Code != ghsync.CodeOK || got.Added != 1 || got.Tracked != 4 || got.Fix != nil || *got.LastRun != "2026-10-28T12:00:00Z" {
		t.Fatalf("after run = %+v", got)
	}
	if code := e.do("GET", "/api/summary", nil, &sum); code != 200 || sum.Sync.Code != ghsync.CodeOK {
		t.Fatalf("summary after run: %d %+v", code, sum)
	}
	if code := e.do("GET", "/api/sync/run", nil, nil); code != 404 && code != 405 {
		t.Fatalf("GET /api/sync/run: %d, want 404 or 405", code)
	}
}

func TestSyncNotBuiltIn(t *testing.T) {
	e := newEnv(t) // nil syncer
	check := func(what string, got map[string]any) {
		t.Helper()
		if got["enabled"] != false || got["state"] != "off" || got["code"] != "disabled" ||
			got["message"] != "GitHub sync is not available in this build" {
			t.Fatalf("%s = %v", what, got)
		}
		if _, ok := got["fix"]; ok {
			t.Fatalf("%s has a fix: %v", what, got)
		}
		for _, k := range []string{"last_run", "next_run"} {
			if v, ok := got[k]; !ok || v != nil {
				t.Fatalf("%s: %s = %v, want null", what, k, v)
			}
		}
	}
	var got map[string]any
	if code := e.do("GET", "/api/sync", nil, &got); code != 200 {
		t.Fatalf("GET /api/sync: %d", code)
	}
	check("GET /api/sync", got)
	got = nil
	if code := e.do("POST", "/api/sync/run", nil, &got); code != 200 {
		t.Fatalf("POST /api/sync/run: %d", code)
	}
	check("POST /api/sync/run", got)
	var sum struct {
		Sync map[string]any `json:"sync"`
	}
	e.do("GET", "/api/summary", nil, &sum)
	check("summary.sync", sum.Sync)

	var cfg map[string]any
	if code := e.do("GET", "/api/config", nil, &cfg); code != 200 || cfg["sync"] != false || cfg["name"] != "Ada" {
		t.Fatalf("config: %d %v", code, cfg)
	}
	// Turning sync on is a conflict and saves nothing, not even a name sent with it.
	var errBody map[string]string
	if code := e.do("PUT", "/api/config", map[string]any{"name": "Grace", "sync": true}, &errBody); code != 409 || errBody["error"] == "" {
		t.Fatalf("PUT sync on: %d %v", code, errBody)
	}
	if e.do("GET", "/api/config", nil, &cfg); cfg["name"] != "Ada" {
		t.Fatalf("a refused PUT saved the name: %v", cfg)
	}
	// Turning it off is already true: fine.
	if code := e.do("PUT", "/api/config", map[string]any{"sync": false}, &cfg); code != 200 || cfg["sync"] != false {
		t.Fatalf("PUT sync off: %d %v", code, cfg)
	}
}

func TestPutConfigShapes(t *testing.T) {
	f := &fakeSyncer{status: ghsync.Status{State: "off", Code: ghsync.CodeDisabled}}
	e := newEnvSync(t, f)
	put := func(body any) (int, map[string]any) {
		t.Helper()
		var c map[string]any
		return e.do("PUT", "/api/config", body, &c), c
	}

	// Name only: sync untouched.
	if code, c := put(map[string]any{"name": "Grace"}); code != 200 || c["name"] != "Grace" || c["sync"] != false {
		t.Fatalf("name only: %d %v", code, c)
	}
	if len(f.enabled) != 0 {
		t.Fatalf("name only called SetEnabled: %v", f.enabled)
	}

	// Sync only: name untouched.
	if code, c := put(map[string]any{"sync": true}); code != 200 || c["name"] != "Grace" || c["sync"] != true {
		t.Fatalf("sync only: %d %v", code, c)
	}
	if len(f.enabled) != 1 || !f.enabled[0] {
		t.Fatalf("SetEnabled calls: %v", f.enabled)
	}
	var st ghsync.Status
	if e.do("GET", "/api/sync", nil, &st); !st.Enabled {
		t.Fatalf("sync status after on: %+v", st)
	}

	// Both.
	if code, c := put(map[string]any{"name": "", "sync": false}); code != 200 || c["name"] != "Ada" || c["sync"] != false {
		t.Fatalf("both: %d %v", code, c)
	}
	if len(f.enabled) != 2 || f.enabled[1] {
		t.Fatalf("SetEnabled calls: %v", f.enabled)
	}

	// Neither, and bad values: 400, nothing saved.
	for _, body := range []any{
		map[string]any{},
		map[string]any{"other": 1},
		nil,
		map[string]any{"sync": "yes"},
		map[string]any{"sync": nil},
		map[string]any{"name": nil},
		map[string]any{"name": "Grace", "sync": 1},
		map[string]any{"name": "a\nb", "sync": true},
	} {
		if code, _ := put(body); code != 400 {
			t.Errorf("PUT %v: %d, want 400", body, code)
		}
	}
	if len(f.enabled) != 2 {
		t.Fatalf("a bad PUT called SetEnabled: %v", f.enabled)
	}
	if _, c := put(map[string]any{"sync": false}); c["name"] != "Ada" {
		t.Fatalf("a bad PUT saved the name: %v", c)
	}

	// A SetEnabled failure is reported.
	f.err = errors.New("disk full")
	if code, _ := put(map[string]any{"sync": true}); code != 500 {
		t.Fatalf("SetEnabled error: %d, want 500", code)
	}
	f.err = store.ErrInvalid
	if code, _ := put(map[string]any{"sync": true}); code != 400 {
		t.Fatalf("SetEnabled invalid: %d, want 400", code)
	}
}

// A PUT with name and sync changes nothing when either part fails.
func TestPutConfigAllOrNothing(t *testing.T) {
	f := &fakeSyncer{status: ghsync.Status{State: "off", Code: ghsync.CodeDisabled}}
	e := newEnvSync(t, f)

	// SetEnabled fails: the name is not saved.
	f.err = errors.New("disk full")
	var c map[string]any
	if code := e.do("PUT", "/api/config", map[string]any{"name": "Grace", "sync": true}, &c); code != 500 {
		t.Fatalf("PUT with failing sync: %d, want 500", code)
	}
	f.err = nil
	if e.do("GET", "/api/config", nil, &c); c["name"] != "Ada" {
		t.Fatalf("name saved although sync failed: %v", c)
	}

	// Saving the name fails (the database is gone): sync is put back.
	e.st.Close()
	if code := e.do("PUT", "/api/config", map[string]any{"name": "Grace", "sync": true}, nil); code != 500 {
		t.Fatalf("PUT with failing name: %d, want 500", code)
	}
	if len(f.enabled) != 2 || !f.enabled[0] || f.enabled[1] {
		t.Fatalf("SetEnabled calls = %v, want [true false]", f.enabled)
	}
	if f.Status().Enabled {
		t.Fatal("sync left on after the name failed to save")
	}
}

// rawPut sends body as is, for bodies json.Marshal cannot produce.
func (e *env) rawPut(path, body string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest("PUT", e.srv.URL+path, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func keys(m map[string]any) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

// The responses keep their old fields and gain only the documented ones.
func TestSyncResponseShapes(t *testing.T) {
	e := newEnvSync(t, &fakeSyncer{status: ghsync.Status{
		Enabled: true, State: "warn", Code: ghsync.CodeSSORequired, Message: "m",
		Fix: &ghsync.Fix{URL: "https://github.com/orgs/acme/sso"},
	}})
	var sum map[string]any
	e.do("GET", "/api/summary", nil, &sum)
	if got, want := keys(sum), "done_this_week,median_review_seconds,median_wait_seconds,queued,reviewing,sync,update,waiting_on_author,week_start"; got != want {
		t.Fatalf("summary keys = %s, want %s", got, want)
	}
	if got, want := keys(sum["sync"].(map[string]any)), "added,code,enabled,fix,last_run,message,next_run,state,tracked"; got != want {
		t.Fatalf("summary.sync keys = %s, want %s", got, want)
	}
	var st map[string]any
	e.do("GET", "/api/sync", nil, &st)
	if fix := st["fix"].(map[string]any); keys(fix) != "url" || fix["url"] != "https://github.com/orgs/acme/sso" {
		t.Fatalf("fix = %v, want only url", fix)
	}
	var cfg map[string]any
	e.do("GET", "/api/config", nil, &cfg)
	if got := keys(cfg); got != "name,sync,update_check" || cfg["sync"] != true {
		t.Fatalf("config = %v", cfg)
	}
	// The project filter still applies to the counts, not to sync.
	e.add(map[string]any{"link": "https://github.com/acme/api/pull/1", "project": "storefront"})
	e.do("GET", "/api/summary?project=other", nil, &sum)
	if sum["queued"] != float64(0) || sum["sync"].(map[string]any)["code"] != ghsync.CodeSSORequired {
		t.Fatalf("filtered summary = %v", sum)
	}
}

func TestPutConfigBadBodies(t *testing.T) {
	f := &fakeSyncer{}
	for _, withSync := range []bool{true, false} {
		var e *env
		if withSync {
			e = newEnvSync(t, f)
		} else {
			e = newEnv(t)
		}
		for _, body := range []string{"", "   ", "{", "not json", "[]", `"sync"`, "true", `{"sync": "true"}`, `{"sync": 0}`, `{"name": 1}`, `{"name": ["a"]}`} {
			code, out := e.rawPut("/api/config", body)
			if code != 400 || !strings.Contains(out, `"error"`) {
				t.Errorf("sync=%v PUT %q: %d %s, want 400 with an error", withSync, body, code, out)
			}
		}
		// Unknown fields alongside a known one are ignored.
		if code, out := e.rawPut("/api/config", `{"name": "Grace", "colour": "red"}`); code != 200 || !strings.Contains(out, `"Grace"`) {
			t.Errorf("sync=%v PUT with unknown field: %d %s", withSync, code, out)
		}
	}
	if len(f.enabled) != 0 {
		t.Fatalf("bad bodies called SetEnabled: %v", f.enabled)
	}
}

// When the name fails to save and putting sync back fails too, the
// request still fails with the name's error.
func TestPutConfigRollbackFails(t *testing.T) {
	f := &fakeSyncer{offErr: errors.New("stuck")}
	e := newEnvSync(t, f)
	e.st.Close()
	if code := e.do("PUT", "/api/config", map[string]any{"name": "Grace", "sync": true}, nil); code != 500 {
		t.Fatalf("PUT: %d, want 500", code)
	}
	if len(f.enabled) != 1 || !f.enabled[0] {
		t.Fatalf("SetEnabled calls = %v, want [true]", f.enabled)
	}
}

// Sync already in the requested state: no rollback is needed if the name fails.
func TestPutConfigNoRollbackWithoutChange(t *testing.T) {
	f := &fakeSyncer{status: ghsync.Status{Enabled: true}}
	e := newEnvSync(t, f)
	e.st.Close()
	if code := e.do("PUT", "/api/config", map[string]any{"name": "Grace", "sync": true}, nil); code != 500 {
		t.Fatalf("PUT: %d, want 500", code)
	}
	if len(f.enabled) != 1 || !f.enabled[0] {
		t.Fatalf("SetEnabled calls = %v, want [true] and no rollback", f.enabled)
	}
}

// Store errors on the endpoints this change touched are 500s with a message,
// and the sync endpoints, which do not read the store, keep working.
func TestSyncStoreErrors(t *testing.T) {
	f := &fakeSyncer{status: ghsync.Status{Enabled: true, State: "ok", Code: ghsync.CodeOK}}
	e := newEnvSync(t, f)
	e.st.Close()
	for _, path := range []string{"/api/summary", "/api/config"} {
		var out map[string]any
		if code := e.do("GET", path, nil, &out); code != 500 || out["error"] == nil {
			t.Errorf("GET %s with a closed store: %d %v", path, code, out)
		}
	}
	// Sync only: SetEnabled succeeds, then reading the name back fails.
	if code := e.do("PUT", "/api/config", map[string]any{"sync": false}, nil); code != 500 {
		t.Errorf("PUT sync with a closed store: %d, want 500", code)
	}
	var st ghsync.Status
	if code := e.do("GET", "/api/sync", nil, &st); code != 200 || st.Code != ghsync.CodeDisabled {
		t.Errorf("GET /api/sync with a closed store: %d %+v", code, st)
	}
}

// POST /api/sync/run passes on the request's context and returns whatever
// the engine reports, including while sync is off.
func TestRunSyncWhileOff(t *testing.T) {
	off := ghsync.Status{State: "off", Code: ghsync.CodeDisabled, Message: "Sync is off."}
	f := &fakeSyncer{status: off, after: off}
	e := newEnvSync(t, f)
	var st ghsync.Status
	if code := e.do("POST", "/api/sync/run", nil, &st); code != 200 || st.Code != ghsync.CodeDisabled || st.Enabled {
		t.Fatalf("run while off: %d %+v", code, st)
	}
	if f.runs != 1 || f.runCtx.Done() == nil {
		t.Fatalf("RunNow: %d runs, ctx %v", f.runs, f.runCtx)
	}
}
