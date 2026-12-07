// Package store holds the prq database: schema, models, the PR state
// machine, the event log and the summary numbers.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// TimeFormat is how every timestamp is stored and returned: RFC 3339, UTC,
// second precision.
const TimeFormat = "2006-01-02T15:04:05Z"

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrInvalid  = errors.New("invalid")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

func conflict(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrConflict, fmt.Sprintf(format, a...))
}

func notFound(what string) error {
	return fmt.Errorf("%w: %s not found", ErrNotFound, what)
}

const schema = `
CREATE TABLE IF NOT EXISTS projects (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
  type       TEXT NOT NULL DEFAULT 'client'
             CHECK (type IN ('internal','client','personal','experimental')),
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tags (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL UNIQUE COLLATE NOCASE,
  description TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS prs (
  id         INTEGER PRIMARY KEY,
  link       TEXT NOT NULL UNIQUE,
  repo       TEXT NOT NULL DEFAULT '',
  number     INTEGER,
  title      TEXT NOT NULL DEFAULT '',
  requester  TEXT NOT NULL DEFAULT '',
  project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  priority   INTEGER NOT NULL DEFAULT 2 CHECK (priority BETWEEN 0 AND 3),
  status     TEXT NOT NULL DEFAULT 'queued'
             CHECK (status IN ('queued','reviewing','waiting_on_author','done','dropped')),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  picked_at  TEXT,
  closed_at  TEXT
);

CREATE TABLE IF NOT EXISTS pr_tags (
  pr_id  INTEGER NOT NULL REFERENCES prs(id) ON DELETE CASCADE,
  tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
  PRIMARY KEY (pr_id, tag_id)
);

CREATE TABLE IF NOT EXISTS events (
  id          INTEGER PRIMARY KEY,
  pr_id       INTEGER NOT NULL REFERENCES prs(id) ON DELETE CASCADE,
  type        TEXT NOT NULL,
  from_status TEXT,
  to_status   TEXT,
  data        TEXT NOT NULL DEFAULT '{}',
  note        TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS prs_status ON prs(status);
CREATE INDEX IF NOT EXISTS prs_project ON prs(project_id);
CREATE INDEX IF NOT EXISTS pr_tags_tag ON pr_tags(tag_id);
CREATE INDEX IF NOT EXISTS events_pr ON events(pr_id);
CREATE INDEX IF NOT EXISTS events_created ON events(created_at);
`

// Store wraps two handles on one SQLite file: a read-write one for the API
// and a read-only one for POST /api/query.
type Store struct {
	db *sql.DB
	ro *sql.DB
	// Now returns the current time. Tests replace it.
	Now func() time.Time
}

func dsn(path, params string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: params}
	return u.String(), nil
}

// Open opens (creating if needed) the database at path, applies the schema
// and migrates it to schemaVersion.
func Open(path string) (*Store, error) {
	rw, err := dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", rw)
	if err != nil {
		return nil, err
	}
	// One writer connection serialises writes and avoids SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db, abs); err != nil {
		db.Close()
		return nil, err
	}

	roDSN, err := dsn(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		db.Close()
		return nil, err
	}
	ro, err := sql.Open("sqlite", roDSN)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := ro.Ping(); err != nil {
		db.Close()
		ro.Close()
		return nil, fmt.Errorf("open read-only: %w", err)
	}
	return &Store{db: db, ro: ro, Now: time.Now}, nil
}

func (s *Store) Close() error {
	return errors.Join(s.ro.Close(), s.db.Close())
}

func (s *Store) now() string { return s.Now().UTC().Format(TimeFormat) }

// tx runs fn in one transaction and commits if it returns nil.
func (s *Store) tx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

// ParseTime accepts an RFC 3339 time and returns it in the stored format.
func ParseTime(v string) (string, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", invalid("bad time %q, want RFC 3339", v)
	}
	return t.UTC().Format(TimeFormat), nil
}
