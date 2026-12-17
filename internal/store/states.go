package store

import (
	"database/sql"
	"errors"
)

type move struct {
	from  []string
	to    string
	event string
}

// moves is the PR state machine. Any move not listed here is a conflict.
var moves = map[string]move{
	"pick":    {[]string{"queued"}, "reviewing", "picked"},
	"comment": {[]string{"reviewing"}, "waiting_on_author", "commented"},
	"resume":  {[]string{"waiting_on_author"}, "reviewing", "resumed"},
	"done":    {[]string{"reviewing", "waiting_on_author"}, "done", "done"},
	"drop":    {[]string{"queued", "reviewing", "waiting_on_author"}, "dropped", "dropped"},
	"requeue": {[]string{"reviewing", "waiting_on_author"}, "queued", "requeued"},
	"reopen":  {[]string{"done", "dropped"}, "queued", "reopened"},
}

// IsAction reports whether action names a state move.
func IsAction(action string) bool {
	_, ok := moves[action]
	return ok
}

// Move applies a state action (pick, comment, resume, done, drop,
// requeue, reopen) to a PR and records the matching event.
func (s *Store) Move(id int64, action, note string) (*PR, error) {
	return s.MoveWithData(id, action, note, nil)
}

// MoveWithData is Move with data stored in the event, so sync can mark its
// moves ({"source": "github", ...}) apart from clicks.
func (s *Store) MoveWithData(id int64, action, note string, data map[string]any) (*PR, error) {
	var out *PR
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		out, err = move1(tx, id, action, note, data, s.now())
		return err
	})
	return out, err
}

func move1(tx *sql.Tx, id int64, action, note string, data map[string]any, now string) (*PR, error) {
	m, ok := moves[action]
	if !ok {
		return nil, notFound("action " + action)
	}
	cur, err := getPR(tx, id)
	if err != nil {
		return nil, err
	}
	if !oneOf(cur.Status, m.from) {
		return nil, conflict("cannot %s a PR that is %s", action, cur.Status)
	}
	q := `UPDATE prs SET status = ?, updated_at = ?`
	args := []any{m.to, now}
	switch m.to {
	case "reviewing":
		q += `, picked_at = coalesce(picked_at, ?)`
		args = append(args, now)
	case "done", "dropped":
		q += `, closed_at = ?`
		args = append(args, now)
	case "queued":
		q += `, closed_at = NULL`
		if action == "requeue" {
			// The PR is waiting again, so the next pick sets picked_at anew.
			q += `, picked_at = NULL`
		}
	}
	if _, err := tx.Exec(q+` WHERE id = ?`, append(args, id)...); err != nil {
		return nil, err
	}
	// A nil map inside an `any` is not == nil, so pass a true nil to get "{}".
	var ev any
	if data != nil {
		ev = data
	}
	if err := addEvent(tx, id, m.event, &cur.Status, &m.to, ev, note, now); err != nil {
		return nil, err
	}
	return getPR(tx, id)
}

// PickNext picks the head of the queue, optionally within one project.
func (s *Store) PickNext(project, note string) (*PR, error) {
	var out *PR
	err := s.tx(func(tx *sql.Tx) error {
		q := `SELECT p.id FROM prs p LEFT JOIN projects pj ON pj.id = p.project_id WHERE p.status = 'queued'`
		var args []any
		if project != "" {
			q += ` AND pj.name = ?`
			args = append(args, project)
		}
		var id int64
		err := tx.QueryRow(q+queueOrder+` LIMIT 1`, args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("queued PR")
		}
		if err != nil {
			return err
		}
		out, err = move1(tx, id, "pick", note, nil, s.now())
		return err
	})
	return out, err
}
