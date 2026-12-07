package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// openRaw opens a SQLite file the way an older prq binary does: WAL mode,
// foreign keys on, and only the base `schema` applied, no migration.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	u, err := dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", u)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// oldInsert adds a PR naming only the columns an older binary knows.
func oldInsert(t *testing.T, db *sql.DB, link string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO prs (link, repo, number, title, requester, project_id, priority,
		status, created_at, updated_at) VALUES (?, 'acme/shop', 1, 'old', '', NULL, 2, 'queued',
		'2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z')`, link)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO events (pr_id, type, created_at) VALUES (?, 'added', '2026-10-01T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func columns(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		out[n] = true
	}
	return out
}

func version(t *testing.T, db *sql.DB) int {
	t.Helper()
	v, err := userVersion(db)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrateExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	old := openRaw(t, path)
	id := oldInsert(t, old, "https://github.com/acme/shop/pull/1")
	// Keep the old connection open, so the row may still be only in the WAL
	// file: the backup must include it all the same.

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if v := version(t, st.db); v != 1 {
		t.Fatalf("user_version = %d, want 1", v)
	}
	cols := columns(t, st.db, "prs")
	for _, c := range []string{"remote_id", "last_review_sha", "synced_at"} {
		if !cols[c] {
			t.Errorf("prs has no column %s", c)
		}
	}
	if !columns(t, st.db, "sync_runs")["rate_remaining"] {
		t.Error("sync_runs table missing")
	}
	pr, err := st.GetPR(id)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Title != "old" || pr.RemoteID != nil || pr.LastReviewSHA != nil || pr.SyncedAt != nil {
		t.Fatalf("migrated PR: %+v", pr)
	}

	// The backup opens and holds the old data, at the old version.
	bak := openRaw(t, path+".bak-v1")
	var n int
	if err := bak.QueryRow(`SELECT count(*) FROM prs WHERE title = 'old'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("backup prs = %d, %v; want 1", n, err)
	}
	if v := version(t, bak); v != 0 {
		t.Fatalf("backup user_version = %d, want 0", v)
	}
	if columns(t, bak, "prs")["remote_id"] {
		t.Fatal("backup should be the unmigrated database")
	}
	if _, err := os.Stat(path + ".bak-v1.tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary backup left behind: %v", err)
	}
}

func TestMigrateFreshDatabaseHasNoBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v := version(t, st.db); v != 1 {
		t.Fatalf("user_version = %d, want 1", v)
	}
	if _, err := os.Stat(path + ".bak-v1"); !os.IsNotExist(err) {
		t.Fatalf("fresh database got a backup: %v", err)
	}
}

func TestMigrateTwiceIsNoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	oldInsert(t, openRaw(t, path), "https://github.com/acme/shop/pull/1")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	bak, err := os.Stat(path + ".bak-v1")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)

	st, err = Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer st.Close()
	if v := version(t, st.db); v != 1 {
		t.Fatalf("user_version = %d, want 1", v)
	}
	again, err := os.Stat(path + ".bak-v1")
	if err != nil || !again.ModTime().Equal(bak.ModTime()) {
		t.Fatalf("second open rewrote the backup: %v", err)
	}
	// Calling migrate directly is also a no-op.
	if err := migrate(st.db, path); err != nil {
		t.Fatal(err)
	}
}

