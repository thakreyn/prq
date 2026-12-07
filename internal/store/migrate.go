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
	var hasPRs bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM prs)`).Scan(&hasPRs); err != nil {
		return err
	}
	// A new, empty database has nothing to lose, so it gets no backup.
	if hasPRs {
		if err := backup(db, path+".bak-v1"); err != nil {
			return fmt.Errorf("back up before migrating: %w", err)
		}
	}

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// IMMEDIATE takes the write lock up front, so two prq processes opening
	// the same file cannot both run the ALTERs.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	commit := false
	defer func() {
		if !commit {
			conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	// Re-read under the lock: another process may have migrated meanwhile.
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= 1 {
		return nil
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

// backup writes a consistent copy of the database to dst. VACUUM INTO reads
// through SQLite, so it includes pages still in the WAL file, which a plain
// file copy would miss. VACUUM INTO refuses to overwrite, so it writes a
// temporary file and renames it: a backup left by an earlier attempt that
// failed is replaced by this newer one.
func backup(db *sql.DB, dst string) error {
	tmp := dst + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
