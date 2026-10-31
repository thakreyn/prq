package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

type Project struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
	OpenCount int    `json:"open_count"`
}

const projectSelect = `SELECT pj.id, pj.name, pj.type, pj.created_at,
  (SELECT count(*) FROM prs p WHERE p.project_id = pj.id AND p.status IN ('queued','reviewing','waiting_on_author'))
FROM projects pj`

func scanProject(sc interface{ Scan(...any) error }) (*Project, error) {
	var p Project
	err := sc.Scan(&p.ID, &p.Name, &p.Type, &p.CreatedAt, &p.OpenCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("project")
	}
	return &p, err
}

func (s *Store) ListProjects() ([]*Project, error) {
	rows, err := s.db.Query(projectSelect + ` ORDER BY pj.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// nameTaken reports whether table already holds name (case-insensitive) on a
// row other than id.
func nameTaken(q querier, table, name string, id int64) (bool, error) {
	var other int64
	err := q.QueryRow(`SELECT id FROM `+table+` WHERE name = ? AND id <> ?`, name, id).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) CreateProject(name, typ string) (*Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, invalid("name is required")
	}
	if typ == "" {
		typ = "client"
	}
	if err := validProjectType(typ); err != nil {
		return nil, err
	}
	var out *Project
	err := s.tx(func(tx *sql.Tx) error {
		if taken, err := nameTaken(tx, "projects", name, 0); err != nil {
			return err
		} else if taken {
			return conflict("project %q already exists", name)
		}
		res, err := tx.Exec(`INSERT INTO projects (name, type, created_at) VALUES (?, ?, ?)`, name, typ, s.now())
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		out, err = scanProject(tx.QueryRow(projectSelect+` WHERE pj.id = ?`, id))
		return err
	})
	return out, err
}

func (s *Store) UpdateProject(id int64, name, typ *string) (*Project, error) {
	if name != nil {
		if *name = strings.TrimSpace(*name); *name == "" {
			return nil, invalid("name cannot be empty")
		}
	}
	if typ != nil {
		if err := validProjectType(*typ); err != nil {
			return nil, err
		}
	}
	var out *Project
	err := s.tx(func(tx *sql.Tx) error {
		cur, err := scanProject(tx.QueryRow(projectSelect+` WHERE pj.id = ?`, id))
		if err != nil {
			return err
		}
		if name != nil {
			if taken, err := nameTaken(tx, "projects", *name, id); err != nil {
				return err
			} else if taken {
				return conflict("project %q already exists", *name)
			}
			cur.Name = *name
		}
		if typ != nil {
			cur.Type = *typ
		}
		if _, err := tx.Exec(`UPDATE projects SET name = ?, type = ? WHERE id = ?`, cur.Name, cur.Type, id); err != nil {
			return err
		}
		out, err = scanProject(tx.QueryRow(projectSelect+` WHERE pj.id = ?`, id))
		return err
	})
	return out, err
}

type Tag struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
}

const tagSelect = `SELECT id, name, description, created_at FROM tags`

func scanTag(sc interface{ Scan(...any) error }) (*Tag, error) {
	var t Tag
	err := sc.Scan(&t.ID, &t.Name, &t.Description, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("tag")
	}
	return &t, err
}

func (s *Store) ListTags() ([]*Tag, error) {
	rows, err := s.db.Query(tagSelect + ` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Tag{}
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) CreateTag(name, description string) (*Tag, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, invalid("name is required")
	}
	var out *Tag
	err := s.tx(func(tx *sql.Tx) error {
		if taken, err := nameTaken(tx, "tags", name, 0); err != nil {
			return err
		} else if taken {
			return conflict("tag %q already exists", name)
		}
		res, err := tx.Exec(`INSERT INTO tags (name, description, created_at) VALUES (?, ?, ?)`, name, description, s.now())
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		out, err = scanTag(tx.QueryRow(tagSelect+` WHERE id = ?`, id))
		return err
	})
	return out, err
}

func (s *Store) UpdateTag(id int64, name, description *string) (*Tag, error) {
	if name != nil {
		if *name = strings.TrimSpace(*name); *name == "" {
			return nil, invalid("name cannot be empty")
		}
	}
	var out *Tag
	err := s.tx(func(tx *sql.Tx) error {
		cur, err := scanTag(tx.QueryRow(tagSelect+` WHERE id = ?`, id))
		if err != nil {
			return err
		}
		if name != nil {
			if taken, err := nameTaken(tx, "tags", *name, id); err != nil {
				return err
			} else if taken {
				return conflict("tag %q already exists", *name)
			}
			cur.Name = *name
		}
		if description != nil {
			cur.Description = *description
		}
		if _, err := tx.Exec(`UPDATE tags SET name = ?, description = ? WHERE id = ?`, cur.Name, cur.Description, id); err != nil {
			return err
		}
		out, err = scanTag(tx.QueryRow(tagSelect+` WHERE id = ?`, id))
		return err
	})
	return out, err
}