// TestOlderBinaryOnMigratedDatabase checks what an older binary does on a
// migrated file: re-apply `schema`, insert naming only old columns, delete.
func TestOlderBinaryOnMigratedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	pr, err := st.CreatePR(NewPR{Link: "https://github.com/acme/shop/pull/2", RemoteID: ptr("PR_2")})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSyncRun(SyncRun{StartedAt: "2026-10-01T00:00:00Z", FinishedAt: "2026-10-01T00:00:01Z", Code: "ok"}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	old := openRaw(t, path) // runs `schema` again, as an older binary does
	id := oldInsert(t, old, "https://github.com/acme/shop/pull/3")
	oldInsert(t, old, "https://github.com/acme/shop/pull/4") // two NULL remote_ids are fine
	if _, err := old.Exec(`UPDATE prs SET title = 'edited', updated_at = '2026-10-02T00:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`DELETE FROM prs WHERE id = ?`, pr.ID); err != nil {
		t.Fatalf("old delete with sync_runs present: %v", err)
	}
	if _, err := old.Exec(`DELETE FROM prs`); err != nil {
		t.Fatalf("old delete all: %v", err)
	}
	old.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if r, err := st.LastSyncRun(); err != nil || r == nil {
		t.Fatalf("sync run lost: %v %v", r, err)
	}
}

// TestMigrateConcurrentOpen starts two processes' worth of Open on the same
// unmigrated file at once: both must succeed and the backup must be v0.
func TestMigrateConcurrentOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	old := openRaw(t, path)
	oldInsert(t, old, "https://github.com/acme/shop/pull/1")
	old.Close()

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := Open(path)
			if err == nil {
				st.Close()
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
	}
	bak := openRaw(t, path+".bak-v1")
	if v := version(t, bak); v != 0 || columns(t, bak, "prs")["remote_id"] {
		t.Fatalf("backup is not the v0 database: user_version %d", v)
	}
}

// TestMigrateBackupFailure: when the backup cannot be written, Open fails
// with a message that says what to do, and the database is left at v0.
func TestMigrateBackupFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	old := openRaw(t, path)
	oldInsert(t, old, "https://github.com/acme/shop/pull/1")
	old.Close()
	// A non-empty directory where the temporary backup goes cannot be
	// removed, which fails the backup even when running as root.
	if err := os.MkdirAll(filepath.Join(path+".bak-v1.tmp", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path)
	if err == nil || !strings.Contains(err.Error(), "start prq again") {
		t.Fatalf("Open = %v, want a backup error that says what to do", err)
	}
	if v := version(t, openRaw(t, path)); v != 0 {
		t.Fatalf("user_version = %d after a failed backup, want 0", v)
	}
}

func ptr[T any](v T) *T { return &v }

// TestMigrateFailureRollsBack: when the ALTERs fail (here a column already
// exists, as if added by hand), Open fails and nothing is half-migrated.
func TestMigrateFailureRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	old := openRaw(t, path)
	oldInsert(t, old, "https://github.com/acme/shop/pull/1")
	if _, err := old.Exec(`ALTER TABLE prs ADD COLUMN synced_at TEXT`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "migrate to v1") {
		t.Fatalf("Open = %v, want a migrate error", err)
	}
	db := openRaw(t, path)
	if v := version(t, db); v != 0 {
		t.Fatalf("user_version = %d, want 0", v)
	}
	cols := columns(t, db, "prs")
	if cols["remote_id"] || cols["last_review_sha"] {
		t.Fatalf("columns added despite the rollback: %v", cols)
	}
	if columns(t, db, "sync_runs")["id"] {
		t.Fatal("sync_runs created despite the rollback")
	}
}

// TestMigrateLockedDatabase: when another process holds the write lock past
// the busy timeout, migrate fails and changes nothing.
func TestMigrateLockedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prq.db")
	holder := openRaw(t, path)
	oldInsert(t, holder, "https://github.com/acme/shop/pull/1")
	conn, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}

	// No busy timeout, so the test does not wait 5 seconds.
	u, _ := dsn(path, "_pragma=busy_timeout(0)")
	db, err := sql.Open("sqlite", u)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(db, path); err == nil {
		t.Fatal("migrate succeeded while another process held the lock")
	}
	conn.ExecContext(t.Context(), `ROLLBACK`)
	if v := version(t, db); v != 0 {
		t.Fatalf("user_version = %d, want 0", v)
	}
	if _, err := os.Stat(path + ".bak-v1"); !os.IsNotExist(err) {
		t.Fatalf("backup written without the lock: %v", err)
	}
}

func TestMigrateClosedDatabase(t *testing.T) {
	db := openRaw(t, filepath.Join(t.TempDir(), "prq.db"))
	db.Close()
	if err := migrate(db, "unused"); err == nil {
		t.Fatal("migrate on a closed database: no error")
	}
}

func TestBackupErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prq.db")
	oldInsert(t, openRaw(t, path), "https://github.com/acme/shop/pull/1")

	// The destination directory does not exist: VACUUM INTO fails, and no
	// temporary file is left behind.
	dst := filepath.Join(dir, "missing", "prq.db.bak-v1")
	if err := backup(path, dst); err == nil {
		t.Fatal("backup into a missing directory: no error")
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file left: %v", err)
	}
	// The source does not exist: read-only mode does not create it.
	if err := backup(filepath.Join(dir, "nope.db"), filepath.Join(dir, "nope.bak")); err == nil {
		t.Fatal("backup of a missing database: no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "nope.db")); !os.IsNotExist(err) {
		t.Fatal("backup created the source database")
	}
	// A stale backup from an earlier attempt is replaced.
	stale := filepath.Join(dir, "stale.bak")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale+".tmp", []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backup(path, stale); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := openRaw(t, stale).QueryRow(`SELECT count(*) FROM prs`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("replaced backup: %d rows, %v", n, err)
	}
}
