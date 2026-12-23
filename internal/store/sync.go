package store

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// Store methods for GitHub sync (internal/ghsync). Sync never stores the
// token: POST /api/query gives agents read-only SQL over the whole database.

// FindByRepoNumber returns the PR whose link is on host and points at repo
// and number, ignoring case in host and repo. Sync dedupes with this, never
// with the link text: links are stored as given, so ".../pull/481/files" and
// "http://..." would otherwise be added twice. It reads repo and number from
// the link, not from the repo and number columns, which a person can
// override on add or by PATCH. When several PRs match (added by hand under
// different links), the oldest wins.
func (s *Store) FindByRepoNumber(host, repo string, number int64) (*PR, error) {
	host = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), "www.")
	repo = strings.TrimSpace(repo)
	// Every link to PR n contains "/n", so this cheap filter keeps every
	// candidate; the parsed link decides.
	rows, err := s.db.Query(prSelect+` WHERE instr(p.link, ?) > 0 ORDER BY p.id`,
		"/"+strconv.FormatInt(number, 10))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPR(rows)
		if err != nil {
			return nil, err
		}
		r, n := ParseLink(p.Link)
		if n != nil && *n == number && strings.EqualFold(r, repo) && LinkHost(p.Link) == host {
			return p, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, notFound("PR")
}

// ListTrackedGitHub returns the open PRs (queued, reviewing or
// waiting_on_author) whose link is on github.com, in queue order.
func (s *Store) ListTrackedGitHub() ([]*PR, error) {
	all, err := s.ListPRs(PRFilter{Statuses: []string{"queued", "reviewing", "waiting_on_author"}})
	if err != nil {
		return nil, err
	}
	out := []*PR{}
	for _, p := range all {
		if LinkHost(p.Link) == "github.com" {
			out = append(out, p)
		}
	}
	return out, nil
}

// ListApprovedGitHub returns the github.com PRs that sync moved to done for
// the user's approval at or after since. One the user finished, or brought
// back and finished again, is theirs and not listed.
func (s *Store) ListApprovedGitHub(since string) ([]*PR, error) {
	t, err := ParseTime(since)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(prSelect+` WHERE p.status = 'done' AND p.closed_at >= ? AND
		(SELECT json_extract(e.data, '$.github_event') FROM events e
			WHERE e.pr_id = p.id AND e.type = 'done' ORDER BY e.id DESC LIMIT 1) = 'review_approved'
		ORDER BY p.closed_at DESC, p.id DESC`, t)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PR{}
	for rows.Next() {
		p, err := scanPR(rows)
		if err != nil {
			return nil, err
		}
		if LinkHost(p.Link) == "github.com" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// manualMoveTypes are the events of state moves (see moves in states.go).
const manualMoveTypes = `'picked','commented','resumed','done','dropped','requeued','reopened'`

// LastManualMoves returns, by PR ID, the time of the latest state move that
// sync did not make: a click, or an agent through the API. Sync ignores
// GitHub events at or before it, so a stale event never undoes a move the
// user made between two ticks. Other edits (priority, tags) do not count.
func (s *Store) LastManualMoves(ids ...int64) (map[int64]string, error) {
	return s.lastManual(manualMoveTypes, ids)
}

// LastManualReopens is LastManualMoves for reopens alone. Sync ignores a
// merge or close at or before it.
func (s *Store) LastManualReopens(ids ...int64) (map[int64]string, error) {
	return s.lastManual(`'reopened'`, ids)
}

// lastManual returns, by PR ID, the time of the latest event of types (a
// SQL list) that sync did not make.
func (s *Store) lastManual(types string, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT pr_id, max(created_at) FROM events
		WHERE type IN (`+types+`)
		AND coalesce(json_extract(data, '$.source'), '') <> 'github'
		AND pr_id IN (?`+strings.Repeat(",?", len(ids)-1)+`) GROUP BY pr_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var at string
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// SetSyncFields sets remote_id, last_review_sha and synced_at. A nil or empty
// value leaves that column as is: an empty remote_id, stored as an empty
// string, would clash with the next one on the unique index. It writes no
// event and leaves updated_at alone: sync bookkeeping is not a change the
// user made.
func (s *Store) SetSyncFields(id int64, remoteID, lastReviewSHA *string, syncedAt string) error {
	if remoteID != nil && *remoteID == "" {
		remoteID = nil
	}
	if lastReviewSHA != nil && *lastReviewSHA == "" {
		lastReviewSHA = nil
	}
	var at *string
	if syncedAt != "" {
		t, err := ParseTime(syncedAt)
		if err != nil {
			return err
		}
		at = &t
	}
	return s.tx(func(tx *sql.Tx) error {
		if remoteID != nil {
			var other int64
			err := tx.QueryRow(`SELECT id FROM prs WHERE remote_id = ? AND id <> ?`, *remoteID, id).Scan(&other)
			if err == nil {
				return conflict("PR %d already has remote id %s", other, *remoteID)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.Exec(`UPDATE prs SET remote_id = coalesce(?, remote_id),
			last_review_sha = coalesce(?, last_review_sha), synced_at = coalesce(?, synced_at)
			WHERE id = ?`, remoteID, lastReviewSHA, at, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFound("PR")
		}
		return nil
	})
}

// SyncRun is one sync attempt. Code is a result code such as "ok",
// "no_token" or "offline". Error must never hold the token or request headers.
type SyncRun struct {
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
	Code          string `json:"code"`
	Error         string `json:"error"`
	Added         int    `json:"added"`
	RateRemaining *int   `json:"rate_remaining"`
}

// keepSyncRuns is how many sync_runs rows RecordSyncRun keeps. At one run
// every 2 minutes that is most of a day, enough to debug from.
const keepSyncRuns = 500

// RecordSyncRun stores r and drops all but the newest keepSyncRuns rows.
func (s *Store) RecordSyncRun(r SyncRun) error {
	if r.Code == "" {
		return invalid("sync run code is required")
	}
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sync_runs (started_at, finished_at, code, error, added, rate_remaining)
			VALUES (?, ?, ?, ?, ?, ?)`, r.StartedAt, r.FinishedAt, r.Code, r.Error, r.Added, r.RateRemaining); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM sync_runs WHERE id <= (SELECT id FROM sync_runs ORDER BY id DESC LIMIT 1 OFFSET ?)`,
			keepSyncRuns)
		return err
	})
}

// LastSyncRun returns the newest sync run, or nil and no error when there is none.
func (s *Store) LastSyncRun() (*SyncRun, error) {
	var r SyncRun
	err := s.db.QueryRow(`SELECT started_at, finished_at, code, error, added, rate_remaining
		FROM sync_runs ORDER BY id DESC LIMIT 1`).
		Scan(&r.StartedAt, &r.FinishedAt, &r.Code, &r.Error, &r.Added, &r.RateRemaining)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}
