package ghsync

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClassifyHTTP(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	reset := now.Add(20 * time.Minute)
	cases := []struct {
		name    string
		status  int
		header  map[string]string
		code    string
		fixURL  string
		retryAt time.Time
	}{
		{"bad token", 401, nil, CodeTokenInvalid, "", time.Time{}},
		{"sso with link", 403, map[string]string{"X-GitHub-SSO": "required; url=https://github.com/orgs/acme/sso?authorization_request=x"}, CodeSSORequired, "https://github.com/orgs/acme/sso?authorization_request=x", time.Time{}},
		{"sso link off github", 403, map[string]string{"X-GitHub-SSO": "required; url=https://evil.example/sso"}, CodeSSORequired, ssoDocsURL, time.Time{}},
		{"forbidden", 403, nil, CodeNoAccess, "", time.Time{}},
		{"not found", 404, nil, CodeNoAccess, "", time.Time{}},
		{"primary rate limit", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}, CodeRateLimited, "", reset},
		{"secondary rate limit", 403, map[string]string{"Retry-After": "60"}, CodeRateLimited, "", now.Add(time.Minute)},
		{"429", 429, map[string]string{"Retry-After": "30"}, CodeRateLimited, "", now.Add(30 * time.Second)},
		{"rate limit beats sso", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-GitHub-SSO": "required"}, CodeRateLimited, "", time.Time{}},
		{"server error", 502, nil, CodeOffline, "", time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: c.status, Header: http.Header{}}
			for k, v := range c.header {
				resp.Header.Set(k, v)
			}
			se := classifyHTTP(resp, now)
			if se.code != c.code || se.fixURL != c.fixURL || !se.retryAt.Equal(c.retryAt) {
				t.Fatalf("got %+v, want code %s fixURL %q retryAt %v", se, c.code, c.fixURL, c.retryAt)
			}
		})
	}
}

func TestClassifyGraphQL(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		errs   []gqlError
		header map[string]string
		code   string
	}{
		{"none", nil, nil, ""},
		{"not found", []gqlError{{Type: "NOT_FOUND", Message: "Could not resolve"}}, nil, CodeNoAccess},
		{"saml message", []gqlError{{Type: "FORBIDDEN", Message: "Resource protected by organization SAML enforcement."}}, nil, CodeSSORequired},
		{"sso header", []gqlError{{Type: "FORBIDDEN"}}, map[string]string{"X-GitHub-SSO": "partial-results; organizations=1"}, CodeSSORequired},
		{"sso header, unrelated not found", []gqlError{{Type: "NOT_FOUND", Message: "Could not resolve"}}, map[string]string{"X-GitHub-SSO": "partial-results; organizations=1"}, CodeNoAccess},
		{"sso header, rate limited", []gqlError{{Type: "RATE_LIMITED"}}, map[string]string{"X-GitHub-SSO": "partial-results; organizations=1"}, CodeRateLimited},
		{"rate limited wins", []gqlError{{Type: "NOT_FOUND"}, {Type: "RATE_LIMITED"}}, nil, CodeRateLimited},
		{"unknown", []gqlError{{Type: "SOMETHING", Message: "odd"}}, nil, CodeOffline},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range c.header {
				h.Set(k, v)
			}
			se := classifyGraphQL(c.errs, h, now)
			got := ""
			if se != nil {
				got = se.code
			}
			if got != c.code {
				t.Fatalf("got %q, want %q", got, c.code)
			}
		})
	}
}

func TestStateAndFixForEachCode(t *testing.T) {
	now := time.Now()
	cases := []struct {
		code, state, command string
	}{
		{CodeNoToken, "off", "gh auth login"},
		{CodeGHMissing, "off", "brew install gh"},
		{CodeTokenInvalid, "error", "gh auth refresh"},
		{CodeNoAccess, "warn", "gh auth refresh -s repo"},
		{CodeSSORequired, "warn", ""},
		{CodeRateLimited, "warn", ""},
		{CodeOffline, "warn", ""},
	}
	for _, c := range cases {
		code, msg, fix := describe(&syncError{code: c.code}, now, now.Add(4*time.Minute), false)
		if code != c.code || stateOf(code) != c.state || msg == "" || !strings.HasSuffix(msg, ".") {
			t.Errorf("%s: state %s, message %q", c.code, stateOf(code), msg)
		}
		got := ""
		if fix != nil {
			got = fix.Command
		}
		if got != c.command {
			t.Errorf("%s: fix command %q, want %q", c.code, got, c.command)
		}
	}
	if stateOf(CodeOK) != "ok" || stateOf(CodeDisabled) != "off" {
		t.Error("ok and disabled states")
	}
	if _, msg, _ := describe(&syncError{code: CodeOffline}, now, now.Add(4*time.Minute), false); !strings.Contains(msg, "4m") {
		t.Errorf("offline message should say when it retries: %q", msg)
	}
}

