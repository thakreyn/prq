package e2e

import (
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/thakreyn/prq/internal/fakegithub"
)

// oldVersion is the release before the schema migration.
const oldVersion = "v0.1.0"

// oldBinary builds prq at oldVersion from its git tag, in a temp dir. It
// skips when git or the tag is not available (a shallow clone, a source
// tarball).
func oldBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds two binaries; skipped with -short")
	}
	root := repoRoot(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	if err := exec.Command("git", "-C", root, "rev-parse", "-q", "--verify", "refs/tags/"+oldVersion).Run(); err != nil {
		t.Skipf("tag %s not available (git fetch --tags to run this test)", oldVersion)
	}
	src := t.TempDir()
	archive := exec.Command("sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", root, oldVersion, src)
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("git archive %s: %v\n%s", oldVersion, err, out)
	}
	bin := filepath.Join(t.TempDir(), "prq-"+oldVersion)
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = src
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", oldVersion, err, out)
	}
	return bin
}

type listedPR struct {
	ID        int64    `json:"id"`
	Link      string   `json:"link"`
	Title     string   `json:"title"`
	Project   *string  `json:"project"`
	Tags      []string `json:"tags"`
	Priority  int      `json:"priority"`
	Status    string   `json:"status"`
	CreatedAt string   `json:"created_at"`
	PickedAt  *string  `json:"picked_at"`
	ClosedAt  *string  `json:"closed_at"`
}

func listPRs(p *proc) []listedPR {
	var out struct {
		PRs []listedPR `json:"prs"`
	}
	p.call("GET", "/api/prs", nil, &out)
	return out.PRs
}

func query(p *proc, sql string) (int, [][]any) {
	var out struct {
		Rows [][]any `json:"rows"`
	}
	code := p.call("POST", "/api/query", map[string]any{"sql": sql}, &out)
	return code, out.Rows
}

