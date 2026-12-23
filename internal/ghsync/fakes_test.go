package ghsync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

// fakeStore is an in-memory Store with the same state machine and errors
// as internal/store.
type fakeStore struct {
	mu       sync.Mutex
	prs      []*fakePR
	moves    []fakeMove
	settings map[string]string
	runs     []SyncRun
	syncSets int
}

type fakePR struct {
	PR
	Link, Title, Requester, CreatedAt, UpdatedAt, Source string
}

type fakeMove struct {
	ID     int64
	Action string
	Data   map[string]any
}

func newFakeStore() *fakeStore { return &fakeStore{settings: map[string]string{}} }

func nowStr() string { return time.Now().UTC().Format(store.TimeFormat) }

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(store.TimeFormat) }

// put adds a PR as if the user had added it by hand.
func (f *fakeStore) put(link, repo string, number int64, status, updatedAt string) *fakePR {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := number
	p := &fakePR{PR: PR{ID: int64(len(f.prs) + 1), Repo: repo, Number: &n, Status: status}, Link: link, CreatedAt: updatedAt, UpdatedAt: updatedAt}
	f.prs = append(f.prs, p)
	return p
}

func (f *fakeStore) get(id int64) fakePR {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.prs[id-1]
}

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prs)
}

func (f *fakeStore) actions(id int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.moves {
		if m.ID == id {
			out = append(out, m.Action)
		}
	}
	return out
}

func copyPR(p *fakePR) *PR { c := p.PR; return &c }

func (f *fakeStore) CreatePR(in NewPR) (*PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.prs {
		if p.Link == in.Link {
			return nil, fmt.Errorf("%w: duplicate link", store.ErrConflict)
		}
	}
	n, rid := in.Number, in.RemoteID
	now := nowStr()
	created := in.CreatedAt
	if created == "" {
		created = now
	}
	p := &fakePR{PR: PR{ID: int64(len(f.prs) + 1), Repo: in.Repo, Number: &n, Status: "queued", RemoteID: &rid},
		Link: in.Link, Title: in.Title, Requester: in.Requester, CreatedAt: created, UpdatedAt: now, Source: in.Source}
	f.prs = append(f.prs, p)
	return copyPR(p), nil
}

var fakeMoves = map[string]struct {
	from []string
	to   string
}{
	"pick":    {[]string{"queued"}, "reviewing"},
	"comment": {[]string{"reviewing"}, "waiting_on_author"},
	"resume":  {[]string{"waiting_on_author"}, "reviewing"},
	"done":    {[]string{"reviewing", "waiting_on_author"}, "done"},
	"drop":    {[]string{"queued", "reviewing", "waiting_on_author"}, "dropped"},
	"requeue": {[]string{"reviewing", "waiting_on_author"}, "queued"},
	"reopen":  {[]string{"done", "dropped"}, "queued"},
}

func (f *fakeStore) MoveWithData(id int64, action, note string, data map[string]any) (*PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || int(id) > len(f.prs) {
		return nil, fmt.Errorf("%w: PR", store.ErrNotFound)
	}
	p := f.prs[id-1]
	m := fakeMoves[action]
	ok := false
	for _, s := range m.from {
		ok = ok || s == p.Status
	}
	if !ok {
		return nil, fmt.Errorf("%w: cannot %s a PR that is %s", store.ErrConflict, action, p.Status)
	}
	p.Status, p.UpdatedAt = m.to, nowStr()
	if data["source"] != "github" {
		p.LastManualMove = p.UpdatedAt
		if action == "reopen" {
			p.LastManualReopen = p.UpdatedAt
		}
	}
	f.moves = append(f.moves, fakeMove{id, action, data})
	return copyPR(p), nil
}

func (f *fakeStore) FindByRepoNumber(host, repo string, number int64) (*PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.prs {
		if strings.Contains(p.Link, host) && strings.EqualFold(p.Repo, repo) && p.Number != nil && *p.Number == number {
			return copyPR(p), nil
		}
	}
	return nil, fmt.Errorf("%w: PR", store.ErrNotFound)
}

func (f *fakeStore) ListTrackedGitHub() ([]*PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*PR
	for _, p := range f.prs {
		if strings.Contains(p.Link, "github.com") && (p.Status == "queued" || p.Status == "reviewing" || p.Status == "waiting_on_author") {
			out = append(out, copyPR(p))
		}
	}
	return out, nil
}

func (f *fakeStore) ListApprovedGitHub(since string) ([]*PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := map[int64]any{}
	for _, m := range f.moves {
		if m.Action == "done" {
			last[m.ID] = m.Data["github_event"]
		}
	}
	var out []*PR
	for _, p := range f.prs {
		if p.Status == "done" && last[p.ID] == evApproved && !newer(since, p.UpdatedAt) {
			out = append(out, copyPR(p))
		}
	}
	return out, nil
}