func TestSSOHeaderEndToEnd(t *testing.T) {
	e, _, gh, _ := newEngine(t)
	gh.fail = func(w http.ResponseWriter) bool {
		w.Header().Set("X-GitHub-SSO", "required; url=https://github.com/orgs/acme/sso?authorization_request=abc")
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	s := e.RunNow(context.Background())
	if s.Code != CodeSSORequired || s.State != "warn" || s.Fix == nil || s.Fix.URL != "https://github.com/orgs/acme/sso?authorization_request=abc" {
		t.Fatalf("status = %+v", s)
	}
}

func TestRateLimitedWaitsForReset(t *testing.T) {
	e, _, gh, _ := newEngine(t)
	reset := time.Now().Add(45 * time.Minute).Truncate(time.Second)
	gh.fail = func(w http.ResponseWriter) bool {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	s := e.RunNow(context.Background())
	if s.Code != CodeRateLimited || s.State != "warn" || !strings.Contains(s.Message, "paused until "+reset.Local().Format("15:04")) {
		t.Fatalf("status = %+v", s)
	}
	if s.NextRun == nil || *s.NextRun != reset.UTC().Format(time.RFC3339) {
		t.Fatalf("next run %v, want the reset time %v", s.NextRun, reset.UTC())
	}
}

func TestOffline(t *testing.T) {
	st := newFakeStore()
	e := New(Config{Store: st, Token: testToken, GitHubURL: "http://127.0.0.1:1", DefaultOn: true, Logf: func(string, ...any) {}})
	s := e.RunNow(context.Background())
	if s.Code != CodeOffline || s.State != "warn" || !strings.Contains(s.Message, "retrying in") {
		t.Fatalf("status = %+v", s)
	}
}

func TestTokenNeverLeaks(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600)
	fail := map[string]func(w http.ResponseWriter) bool{
		"401 echoing the header": nil, // the fake rejects any other token and echoes it
		"500": func(w http.ResponseWriter) bool {
			w.WriteHeader(500)
			w.Write([]byte(testToken))
			return true
		},
		"garbage body": func(w http.ResponseWriter) bool {
			w.Write([]byte("not json " + testToken))
			return true
		},
		"graphql error": func(w http.ResponseWriter) bool {
			json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"type": "X", "message": "nope"}}})
			return true
		},
	}
	for name, f := range fail {
		t.Run(name, func(t *testing.T) {
			st := newFakeStore()
			gh, srv := newFakeGitHub(t, "some-other-token")
			gh.fail = f
			logs := &logBuf{}
			cfg := Config{Store: st, TokenCmd: []string{"cat", tokenFile}, GitHubURL: srv.URL, DefaultOn: true, Logf: logs.logf}
			e := New(cfg)
			s := e.RunNow(context.Background())
			if s.Code == CodeOK {
				t.Fatalf("want a failure, got %+v", s)
			}
			chk := Check(context.Background(), cfg)
			b, _ := json.Marshal([]any{s, chk, st.runs})
			for where, text := range map[string]string{"status": string(b), "logs": logs.String()} {
				if strings.Contains(text, testToken) || strings.Contains(text, "TESTTOKEN") {
					t.Fatalf("token in %s: %s", where, text)
				}
			}
		})
	}
}