// TestMigrationAndRollback upgrades a database made by v0.1.0 to schema v1
// with the new binary, then runs v0.1.0 on the migrated file again. It runs
// the built binary, so it also covers main.go's sync wiring: PRQ_GITHUB_URL,
// PRQ_GITHUB_TOKEN, the engine starting with the server, the toggle, and a
// clean stop on SIGTERM.
func TestMigrationAndRollback(t *testing.T) {
	old := oldBinary(t)
	bin := prqBinary(t)
	dir := t.TempDir()
	db := filepath.Join(dir, "prq.db")

	// 1. v0.1.0 makes and fills a database through its API.
	p := start(t, old, db, cleanEnv(t))
	for i, body := range []map[string]any{
		{"link": "https://github.com/acme/shop/pull/1", "title": "One", "project": "storefront", "tags": []string{"hotfix"}, "priority": 0},
		{"link": "https://github.com/acme/shop/pull/2", "title": "Two"},
		{"link": "https://gitlab.com/acme/infra/-/merge_requests/3", "title": "Three"},
	} {
		if code := p.call("POST", "/api/prs", body, nil); code != 201 {
			t.Fatalf("v0.1.0 add %d = %d", i, code)
		}
	}
	p.call("POST", "/api/prs/1/pick", map[string]any{}, nil)
	p.call("POST", "/api/prs/2/pick", map[string]any{}, nil)
	p.call("POST", "/api/prs/2/done", map[string]any{"note": "lgtm"}, nil)
	p.call("PUT", "/api/config", map[string]any{"name": "Ada"}, nil)
	before := listPRs(p)
	_, eventsBefore := query(p, "SELECT count(*) FROM events")
	p.stop()
	if len(before) != 3 {
		t.Fatalf("v0.1.0 lists %d PRs", len(before))
	}

	// 2. The new binary migrates it, with a backup first.
	gh := fakegithub.New(testToken, "me")
	ghSrv := httptest.NewServer(gh)
	defer ghSrv.Close()
	syncEnv := cleanEnv(t, "PRQ_GITHUB_URL="+ghSrv.URL, "PRQ_GITHUB_TOKEN="+testToken)
	p = start(t, bin, db, syncEnv)
	backup := db + ".bak-v1"
	if info, err := os.Stat(backup); err != nil || info.Size() == 0 {
		t.Fatalf("no backup at %s: %v", backup, err)
	}
	if after := listPRs(p); !reflect.DeepEqual(after, before) {
		t.Fatalf("PRs changed by the migration:\nbefore %+v\nafter  %+v", before, after)
	}
	if _, ev := query(p, "SELECT count(*) FROM events"); !reflect.DeepEqual(ev, eventsBefore) {
		t.Fatalf("events %v, want %v", ev, eventsBefore)
	}
	var cfg map[string]any
	p.call("GET", "/api/config", nil, &cfg)
	if cfg["name"] != "Ada" || cfg["sync"] != false {
		t.Fatalf("config after migration = %v", cfg)
	}
	if code, rows := query(p, "SELECT user_version FROM pragma_user_version"); code != 200 || fmt.Sprint(rows) != "[[1]]" {
		t.Fatalf("user_version = %v (%d)", rows, code)
	}
	if code, rows := query(p, "SELECT count(remote_id), count(last_review_sha), count(synced_at) FROM prs"); code != 200 || fmt.Sprint(rows) != "[[0 0 0]]" {
		t.Fatalf("sync columns: %d %v", code, rows)
	}
	// Sync writes the new columns and sync_runs, so the rollback below
	// sees a database the new version has really used.
	id := gh.RequestReview("acme/shop", 1, "One", "alice")
	gh.RequestReview("acme/web", 9, "Nine", "bob")
	p.call("PUT", "/api/config", map[string]any{"sync": true}, nil)
	waitFor(t, "a sync", func() bool {
		_, rows := query(p, "SELECT count(*) FROM sync_runs")
		return fmt.Sprint(rows) == "[[1]]"
	})
	if _, rows := query(p, "SELECT id FROM prs WHERE remote_id = '"+id+"'"); fmt.Sprint(rows) != "[[1]]" {
		t.Fatalf("hand-added PR 1 not matched to %s: %v", id, rows)
	}
	if n := len(listPRs(p)); n != 4 {
		t.Fatalf("%d PRs after sync, want 4", n)
	}
	p.stop()

	// A second start does not back up again.
	bak, _ := os.Stat(backup)
	p = start(t, bin, db, cleanEnv(t))
	p.stop()
	if again, _ := os.Stat(backup); !again.ModTime().Equal(bak.ModTime()) {
		t.Fatal("the backup was rewritten on a second start")
	}

	// 3. Roll back: v0.1.0 on the migrated file lists, adds, moves and deletes.
	p = start(t, old, db, cleanEnv(t))
	prs := listPRs(p)
	if len(prs) != 4 {
		t.Fatalf("v0.1.0 lists %d PRs on the migrated database, want 4", len(prs))
	}
	var added listedPR
	if code := p.call("POST", "/api/prs", map[string]any{"link": "https://github.com/acme/shop/pull/77"}, &added); code != 201 {
		t.Fatalf("v0.1.0 add = %d", code)
	}
	if code := p.call("POST", fmt.Sprintf("/api/prs/%d/pick", added.ID), map[string]any{}, nil); code != 200 {
		t.Fatalf("v0.1.0 pick = %d", code)
	}
	if code := p.call("POST", "/api/prs/1/done", map[string]any{}, nil); code != 200 {
		t.Fatalf("v0.1.0 done on a synced PR = %d", code)
	}
	for _, del := range []int64{4, added.ID} { // 4 was added by sync
		if code := p.call("DELETE", fmt.Sprintf("/api/prs/%d", del), nil, nil); code != 204 && code != 200 {
			t.Fatalf("v0.1.0 delete %d = %d", del, code)
		}
	}
	if n := len(listPRs(p)); n != 3 {
		t.Fatalf("v0.1.0 lists %d PRs after the deletes, want 3", n)
	}
	p.stop()

	// And forward again: the new binary still opens it.
	p = start(t, bin, db, cleanEnv(t))
	if n := len(listPRs(p)); n != 3 {
		t.Fatalf("new binary lists %d PRs after the rollback, want 3", n)
	}
	p.stop()
}