func (f *fakeStore) SetSyncFields(id int64, remoteID, lastReviewSHA *string, syncedAt string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.prs[id-1]
	// Nil or empty leaves the column as is, as in the real store.
	if remoteID != nil && *remoteID != "" {
		p.RemoteID = remoteID
	}
	if lastReviewSHA != nil && *lastReviewSHA != "" {
		p.LastReviewSHA = lastReviewSHA
	}
	if syncedAt != "" {
		p.SyncedAt = &syncedAt
	}
	f.syncSets++
	return nil
}

func (f *fakeStore) RecordSyncRun(r SyncRun) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, r)
	return nil
}

func (f *fakeStore) LastSyncRun() (*SyncRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) == 0 {
		return nil, nil
	}
	r := f.runs[len(f.runs)-1]
	return &r, nil
}

func (f *fakeStore) Setting(key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settings[key], nil
}

func (f *fakeStore) SetSetting(key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[key] = value
	return nil
}

// fakeGitHub answers the GraphQL queries ghsync sends from canned PRs.
type fakeGitHub struct {
	mu        sync.Mutex
	token     string // the only token it accepts
	viewer    string
	requested []map[string]any          // search results, one page unless pageSize is set
	pageSize  int                       // >0 splits search into pages
	nodes     map[string]map[string]any // by node ID
	repos     map[string]map[string]any // by "owner/name#number"
	fail      func(w http.ResponseWriter) bool
	partial   []gqlError  // errors sent alongside data
	header    http.Header // extra response headers
	onRequest func()      // runs before answering, e.g. to move a PR mid-fetch
	queries   []string
	vars      []map[string]any
	hits      chan struct{}
}

func newFakeGitHub(t *testing.T, token string) (*fakeGitHub, *httptest.Server) {
	g := &fakeGitHub{token: token, viewer: "me", nodes: map[string]map[string]any{}, repos: map[string]map[string]any{}, hits: make(chan struct{}, 100)}
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	return g, srv
}

func (g *fakeGitHub) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.queries)
}

// pr adds an open, closed or merged PR known to GitHub and returns its node.
func (g *fakeGitHub) pr(id, repo string, number int64, state string) map[string]any {
	n := map[string]any{
		"id": id, "number": number, "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		"title": "Title of " + id, "state": state, "createdAt": ago(48 * time.Hour), "updatedAt": ago(48 * time.Hour),
		"closedAt": nil, "mergedAt": nil,
		"author":             map[string]any{"login": "alice"},
		"repository":         map[string]any{"nameWithOwner": repo},
		"reviews":            map[string]any{"nodes": []any{}},
		"recent":             map[string]any{"nodes": []any{}},
		"viewerLatestReview": nil,
		"timelineItems":      map[string]any{"nodes": []any{}},
	}
	g.mu.Lock()
	g.nodes[id] = n
	g.repos[fmt.Sprintf("%s#%d", repo, number)] = n
	g.mu.Unlock()
	return n
}

// reviewedBy adds a submitted review an hour ago to reviews (which GitHub
// filters to submitted states) and sets viewerLatestReview for the
// viewer's. The review has a summary, so it is never a thread reply.
func reviewedBy(n map[string]any, viewer bool, state, sha string) map[string]any {
	return reviewAt(n, viewer, state, sha, ago(time.Hour), "Some notes")
}

var reviewSeq int

// reviewAt is reviewedBy with a time and a summary.
func reviewAt(n map[string]any, viewer bool, state, sha, at, body string) map[string]any {
	reviewSeq++
	r := map[string]any{"id": fmt.Sprintf("R_%d", reviewSeq), "viewerDidAuthor": viewer, "state": state, "body": body,
		"submittedAt": at, "commit": map[string]any{"oid": sha}}
	if state != "PENDING" {
		nodes := n["reviews"].(map[string]any)["nodes"].([]any)
		n["reviews"] = map[string]any{"nodes": append(nodes, r)}
	}
	if state == "COMMENTED" {
		// The same map: a test sets "comments" on r to shape the reply check.
		nodes := n["recent"].(map[string]any)["nodes"].([]any)
		n["recent"] = map[string]any{"nodes": append(nodes, r)}
	}
	if viewer {
		n["viewerLatestReview"] = r
	}
	bump(n, at)
	return r
}

// bump moves updatedAt forward to at, as any activity does on GitHub.
func bump(n map[string]any, at string) {
	if u, _ := n["updatedAt"].(string); newer(at, u) {
		n["updatedAt"] = at
	}
}

