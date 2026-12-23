// Package e2e holds prq's end-to-end tests: the real store on a temp file,
// the real sync engine and API handler, and a fake GitHub
// (internal/fakegithub). The migration test also builds and runs the real
// binary and v0.1.0 from its git tag. Nothing here talks to the real GitHub.
//
//	go test ./e2e            all of them
//	go test -short ./e2e     skip the migration test (it builds two binaries)
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thakreyn/prq/docs"
	"github.com/thakreyn/prq/internal/api"
	"github.com/thakreyn/prq/internal/fakegithub"
	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
	"github.com/thakreyn/prq/internal/syncstore"
	"github.com/thakreyn/prq/web"
)

// testToken is a made-up token. The fake GitHub accepts only it.
const testToken = "ghp_e2eFAKEtokenNotReal0000"

// env is one prq: store, engine and API, talking to a fake GitHub.
type env struct {
	t      *testing.T
	gh     *fakegithub.Server
	ghURL  string
	api    string // base URL of the prq API
	store  *store.Store
	engine *ghsync.Engine
	logs   *logBuf
}

type logBuf struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logBuf) logf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.buf, format+"\n", a...)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// newEnv starts prq with sync off by default. The token comes from a
// command, as with gh auth token, so error fixes offer gh commands.
func newEnv(t *testing.T, cfg ghsync.Config) *env {
	t.Helper()
	gh := fakegithub.New(testToken, "me")
	ghSrv := httptest.NewServer(gh)
	t.Cleanup(ghSrv.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "prq.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	logs := &logBuf{}
	cfg.Store = syncstore.New(st)
	cfg.GitHubURL = ghSrv.URL
	cfg.Logf = logs.logf
	if cfg.TokenCmd == nil && cfg.Token == "" {
		cfg.TokenCmd = []string{"echo", testToken}
	}
	if cfg.Interval == 0 {
		cfg.Interval = time.Hour // tests drive runs; the loop only runs on enable
	}
	eng := ghsync.New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); eng.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		t.Fatal(err)
	}
	apiSrv := httptest.NewServer(api.Handler(st, static, docs.API, "", "test", eng, nil))
	t.Cleanup(apiSrv.Close)
	t.Cleanup(func() {
		if strings.Contains(logs.String(), testToken) {
			t.Errorf("the token is in the log:\n%s", logs)
		}
	})
	return &env{t: t, gh: gh, ghURL: ghSrv.URL, api: apiSrv.URL, store: st, engine: eng, logs: logs}
}

// do sends a request to the prq API and decodes the JSON answer into out.
func (e *env) do(method, path string, body any, out any) int {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.api+path, r)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			e.t.Fatalf("%s %s: %v\n%s", method, path, err, data)
		}
	}
	return resp.StatusCode
}

func (e *env) sync() ghsync.Status {
	e.t.Helper()
	var s ghsync.Status
	if code := e.do("GET", "/api/sync", nil, &s); code != 200 {
		e.t.Fatalf("GET /api/sync = %d", code)
	}
	return s
}

func (e *env) run() ghsync.Status {
	e.t.Helper()
	var s ghsync.Status
	if code := e.do("POST", "/api/sync/run", nil, &s); code != 200 {
		e.t.Fatalf("POST /api/sync/run = %d", code)
	}
	return s
}

func (e *env) prs() []store.PR {
	e.t.Helper()
	var out struct {
		PRs []store.PR `json:"prs"`
	}
	e.do("GET", "/api/prs", nil, &out)
	return out.PRs
}

// pr finds the PR with GitHub node ID id, or fails.
func (e *env) pr(id string) store.PR {
	e.t.Helper()
	for _, p := range e.prs() {
		if p.RemoteID != nil && *p.RemoteID == id {
			return p
		}
	}
	e.t.Fatalf("no PR with remote_id %s in %v", id, e.prs())
	return store.PR{}
}

func (e *env) events(prID int64) []store.Event {
	e.t.Helper()
	var out struct {
		Events []store.Event `json:"events"`
	}
	e.do("GET", fmt.Sprintf("/api/events?pr_id=%d", prID), nil, &out)
	return out.Events
}

// eventData decodes the data of prID's newest event of type typ.
func (e *env) eventData(prID int64, typ string) map[string]any {
	e.t.Helper()
	for _, ev := range e.events(prID) { // newest first
		if ev.Type == typ {
			var m map[string]any
			json.Unmarshal(ev.Data, &m)
			return m
		}
	}
	e.t.Fatalf("PR %d has no %s event", prID, typ)
	return nil
}

func (e *env) move(id int64, action string) store.PR {
	e.t.Helper()
	var p store.PR
	if code := e.do("POST", fmt.Sprintf("/api/prs/%d/%s", id, action), map[string]any{}, &p); code != 200 {
		e.t.Fatalf("%s PR %d = %d", action, id, code)
	}
	return p
}

// waitFor polls cond until it holds or 5 seconds pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestMain silences the API's request log unless -v is given.
func TestMain(m *testing.M) {
	flag.Parse()
	if !testing.Verbose() {
		log.SetOutput(io.Discard)
	}
	os.Exit(m.Run())
}
