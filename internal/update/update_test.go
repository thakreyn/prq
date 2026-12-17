package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// settings is an in-memory Settings.
type settings struct {
	mu   sync.Mutex
	m    map[string]string
	fail error // SetSetting returns this when set
}

func newSettings() *settings { return &settings{m: map[string]string{}} }

func (s *settings) Setting(k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k], nil
}

func (s *settings) SetSetting(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	if v == "" {
		delete(s.m, k)
	} else {
		s.m[k] = v
	}
	return nil
}

// releases is a fake GitHub latest-release endpoint.
type releases struct {
	mu     sync.Mutex
	tag    string
	url    string
	status int // 0: 200 with the release
	hits   atomic.Int32
	agent  string
	ifNone string
}

func (r *releases) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.hits.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agent, r.ifNone = req.Header.Get("User-Agent"), req.Header.Get("If-None-Match")
	if req.Header.Get("Authorization") != "" {
		http.Error(w, "no token expected", http.StatusBadRequest)
		return
	}
	etag := `"` + r.tag + `"`
	if r.ifNone == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.status != 0 {
		w.WriteHeader(r.status)
		return
	}
	w.Header().Set("ETag", etag)
	url := r.url
	if url == "" {
		url = releasePrefix + "tag/" + r.tag
	}
	json.NewEncoder(w).Encode(map[string]any{"tag_name": r.tag, "html_url": url, "assets": []any{}})
}

func (r *releases) set(tag, url string, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tag, r.url, r.status = tag, url, status
}

type logs struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logs) logf(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, f+"\n", a...)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func setup(t *testing.T, current, latest string) (*releases, *settings, *logs, Config) {
	t.Helper()
	rel := &releases{tag: latest}
	srv := httptest.NewServer(rel)
	t.Cleanup(srv.Close)
	st, lg := newSettings(), &logs{}
	return rel, st, lg, Config{Current: current, Allowed: true, Store: st, URL: srv.URL, Logf: lg.logf}
}

func TestAvailable(t *testing.T) {
	for _, tc := range []struct {
		current, latest string
		want            bool
	}{
		{"v0.3.0", "v0.4.0", true},
		{"v0.3.0", "v0.3.1", true},
		{"v0.3.0", "v0.3.0", false},
		{"v0.4.0", "v0.3.0", false},
		{"v0.3.0+dirty", "v0.3.0", false},
		{"v0.3.0+dirty", "v0.3.1", true},
		{"v1.0.0", "v0.9.9", false},
		// A commit after v0.3.0 builds as a pseudo-version of v0.3.1: newer
		// than v0.3.0, older than the v0.3.1 release.
		{"v0.3.1-0.20261210120000-abcdef123456", "v0.3.0", false},
		{"v0.3.1-0.20261210120000-abcdef123456", "v0.3.1", true},
		{"v0.3.1-0.20261210120000-abcdef123456+dirty", "v0.4.0", true},
	} {
		t.Run(tc.current+"_vs_"+tc.latest, func(t *testing.T) {
			_, _, _, cfg := setup(t, tc.current, tc.latest)
			st := New(cfg).CheckNow(context.Background())
			if st.Latest != tc.latest || st.Available != tc.want || !st.Enabled {
				t.Fatalf("status = %+v, want latest %s available %v", st, tc.latest, tc.want)
			}
		})
	}
}

func TestCheckNowSavesAndReloads(t *testing.T) {
	rel, _, lg, cfg := setup(t, "v0.3.0", "v0.4.0")
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	cfg.Now = func() time.Time { return now }
	c := New(cfg)
	if s := c.Status(); s.Latest != "" || s.Available || s.CheckedAt != "" {
		t.Fatalf("before any check: %+v", s)
	}
	s := c.CheckNow(context.Background())
	want := Status{Enabled: true, Current: "v0.3.0", Latest: "v0.4.0", URL: releasePrefix + "tag/v0.4.0", Available: true, CheckedAt: "2026-12-17T09:00:00Z"}
	if s != want {
		t.Fatalf("status = %+v, want %+v", s, want)
	}
	if rel.agent != "prq/v0.3.0" {
		t.Errorf("User-Agent = %q", rel.agent)
	}
	if !strings.Contains(lg.String(), "prq v0.4.0 is available (running v0.3.0)") {
		t.Errorf("log = %q", lg)
	}
	// A new checker, as after a restart, has the answer without asking.
	if got := New(cfg).Status(); got != want {
		t.Fatalf("after restart: %+v", got)
	}
	if rel.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", rel.hits.Load())
	}
	// Asking again sends the ETag; a 304 keeps the answer and moves checked_at.
	now = now.Add(24 * time.Hour)
	s = New(cfg).CheckNow(context.Background())
	if rel.ifNone != `"v0.4.0"` || s.Latest != "v0.4.0" || s.CheckedAt != "2026-12-18T09:00:00Z" {
		t.Fatalf("304: If-None-Match %q, status %+v", rel.ifNone, s)
	}
}

