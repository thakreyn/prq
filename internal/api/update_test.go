package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/thakreyn/prq/internal/store"
	"github.com/thakreyn/prq/internal/update"
)

// newEnvUpdate is newEnv with an update checker that asks a fake GitHub,
// which says v0.4.0 is out. The checker is not started: tests call CheckNow.
func newEnvUpdate(t *testing.T, allowed bool) (*env, *update.Checker, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		json.NewEncoder(w).Encode(map[string]string{"tag_name": "v0.4.0", "html_url": "https://github.com/thakreyn/prq/releases/tag/v0.4.0"})
	}))
	t.Cleanup(gh.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := update.New(update.Config{Current: "v0.3.0", Allowed: allowed, Store: st, URL: gh.URL})
	e := &env{t: t, st: st}
	e.srv = httptest.NewServer(Handler(st, fstest.MapFS{}, nil, "", "v0.3.0", nil, c))
	t.Cleanup(func() { e.srv.Close(); st.Close() })
	return e, c, &hits
}

func TestUpdateStatusInHealthAndSummary(t *testing.T) {
	e, c, _ := newEnvUpdate(t, true)
	var h struct {
		Version string        `json:"version"`
		Update  update.Status `json:"update"`
	}
	e.do("GET", "/api/health", nil, &h)
	if h.Version != "v0.3.0" || h.Update != (update.Status{Enabled: true, Current: "v0.3.0"}) {
		t.Fatalf("before a check: %+v", h)
	}
	c.CheckNow(context.Background())
	want := update.Status{Enabled: true, Current: "v0.3.0", Latest: "v0.4.0", URL: "https://github.com/thakreyn/prq/releases/tag/v0.4.0", Available: true}
	e.do("GET", "/api/health", nil, &h)
	h.Update.CheckedAt = ""
	if h.Update != want {
		t.Fatalf("health.update = %+v, want %+v", h.Update, want)
	}
	var sum struct {
		Update update.Status `json:"update"`
	}
	e.do("GET", "/api/summary", nil, &sum)
	if sum.Update.CheckedAt == "" {
		t.Fatal("summary.update has no checked_at")
	}
	sum.Update.CheckedAt = ""
	if sum.Update != want {
		t.Fatalf("summary.update = %+v", sum.Update)
	}
}

func TestUpdateWithoutChecker(t *testing.T) {
	e := newEnv(t)
	var h struct {
		Update map[string]any `json:"update"`
	}
	e.do("GET", "/api/health", nil, &h)
	if got := keys(h.Update); got != "available,current,enabled" || h.Update["enabled"] != false || h.Update["current"] != "v1.2.3" {
		t.Fatalf("update = %v", h.Update)
	}
	var cfg map[string]any
	e.do("GET", "/api/config", nil, &cfg)
	if cfg["update_check"] != false {
		t.Fatalf("config = %v", cfg)
	}
	if code := e.do("PUT", "/api/config", map[string]any{"update_check": true}, nil); code != 409 {
		t.Fatalf("switch on without a checker: %d, want 409", code)
	}
	if code := e.do("PUT", "/api/config", map[string]any{"update_check": false}, &cfg); code != 200 {
		t.Fatalf("switch off without a checker: %d", code)
	}
}

func TestConfigUpdateCheck(t *testing.T) {
	e, c, _ := newEnvUpdate(t, true)
	put := func(body any) (int, map[string]any) {
		t.Helper()
		var cfg map[string]any
		return e.do("PUT", "/api/config", body, &cfg), cfg
	}
	var cfg map[string]any
	e.do("GET", "/api/config", nil, &cfg)
	if cfg["update_check"] != true {
		t.Fatalf("default config = %v", cfg)
	}
	if code, cfg := put(map[string]any{"update_check": false}); code != 200 || cfg["update_check"] != false || c.On() || c.Status().Enabled {
		t.Fatalf("off: %d %v", code, cfg)
	}
	if v, _ := e.st.Setting("update_check"); v != "off" {
		t.Fatalf("saved = %q", v)
	}
	for _, bad := range []any{"no", nil, 0} {
		if code, _ := put(map[string]any{"update_check": bad}); code != 400 {
			t.Fatalf("update_check %v: %d, want 400", bad, code)
		}
	}
	// A bad name saves nothing, the switch included.
	if code, _ := put(map[string]any{"update_check": true, "name": "a\x01b"}); code != 400 || c.On() {
		t.Fatalf("bad name: %d, on %v", code, c.On())
	}
	if code, cfg := put(map[string]any{"update_check": true, "name": "Ada"}); code != 200 || cfg["update_check"] != true || cfg["name"] != "Ada" || !c.On() {
		t.Fatalf("on: %d %v", code, cfg)
	}
}

func TestConfigUpdateCheckNotAllowed(t *testing.T) {
	e, c, hits := newEnvUpdate(t, false)
	var cfg map[string]any
	e.do("GET", "/api/config", nil, &cfg)
	if cfg["update_check"] != false {
		t.Fatalf("config = %v", cfg)
	}
	var er map[string]string
	if code := e.do("PUT", "/api/config", map[string]any{"update_check": true}, &er); code != 409 || er["error"] == "" {
		t.Fatalf("switch on when not allowed: %d %v", code, er)
	}
	if code := e.do("PUT", "/api/config", map[string]any{"update_check": false}, nil); code != 200 {
		t.Fatalf("switch off when not allowed: %d", code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Start(ctx)
	if hits.Load() != 0 || c.Status().Enabled {
		t.Fatalf("hits %d, status %+v", hits.Load(), c.Status())
	}
}
