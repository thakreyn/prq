package api

import (
	"context"
	"errors"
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