func TestBadAnswersKeepTheLastOne(t *testing.T) {
	rel, _, lg, cfg := setup(t, "v0.3.0", "v0.4.0")
	c := New(cfg)
	c.CheckNow(context.Background())
	for _, tc := range []struct {
		name, tag, url string
		status         int
	}{
		{"rate limited", "v0.5.0", "", http.StatusForbidden},
		{"not found", "v0.5.0", "", http.StatusNotFound},
		{"tag is not a version", "latest", "", 0},
		{"pre-release tag", "v0.5.0-rc.1", "", 0},
		{"short tag", "v1", "", 0},
		{"page elsewhere", "v0.5.0", "https://evil.example/prq/releases/tag/v0.5.0", 0},
		{"page on another repo", "v0.5.0", "https://github.com/other/prq/releases/tag/v0.5.0", 0},
		{"quote in page", "v0.5.0", releasePrefix + `tag/v0.5.0"><script>`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel.set(tc.tag, tc.url, tc.status)
			s := c.CheckNow(context.Background())
			if s.Latest != "v0.4.0" || s.URL != releasePrefix+"tag/v0.4.0" {
				t.Fatalf("status = %+v, want the last good answer", s)
			}
		})
	}
	if !strings.Contains(lg.String(), "GitHub answered 403; trying again in 6h0m0s") {
		t.Errorf("log = %q", lg)
	}
}

func TestUnreachable(t *testing.T) {
	_, _, lg, cfg := setup(t, "v0.3.0", "v0.4.0")
	cfg.URL = "http://127.0.0.1:1/nothing"
	s := New(cfg).CheckNow(context.Background())
	if s.Latest != "" || s.Available || !strings.Contains(lg.String(), "GitHub could not be reached") {
		t.Fatalf("status %+v, log %q", s, lg)
	}
}

func TestDevBuildsNeverCheck(t *testing.T) {
	for _, v := range []string{"dev", "", "(devel)", "1.2.3"} {
		rel, _, _, cfg := setup(t, v, "v0.4.0")
		cfg.Delay = time.Millisecond
		c := New(cfg)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		c.Start(ctx) // returns at once
		cancel()
		if rel.hits.Load() != 0 || c.Status().Enabled || c.Status().Available {
			t.Fatalf("%q: hits %d, status %+v", v, rel.hits.Load(), c.Status())
		}
	}
}

// run starts c in the background and returns a stop func that waits for it.
func run(c *Checker) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Start(ctx) }()
	return func() { cancel(); <-done }
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStartChecksAfterDelayThenEveryInterval(t *testing.T) {
	rel, _, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	cfg.Delay, cfg.Interval = 30*time.Millisecond, 80*time.Millisecond
	c := New(cfg)
	start := time.Now()
	stop := run(c)
	defer stop()
	waitFor(t, "the first check", func() bool { return rel.hits.Load() >= 1 })
	if d := time.Since(start); d < cfg.Delay {
		t.Fatalf("first check after %s, before the %s delay", d, cfg.Delay)
	}
	waitFor(t, "the second check", func() bool { return rel.hits.Load() >= 2 })
	if !c.Status().Available {
		t.Fatalf("status = %+v", c.Status())
	}
}

func TestStartWaitsOutAFreshAnswer(t *testing.T) {
	rel, _, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	New(cfg).CheckNow(context.Background()) // as if checked just before a restart
	cfg.Delay = time.Millisecond            // Interval stays 24h
	stop := run(New(cfg))
	time.Sleep(100 * time.Millisecond)
	stop()
	if n := rel.hits.Load(); n != 1 {
		t.Fatalf("hits = %d, want 1: a restart must not ask again", n)
	}
}

func TestNotAllowedNeverChecks(t *testing.T) {
	rel, _, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	cfg.Allowed, cfg.Delay = false, time.Millisecond
	c := New(cfg)
	stop := run(c)
	time.Sleep(50 * time.Millisecond)
	stop()
	if rel.hits.Load() != 0 || c.Status().Enabled || c.Allowed() {
		t.Fatalf("hits %d, status %+v", rel.hits.Load(), c.Status())
	}
}

func TestSwitchOffAndOn(t *testing.T) {
	rel, st, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	cfg.Delay = 20 * time.Millisecond
	c := New(cfg)
	if err := c.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if v, _ := st.Setting(offSetting); v != "off" || c.On() || c.Status().Enabled {
		t.Fatalf("after off: setting %q, on %v, status %+v", v, c.On(), c.Status())
	}
	// The switch survives a restart.
	c = New(cfg)
	if c.On() {
		t.Fatal("switched off, but on after a restart")
	}
	stop := run(c)
	defer stop()
	time.Sleep(80 * time.Millisecond)
	if rel.hits.Load() != 0 {
		t.Fatalf("checked while off: %d", rel.hits.Load())
	}
	// Switching on checks at once, the delay having passed.
	if err := c.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if v, _ := st.Setting(offSetting); v != "" {
		t.Fatalf("setting after on = %q", v)
	}
	waitFor(t, "a check after switching on", func() bool { return rel.hits.Load() == 1 })
	if !c.Status().Enabled || !c.Status().Available {
		t.Fatalf("status = %+v", c.Status())
	}
}

func TestSetEnabledSaveFails(t *testing.T) {
	_, st, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	c := New(cfg)
	st.fail = fmt.Errorf("disk full")
	if err := c.SetEnabled(false); err == nil || !c.On() {
		t.Fatalf("err %v, on %v: a failed save must change nothing", err, c.On())
	}
}

func TestBadCacheIsIgnored(t *testing.T) {
	_, st, _, cfg := setup(t, "v0.3.0", "v0.4.0")
	for _, v := range []string{"not json", `{"version":"v9.9.9","url":"https://evil.example/x"}`} {
		st.m[cacheSetting] = v
		if s := New(cfg).Status(); s.Latest != "" || s.Available {
			t.Fatalf("cache %q gave %+v", v, s)
		}
	}
}