type Event struct {
	ID         int64           `json:"id"`
	PRID       int64           `json:"pr_id"`
	Type       string          `json:"type"`
	FromStatus *string         `json:"from_status"`
	ToStatus   *string         `json:"to_status"`
	Data       json.RawMessage `json:"data"`
	Note       string          `json:"note"`
	CreatedAt  string          `json:"created_at"`
}

type EventFilter struct {
	PRID         int64
	Types        []string
	Since, Until string // RFC 3339; Since is inclusive, Until exclusive
	Limit        int
}

const MaxEvents = 5000

func (s *Store) ListEvents(f EventFilter) ([]*Event, error) {
	var where []string
	var args []any
	if f.PRID != 0 {
		where = append(where, "pr_id = ?")
		args = append(args, f.PRID)
	}
	if len(f.Types) > 0 {
		where = append(where, "type IN (?"+strings.Repeat(",?", len(f.Types)-1)+")")
		for _, t := range f.Types {
			args = append(args, t)
		}
	}
	for _, b := range []struct{ v, op string }{{f.Since, ">="}, {f.Until, "<"}} {
		if b.v == "" {
			continue
		}
		t, err := ParseTime(b.v)
		if err != nil {
			return nil, err
		}
		where = append(where, "created_at "+b.op+" ?")
		args = append(args, t)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > MaxEvents {
		limit = MaxEvents
	}
	q := `SELECT id, pr_id, type, from_status, to_status, data, note, created_at FROM events`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	rows, err := s.db.Query(q, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Event{}
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.ID, &e.PRID, &e.Type, &e.FromStatus, &e.ToStatus, &data, &e.Note, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Data = json.RawMessage(data)
		out = append(out, &e)
	}
	return out, rows.Err()
}

type Summary struct {
	Queued              int    `json:"queued"`
	Reviewing           int    `json:"reviewing"`
	WaitingOnAuthor     int    `json:"waiting_on_author"`
	DoneThisWeek        int    `json:"done_this_week"`
	WeekStart           string `json:"week_start"`
	MedianWaitSeconds   *int64 `json:"median_wait_seconds"`
	MedianReviewSeconds *int64 `json:"median_review_seconds"`
}

// WeekStart returns Monday 00:00 in now's location.
func WeekStart(now time.Time) time.Time {
	back := (int(now.Weekday()) + 6) % 7
	y, m, d := now.Date()
	return time.Date(y, m, d-back, 0, 0, 0, 0, now.Location())
}

func median(xs []int64) *int64 {
	if len(xs) == 0 {
		return nil
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	m := xs[len(xs)/2]
	if len(xs)%2 == 0 {
		m = (xs[len(xs)/2-1] + m) / 2
	}
	return &m
}

func (s *Store) Summary(project string) (*Summary, error) {
	now := s.Now()
	sum := &Summary{WeekStart: WeekStart(now.Local()).UTC().Format(TimeFormat)}
	monthAgo := now.UTC().Add(-30 * 24 * time.Hour).Format(TimeFormat)

	rows, err := s.db.Query(`SELECT p.status, p.created_at, p.picked_at, p.closed_at
		FROM prs p LEFT JOIN projects pj ON pj.id = p.project_id
		WHERE ? = '' OR pj.name = ?`, project, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waits, reviews []int64
	secs := func(a, b string) int64 {
		ta, _ := time.Parse(TimeFormat, a)
		tb, _ := time.Parse(TimeFormat, b)
		return int64(tb.Sub(ta).Seconds())
	}
	for rows.Next() {
		var status, created string
		var picked, closed *string
		if err := rows.Scan(&status, &created, &picked, &closed); err != nil {
			return nil, err
		}
		switch status {
		case "queued":
			sum.Queued++
		case "reviewing":
			sum.Reviewing++
		case "waiting_on_author":
			sum.WaitingOnAuthor++
		case "done":
			if closed != nil && *closed >= sum.WeekStart {
				sum.DoneThisWeek++
			}
			if closed != nil && picked != nil && *closed >= monthAgo {
				reviews = append(reviews, secs(*picked, *closed))
			}
		}
		if picked != nil && *picked >= monthAgo {
			waits = append(waits, secs(created, *picked))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sum.MedianWaitSeconds = median(waits)
	sum.MedianReviewSeconds = median(reviews)
	return sum, nil
}

const MaxQueryRows = 5000

type QueryResult struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

// Query runs sql on the read-only connection. Any error, including an
// attempt to write, comes back as ErrInvalid.
func (s *Store) Query(q string) (*QueryResult, error) {
	if strings.TrimSpace(q) == "" {
		return nil, invalid("sql is required")
	}
	rows, err := s.ro.Query(q)
	if err != nil {
		return nil, invalid("%v", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, invalid("%v", err)
	}
	res := &QueryResult{Columns: cols, Rows: [][]any{}}
	for len(res.Rows) < MaxQueryRows && rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, invalid("%v", err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		res.Rows = append(res.Rows, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, invalid("%v", err)
	}
	return res, nil
}