func TestTokenCommand(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		cmd  []string
		code string
	}{
		{"not on PATH", []string{"prq-no-such-gh-cli"}, CodeGHMissing},
		{"absolute path missing", []string{filepath.Join(dir, "gh")}, CodeGHMissing},
		{"not logged in", []string{"sh", "-c", "echo 'You are not logged into any GitHub hosts.' >&2; exit 1"}, CodeNoToken},
		{"empty output", []string{"true"}, CodeNoToken},
		{"message, not a token", []string{"echo", "no oauth token"}, CodeNoToken},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := readToken(context.Background(), Config{TokenCmd: c.cmd})
			if se := asSyncErrorOrNil(err); se == nil || se.code != c.code {
				t.Fatalf("got %v, want %s", err, c.code)
			}
		})
	}
	tok, err := readToken(context.Background(), Config{TokenCmd: []string{"echo", "gho_abc"}})
	if err != nil || tok != "gho_abc" {
		t.Fatalf("got %q, %v", tok, err)
	}
	tok, err = readToken(context.Background(), Config{Token: " env ", TokenCmd: []string{"prq-no-such-gh-cli"}})
	if err != nil || tok != "env" {
		t.Fatalf("Config.Token should win: %q, %v", tok, err)
	}
}

func TestTokenReReadOn401(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	write := func(v string) { os.WriteFile(tokenFile, []byte(v+"\n"), 0o600) }
	write("old")
	st := newFakeStore()
	gh, srv := newFakeGitHub(t, "old")
	e := New(Config{Store: st, TokenCmd: []string{"cat", tokenFile}, GitHubURL: srv.URL, DefaultOn: true, Logf: func(string, ...any) {}})
	if s := e.RunNow(context.Background()); s.Code != CodeOK {
		t.Fatalf("first run: %+v", s)
	}
	// The user runs gh auth refresh: the old token stops working. The
	// next scheduled run (not RunNow) still has "old" cached, gets a 401,
	// re-reads and retries in the same run.
	write("new")
	gh.mu.Lock()
	gh.token = "new"
	gh.mu.Unlock()
	e.mu.Lock()
	e.next = time.Time{} // the tick is due
	e.mu.Unlock()
	before := gh.requests()
	e.run(context.Background(), false)
	if s := e.Status(); s.Code != CodeOK || gh.requests() != before+2 {
		t.Fatalf("after refresh: %+v, %d requests (want a 401 then a retry)", s, gh.requests()-before)
	}
	// Revoked with no replacement: token_invalid, red.
	gh.mu.Lock()
	gh.token = "neither"
	gh.mu.Unlock()
	s := e.RunNow(context.Background())
	if s.Code != CodeTokenInvalid || s.State != "error" || s.Fix == nil || s.Fix.Command != "gh auth refresh" {
		t.Fatalf("revoked: %+v", s)
	}
}

func TestCheck(t *testing.T) {
	_, srv := newFakeGitHub(t, testToken)
	s := Check(context.Background(), Config{Token: testToken, GitHubURL: srv.URL, DefaultOn: true})
	if s.Code != CodeOK || !strings.Contains(s.Message, "as me") || !s.Enabled {
		t.Fatalf("check = %+v", s)
	}
	st := newFakeStore()
	st.settings[settingKey] = "off"
	s = Check(context.Background(), Config{Store: st, TokenCmd: []string{"true"}, GitHubURL: srv.URL, DefaultOn: true})
	if s.Code != CodeNoToken || s.Enabled || s.Fix == nil || s.Fix.Command != "gh auth login" {
		t.Fatalf("check without token = %+v", s)
	}
	if len(st.runs) != 0 {
		t.Fatal("Check must not write")
	}
}

func TestPerPRErrors(t *testing.T) {
	cases := []struct {
		e    gqlError
		want bool
	}{
		{gqlError{Type: "NOT_FOUND", Path: []any{"nodes", 3.0}}, true},
		{gqlError{Type: "NOT_FOUND", Path: []any{"l12", "pullRequest"}}, true},
		{gqlError{Type: "NOT_FOUND", Path: []any{"search"}}, false},
		{gqlError{Type: "NOT_FOUND"}, false},
		{gqlError{Type: "FORBIDDEN", Path: []any{"l0"}}, false},
		{gqlError{Type: "NOT_FOUND", Path: []any{"labels"}}, false},
	}
	for _, c := range cases {
		if got := perPR(c.e); got != c.want {
			t.Errorf("perPR(%+v) = %v", c.e, got)
		}
	}
}
