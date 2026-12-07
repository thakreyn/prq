package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
)

// schemaVersion is the PRAGMA user_version this binary migrates to.
//
// Rules, so an older binary keeps working on a newer database (it runs
// `schema` and ignores user_version):
//   - additive only: new nullable columns and new tables, no renames or new
//     statuses;
//   - indexes on new columns live here, not in `schema`, or opening a
//     database that has not been migrated yet fails with "no such column";
//   - a new table that references prs(id) needs ON DELETE CASCADE, or an
//     older binary's DELETE /api/prs/{id} fails on the foreign key.
const schemaVersion = 1

const migrateV1 = `
ALTER TABLE prs ADD COLUMN remote_id TEXT;
ALTER TABLE prs ADD COLUMN last_review_sha TEXT;
ALTER TABLE prs ADD COLUMN synced_at TEXT;
CREATE UNIQUE INDEX prs_remote_id ON prs(remote_id);
CREATE TABLE sync_runs (
  id             INTEGER PRIMARY KEY,
  started_at     TEXT NOT NULL,
  finished_at    TEXT NOT NULL,
  code           TEXT NOT NULL,
  error          TEXT NOT NULL DEFAULT '',
  added          INTEGER NOT NULL DEFAULT 0,
  rate_remaining INTEGER
);
PRAGMA user_version = 1;
`

// migrate brings the database at path up to schemaVersion. It runs after
// `schema`, so the base tables always exist. Running it again is a no-op.
func migrate(db *sql.DB, path string) error {
	v, err := userVersion(db)
	if err != nil {
		return err
	}
	if v >= schemaVersion {
		return nil
	}

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// IMMEDIATE takes the write lock up front, so when two prq processes open
	// the same file at once, one backs up and migrates and the other then
	// finds user_version already at 1. Holding the lock also keeps the backup
	// and the migration on the same data.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	commit := false
	defer func() {
		if !commit {
			conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= 1 {
		return nil
	}
	var hasPRs bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM prs)`).Scan(&hasPRs); err != nil {
		return err
	}
	// A new, empty database has nothing to lose, so it gets no backup.
	if hasPRs {
		dst := path + ".bak-v1"
		if err := backup(path, dst); err != nil {
			return fmt.Errorf("back up the database to %s before upgrading it: %w. "+
				"prq writes the backup next to the database: free some disk space or make that "+
				"directory writable, then start prq again. Nothing was changed", dst, err)
		}
	}
	if _, err := conn.ExecContext(ctx, migrateV1); err != nil {
		return fmt.Errorf("migrate to v1: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	commit = true
	return nil
}

func userVersion(db *sql.DB) (int, error) {
	var v int
	err := db.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

// backup writes a consistent copy of the database at path to dst. It runs
// while migrate holds the write lock, so it reads through its own read-only
// connection: in WAL mode a reader sees the last commit while a writer holds
// the lock. VACUUM INTO reads through SQLite, so it includes pages still in
// the WAL file, which a plain file copy would miss. VACUUM INTO refuses to
// overwrite, so it writes a temporary file and renames it: a backup left by
// an earlier attempt that failed is replaced by this newer one. The write
// lock means only one process writes the temporary file at a time.
func backup(path, dst string) error {
	ro, err := dsn(path, "mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", ro)
	if err != nil {
		return err
	}
	defer db.Close()
	tmp := dst + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
