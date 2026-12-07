package ghsync

import (
	"context"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockingGitHub holds every request until release is closed or the
// client gives up, and reports each arrival on started.
func blockingGitHub(t *testing.T, gh *fakeGitHub) (started chan struct{}, release func()) {
	started = make(chan struct{}, 10)
	done := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(done) }) }
	t.Cleanup(release)
	gh.fail = func(w http.ResponseWriter) bool {
		started <- struct{}{}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		return false
	}
	return started, release
}

func TestStartStopsOnCancelWithoutLeaks(t *testing.T) {
	before := runtime.NumGoroutine()
	e, st, gh, _ := newEngine(t)
	started, release := blockingGitHub(t, gh)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Start(ctx); close(done) }()
	<-started // a run is in flight
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	release()
	if len(st.runs) != 0 {
		t.Fatalf("a cancelled run was recorded: %+v", st.runs)
	}
	e.http.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+2 { // +2: the test server's own
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("%d goroutines, %d before:\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDisablingCancelsRunInFlight(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	started, _ := blockingGitHub(t, gh)
	result := make(chan Status)
	go func() { result <- e.RunNow(context.Background()) }()
	<-started
	if err := e.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-result:
		if s.Code != CodeDisabled || len(st.runs) != 0 {
			t.Fatalf("status %+v, runs %+v", s, st.runs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("disabling did not stop the run")
	}
}

func TestRunNowCancelledWhileWaitingForRun(t *testing.T) {
	e, _, gh, _ := newEngine(t)
	started, release := blockingGitHub(t, gh)
	go e.RunNow(context.Background())
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.RunNow(ctx) // must return although another run holds the lock
	release()
}

func TestTimeoutIsOffline(t *testing.T) {
	e, st, gh, _ := newEngine(t)
	blockingGitHub(t, gh)
	e.http = &http.Client{Timeout: 50 * time.Millisecond}
	s := e.RunNow(context.Background())
	if s.Code != CodeOffline || s.State != "warn" || len(st.runs) != 1 || !strings.Contains(st.runs[0].Error, "Timeout") {
		t.Fatalf("status %+v, runs %+v", s, st.runs)
	}
}

func TestEnableRunsAtOnceAndPersists(t *testing.T) {
	st := newFakeStore()
	gh, srv := newFakeGitHub(t, testToken)
	e := New(Config{Store: st, Token: testToken, GitHubURL: srv.URL, Interval: time.Hour, Logf: func(string, ...any) {}})
	if e.Status().Enabled {
		t.Fatal("DefaultOn is false")
	}
	if err := e.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	// A new engine, as after a restart, reads the saved choice.
	if !New(Config{Store: st}).Status().Enabled {
		t.Fatal("not persisted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Start(ctx)
	waitHit(t, gh)
	e.SetEnabled(false)
	if New(Config{Store: st, DefaultOn: true}).Status().Enabled {
		t.Fatal("off not persisted")
	}
}

func TestCheckOutcomes(t *testing.T) {
	ctx := context.Background()
	httpFail := func(status int, header map[string]string) func(w http.ResponseWriter) bool {
		return func(w http.ResponseWriter) bool {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			return true
		}
	}
	reset := time.Now().Add(30 * time.Minute)
	cases := []struct {
		name     string
		cfg      Config
		fail     func(w http.ResponseWriter) bool
		code     string
		contains string
	}{
		{"ok", Config{Token: testToken}, nil, CodeOK, "as me"},
		{"no token", Config{TokenCmd: []string{"true"}}, nil, CodeNoToken, "token"},
		{"empty token command", Config{TokenCmd: []string{}}, nil, CodeNoToken, "token"},
		{"gh missing", Config{TokenCmd: []string{"prq-no-such-gh-cli"}}, nil, CodeGHMissing, "PATH"},
		{"token invalid", Config{Token: "wrong"}, nil, CodeTokenInvalid, "expired"},
		{"sso", Config{Token: testToken}, httpFail(403, map[string]string{"X-GitHub-SSO": "required; url=https://github.com/orgs/a/sso"}), CodeSSORequired, "SSO"},
		{"no access", Config{Token: testToken}, httpFail(404, nil), CodeNoAccess, "PRQ_GITHUB_TOKEN"},
		{"rate limited", Config{Token: testToken}, httpFail(403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}), CodeRateLimited, reset.Local().Format("15:04")},
		{"bad response", Config{Token: testToken}, func(w http.ResponseWriter) bool { w.Write([]byte(`{"data":{"viewer":5}}`)); return true }, CodeOffline, "unexpected viewer"},
		{"bad rate limit", Config{Token: testToken}, func(w http.ResponseWriter) bool {
			w.Write([]byte(`{"data":{"viewer":{"login":"me"},"rateLimit":"x"}}`))
			return true
		}, CodeOffline, "unexpected rateLimit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh, srv := newFakeGitHub(t, testToken)
			gh.fail = c.fail
			c.cfg.GitHubURL = srv.URL
			s := Check(ctx, c.cfg)
			if s.Code != c.code || s.State != stateOf(c.code) || !strings.Contains(s.Message, c.contains) {
				t.Fatalf("got %+v, want %s containing %q", s, c.code, c.contains)
			}
			if gh.requests() > 1 {
				t.Fatalf("Check made %d requests", gh.requests())
			}
		})
	}
	t.Run("offline", func(t *testing.T) {
		s := Check(ctx, Config{Token: testToken, GitHubURL: "http://127.0.0.1:1"})
		if s.Code != CodeOffline || !strings.Contains(s.Message, "Can't reach GitHub:") || strings.Contains(s.Message, testToken) {
			t.Fatalf("got %+v", s)
		}
	})
	t.Run("sync off", func(t *testing.T) {
		_, srv := newFakeGitHub(t, testToken)
		st := newFakeStore()
		st.settings[settingKey] = "off"
		s := Check(ctx, Config{Store: st, Token: testToken, GitHubURL: srv.URL, DefaultOn: true})
		if s.Code != CodeOK || s.Enabled || !strings.Contains(s.Message, "Sync is off") {
			t.Fatalf("got %+v", s)
		}
	})
}

func TestTokenFromCommandAndEngineCodes(t *testing.T) {
	for _, c := range []struct {
		cmd  []string
		code string
		fix  string
	}{
		{[]string{"true"}, CodeNoToken, "gh auth login"},
		{[]string{"prq-no-such-gh-cli"}, CodeGHMissing, "brew install gh"},
	} {
		st := newFakeStore()
		e := New(Config{Store: st, TokenCmd: c.cmd, DefaultOn: true, Logf: func(string, ...any) {}})
		s := e.RunNow(context.Background())
		if s.Code != c.code || s.State != "off" || s.Fix == nil || s.Fix.Command != c.fix || st.runs[0].Code != c.code {
			t.Fatalf("%v: %+v", c.cmd, s)
		}
	}
}