// comments sets the first comments of review r: true for a reply in an
// existing thread, false for a new comment. total is the comment count.
func comments(r map[string]any, total int, replies ...bool) {
	nodes := []any{}
	for _, reply := range replies {
		var to any
		if reply {
			to = map[string]any{"id": "C_1"}
		}
		nodes = append(nodes, map[string]any{"replyTo": to})
	}
	r["comments"] = map[string]any{"totalCount": total, "nodes": nodes}
}

// timeline adds a review request ("req") or removal ("rm") for a user
// login or, with team set, a team slug.
func timeline(n map[string]any, kind, who string, team bool, at string) {
	typ := requestedEvent
	if kind == "rm" {
		typ = removedEvent
	}
	rv := map[string]any{"login": who}
	if team {
		rv = map[string]any{"slug": who}
	}
	nodes := n["timelineItems"].(map[string]any)["nodes"].([]any)
	n["timelineItems"] = map[string]any{"nodes": append(nodes, map[string]any{"__typename": typ, "createdAt": at, "requestedReviewer": rv})}
	bump(n, at)
}

// closeAt marks a fake PR closed or merged at a time, as GitHub would:
// updatedAt moves with it.
func closeAt(n map[string]any, state, at string) {
	n["state"], n["closedAt"], n["updatedAt"] = state, at, at
	if state == "MERGED" {
		n["mergedAt"] = at
	}
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	select {
	case g.hits <- struct{}{}:
	default:
	}
	if r.URL.Path != "/graphql" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	g.mu.Lock()
	g.queries = append(g.queries, body.Query)
	g.vars = append(g.vars, body.Variables)
	hook, fail := g.onRequest, g.fail
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fail != nil && fail(w) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Header.Get("Authorization") != "bearer "+g.token {
		// Echo the header back, as a hostile or buggy server might, to
		// prove ghsync never passes response bodies on.
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"message":"Bad credentials","got":%q}`, r.Header.Get("Authorization"))
		return
	}
	data := map[string]any{}
	if strings.Contains(body.Query, "viewer { login }") {
		data["viewer"] = map[string]any{"login": g.viewer}
		data["rateLimit"] = map[string]any{"remaining": 4990, "resetAt": nowStr()}
	}
	if strings.Contains(body.Query, "search(") {
		start := 0
		if a, ok := body.Variables["after"].(string); ok {
			fmt.Sscanf(a, "c%d", &start)
		}
		end := len(g.requested)
		if g.pageSize > 0 && start+g.pageSize < end {
			end = start + g.pageSize
		}
		nodes := make([]any, 0)
		for _, n := range g.requested[start:end] {
			nodes = append(nodes, n)
		}
		data["search"] = map[string]any{
			"pageInfo": map[string]any{"hasNextPage": end < len(g.requested), "endCursor": fmt.Sprintf("c%d", end)},
			"nodes":    nodes,
		}
	}
	if ids, ok := body.Variables["ids"].([]any); ok {
		out := make([]any, len(ids))
		for i, id := range ids {
			if n, ok := g.nodes[id.(string)]; ok {
				out[i] = n
			}
		}
		data["nodes"] = out
	}
	for i := 0; ; i++ {
		o, ok := body.Variables[fmt.Sprintf("o%d", i)]
		if !ok {
			break
		}
		key := fmt.Sprintf("%s/%s#%v", o, body.Variables[fmt.Sprintf("n%d", i)], body.Variables[fmt.Sprintf("p%d", i)])
		var pr any
		if n, ok := g.repos[key]; ok {
			pr = n
		}
		data[fmt.Sprintf("l%d", i)] = map[string]any{"pullRequest": pr}
	}
	for k, v := range g.header {
		w.Header()[k] = v
	}
	w.Header().Set("X-RateLimit-Remaining", "4990")
	resp := map[string]any{"data": data}
	if len(g.partial) > 0 {
		resp["errors"] = g.partial
	}
	json.NewEncoder(w).Encode(resp)
}

// logBuf collects Logf output.
type logBuf struct {
	mu   sync.Mutex
	logs []string
}

func (l *logBuf) logf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.logs = append(l.logs, fmt.Sprintf(format, a...))
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.logs, "\n")
}

const testToken = "ghp_TESTTOKENdoNotLeak123"

// newEngine wires an Engine to a fake store and fake GitHub, enabled.
func newEngine(t *testing.T) (*Engine, *fakeStore, *fakeGitHub, *logBuf) {
	t.Helper()
	st := newFakeStore()
	gh, srv := newFakeGitHub(t, testToken)
	logs := &logBuf{}
	e := New(Config{Store: st, Token: testToken, GitHubURL: srv.URL, DefaultOn: true, Logf: logs.logf, Interval: time.Minute})
	return e, st, gh, logs
}
