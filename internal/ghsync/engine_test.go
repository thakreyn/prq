package ghsync

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	m := time.Minute
	cases := []struct {
		interval time.Duration
		failures int
		want     time.Duration
	}{
		{2 * m, 1, 2 * m},
		{2 * m, 2, 4 * m},
		{2 * m, 3, 8 * m},
		{2 * m, 4, 16 * m},
		{2 * m, 5, 30 * m},
		{2 * m, 50, 30 * m},
		{time.Hour, 3, time.Hour},
	}
	for _, c := range cases {
		if got := backoff(c.interval, c.failures); got != c.want {
			t.Errorf("backoff(%v, %d) = %v, want %v", c.interval, c.failures, got, c.want)
		}
	}
}

func TestScheduleAfterSuccessHasJitter(t *testing.T) {
	e := &Engine{cfg: Config{Interval: 2 * time.Minute}, failures: 3}
	now := time.Now()
	at := e.schedule(nil, now)
	if d := at.Sub(now); d < 2*time.Minute || d >= 2*time.Minute+12*time.Second {
		t.Fatalf("next run in %v", d)
	}
	if e.failures != 0 {
		t.Fatal("success should reset the backoff")
	}
	// A partial result (one org needs SSO) keeps the normal pace.
	if d := e.schedule(&syncError{code: CodeSSORequired}, now).Sub(now); d > 3*time.Minute {
		t.Fatalf("sso next run in %v", d)
	}
}

func TestDefaultOnAndSavedSetting(t *testing.T) {
	st := newFakeStore()
	if New(Config{Store: st, DefaultOn: false}).Status().Enabled {
		t.Fatal("default off")
	}
	st.settings[settingKey] = "on"
	if !New(Config{Store: st, DefaultOn: false}).Status().Enabled {
		t.Fatal("a saved on wins over the default")
	}
	st.settings[settingKey] = "off"
	s := New(Config{Store: st, DefaultOn: true}).Status()
	if s.Enabled || s.Code != CodeDisabled || s.State != "off" || s.NextRun != nil {
		t.Fatalf("a saved off wins over the default: %+v", s)
	}
}

func TestStatusFromLastRecordedRun(t *testing.T) {
	st := newFakeStore()
	st.runs = []SyncRun{{StartedAt: ago(time.Minute), FinishedAt: ago(time.Minute), Code: CodeNoAccess, Added: 2}}
	s := New(Config{Store: st, DefaultOn: true}).Status()
	if s.Code != CodeNoAccess || s.LastRun == nil || s.Added != 2 {
		t.Fatalf("status = %+v", s)
	}
}

func TestRunNowWhileDisabledDoesNothing(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	if err := e.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	s := e.RunNow(context.Background())
	if s.Code != CodeDisabled || gh.requests() != 0 || len(st.runs) != 0 {
		t.Fatalf("status %+v, %d requests", s, gh.requests())
	}
}

func waitHit(t *testing.T, gh *fakeGitHub) {
	t.Helper()
	select {
	case <-gh.hits:
	case <-time.After(5 * time.Second):
		t.Fatal("no request to GitHub")
	}
}

func TestLoopTogglesWithoutRestart(t *testing.T) {
	st := newFakeStore()
	gh, srv := newFakeGitHub(t, testToken)
	e := New(Config{Store: st, Token: testToken, GitHubURL: srv.URL, DefaultOn: false, Interval: time.Hour, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); e.Start(ctx) }()
	defer func() { cancel(); wg.Wait() }()

	select {
	case <-gh.hits:
		t.Fatal("synced while off")
	case <-time.After(50 * time.Millisecond):
	}

	// On: saved, and a sync runs right away despite the hour-long interval.
	if err := e.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	waitHit(t, gh)
	if st.settings[settingKey] != "on" {
		t.Fatalf("setting = %q", st.settings[settingKey])
	}

	// Off: saved, status muted, and no more ticks even when one is due.
	if err := e.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s := e.Status(); s.Enabled || s.Code != CodeDisabled || st.settings[settingKey] != "off" {
		t.Fatalf("status %+v, setting %q", s, st.settings[settingKey])
	}
	for len(gh.hits) > 0 {
		<-gh.hits
	}
	select {
	case <-gh.hits:
		t.Fatal("synced while off")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLoopTicksAndStatusIsConcurrencySafe(t *testing.T) {
	st := newFakeStore()
	gh, srv := newFakeGitHub(t, testToken)
	e := New(Config{Store: st, Token: testToken, GitHubURL: srv.URL, DefaultOn: true, Interval: 10 * time.Millisecond, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Start(ctx); close(done) }()
	for range 3 {
		waitHit(t, gh)
		_ = e.Status()
	}
	go e.RunNow(ctx)
	_ = e.Status()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
}

func TestTogglingDoesNotBypassRateLimit(t *testing.T) {
	e, _, gh, _ := newEngine(t)
	reset := time.Now().Add(time.Hour)
	gh.fail = func(w http.ResponseWriter) bool {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}
	e.RunNow(context.Background())
	n := gh.requests()
	// Already on: a no-op that keeps the schedule.
	if err := e.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if s := e.Status(); s.NextRun == nil || *s.NextRun < reset.Add(-time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("next run moved: %+v", s)
	}
	// Off and on again, then Retry: still waits for GitHub's time.
	e.SetEnabled(false)
	e.SetEnabled(true)
	e.RunNow(context.Background())
	e.run(context.Background(), false)
	if gh.requests() != n {
		t.Fatalf("%d requests during the rate limit", gh.requests()-n)
	}
	if s := e.Status(); s.Code != CodeRateLimited || s.NextRun == nil || *s.NextRun < reset.Add(-time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("status = %+v", s)
	}
}

func TestLoopTickAfterRunNowWaits(t *testing.T) {
	e, _, gh, _ := newEngine(t)
	e.RunNow(context.Background())
	// A loop tick that was due before RunNow finished finds next moved on.
	e.run(context.Background(), false)
	if gh.requests() != 1 {
		t.Fatalf("%d requests, want 1: the tick ran back to back", gh.requests())
	}
}
