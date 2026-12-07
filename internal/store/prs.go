package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

type PR struct {
	ID        int64    `json:"id"`
	Link      string   `json:"link"`
	Repo      string   `json:"repo"`
	Number    *int64   `json:"number"`
	Title     string   `json:"title"`
	Requester string   `json:"requester"`
	Project   *string  `json:"project"`
	Tags      []string `json:"tags"`
	Priority  int      `json:"priority"`
	Status    string   `json:"status"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
	PickedAt  *string  `json:"picked_at"`
	ClosedAt  *string  `json:"closed_at"`
	// Set by GitHub sync. RemoteID is GitHub's node ID for the PR.
	RemoteID      *string `json:"remote_id"`
	LastReviewSHA *string `json:"last_review_sha"`
	SyncedAt      *string `json:"synced_at"`
}

var Statuses = []string{"queued", "reviewing", "waiting_on_author", "done", "dropped"}

var ProjectTypes = []string{"internal", "client", "personal", "experimental"}

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// DuplicateLinkError is returned by CreatePR when the link already exists.
type DuplicateLinkError struct{ PR *PR }

func (e *DuplicateLinkError) Error() string { return "a PR with this link already exists" }
func (e *DuplicateLinkError) Unwrap() error { return ErrConflict }

const prSelect = `
SELECT p.id, p.link, p.repo, p.number, p.title, p.requester, pj.name, p.priority, p.status,
       p.created_at, p.updated_at, p.picked_at, p.closed_at,
       p.remote_id, p.last_review_sha, p.synced_at,
       coalesce((SELECT group_concat(t.name, char(31)) FROM pr_tags pt JOIN tags t ON t.id = pt.tag_id
                 WHERE pt.pr_id = p.id), '')
FROM prs p LEFT JOIN projects pj ON pj.id = p.project_id`

const queueOrder = ` ORDER BY p.priority, p.created_at, p.id`

func scanPR(sc interface{ Scan(...any) error }) (*PR, error) {
	var p PR
	var tags string
	if err := sc.Scan(&p.ID, &p.Link, &p.Repo, &p.Number, &p.Title, &p.Requester, &p.Project,
		&p.Priority, &p.Status, &p.CreatedAt, &p.UpdatedAt, &p.PickedAt, &p.ClosedAt,
		&p.RemoteID, &p.LastReviewSHA, &p.SyncedAt, &tags); err != nil {
		return nil, err
	}
	p.Tags = []string{}
	if tags != "" {
		p.Tags = strings.Split(tags, "\x1f")
		sortNames(p.Tags)
	}
	return &p, nil
}

func sortNames(names []string) {
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
}

func getPR(q querier, id int64) (*PR, error) {
	p, err := scanPR(q.QueryRow(prSelect+` WHERE p.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("PR")
	}
	return p, err
}

func (s *Store) GetPR(id int64) (*PR, error) { return getPR(s.db, id) }

// ensureProject returns the id and canonical name of the project, creating it
// with typ (default "client") if it does not exist. Names match case-insensitively.
func ensureProject(q querier, name, typ, now string) (int64, string, error) {
	var id int64
	var canon string
	err := q.QueryRow(`SELECT id, name FROM projects WHERE name = ?`, name).Scan(&id, &canon)
	if err == nil {
		return id, canon, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}
	if typ == "" {
		typ = "client"
	}
	res, err := q.Exec(`INSERT INTO projects (name, type, created_at) VALUES (?, ?, ?)`, name, typ, now)
	if err != nil {
		return 0, "", err
	}
	id, err = res.LastInsertId()
	return id, name, err
}

// ensureTags resolves names to tag ids, creating missing tags. It trims
// names, skips empty ones and drops case-insensitive duplicates. It returns
// ids and canonical names, sorted by name.
func ensureTags(q querier, names []string, now string) ([]int64, []string, error) {
	seen := map[string]bool{}
	type tag struct {
		id   int64
		name string
	}
	var out []tag
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[strings.ToLower(n)] {
			continue
		}
		seen[strings.ToLower(n)] = true
		var t tag
		err := q.QueryRow(`SELECT id, name FROM tags WHERE name = ?`, n).Scan(&t.id, &t.name)
		if errors.Is(err, sql.ErrNoRows) {
			res, err := q.Exec(`INSERT INTO tags (name, created_at) VALUES (?, ?)`, n, now)
			if err != nil {
				return nil, nil, err
			}
			if t.id, err = res.LastInsertId(); err != nil {
				return nil, nil, err
			}
			t.name = n
		} else if err != nil {
			return nil, nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].name) < strings.ToLower(out[j].name) })
	ids := make([]int64, len(out))
	canon := make([]string, len(out))
	for i, t := range out {
		ids[i], canon[i] = t.id, t.name
	}
	return ids, canon, nil
}

func setTags(q querier, prID int64, tagIDs []int64) error {
	if _, err := q.Exec(`DELETE FROM pr_tags WHERE pr_id = ?`, prID); err != nil {
		return err
	}
	for _, t := range tagIDs {
		if _, err := q.Exec(`INSERT INTO pr_tags (pr_id, tag_id) VALUES (?, ?)`, prID, t); err != nil {
			return err
		}
	}
	return nil
}

func addEvent(q querier, prID int64, typ string, from, to *string, data any, note, now string) error {
	if data == nil {
		data = map[string]any{}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = q.Exec(`INSERT INTO events (pr_id, type, from_status, to_status, data, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, prID, typ, from, to, string(b), note, now)
	return err
}

func validPriority(p int) error {
	if p < 0 || p > 3 {
		return invalid("priority must be 0 to 3")
	}
	return nil
}

func validProjectType(t string) error {
	if !oneOf(t, ProjectTypes) {
		return invalid("project type must be one of %s", strings.Join(ProjectTypes, ", "))
	}
	return nil
}

type NewPR struct {
	Link        string   `json:"link"`
	Repo        *string  `json:"repo"`
	Number      *int64   `json:"number"`
	Title       string   `json:"title"`
	Requester   string   `json:"requester"`
	Project     *string  `json:"project"`
	ProjectType string   `json:"project_type"`
	Tags        []string `json:"tags"`
	Priority    *int     `json:"priority"`
	Note        string   `json:"note"`

	// Set by GitHub sync only, never from the API body.
	RemoteID *string `json:"-"`
	// Source, when set, is recorded in the "added" event as {"source": Source}.
	Source string `json:"-"`
	// CreatedAt, when set, replaces now as created_at, so sync can use the
	// time the review was requested and wait times start then, not when sync
	// noticed. The "added" event stays at now, so agents polling
	// GET /api/events?since= still see the add. A time in the future is
	// clamped to now, or waits would come out negative.
	CreatedAt string `json:"-"`
}

// CreatePR adds a PR to the queue and records an "added" event.
func (s *Store) CreatePR(in NewPR) (*PR, error) {
	link := strings.TrimSpace(in.Link)
	if link == "" {
		return nil, invalid("link is required")
	}
	priority := 2
	if in.Priority != nil {
		priority = *in.Priority
	}
	if err := validPriority(priority); err != nil {
		return nil, err
	}
	if in.ProjectType != "" {
		if err := validProjectType(in.ProjectType); err != nil {
			return nil, err
		}
	}
	repo, number := ParseLink(link)
	if in.Repo != nil && strings.TrimSpace(*in.Repo) != "" {
		repo = strings.TrimSpace(*in.Repo)
	}
	if in.Number != nil {
		number = in.Number
	}
	createdAt := ""
	if in.CreatedAt != "" {
		t, err := ParseTime(in.CreatedAt)
		if err != nil {
			return nil, err
		}
		createdAt = t
	}
	var remoteID *string
	if in.RemoteID != nil && *in.RemoteID != "" {
		remoteID = in.RemoteID
	}

	var pr *PR
	err := s.tx(func(tx *sql.Tx) error {
		var existing int64
		err := tx.QueryRow(`SELECT id FROM prs WHERE link = ?`, link).Scan(&existing)
		if err == nil {
			p, err := getPR(tx, existing)
			if err != nil {
				return err
			}
			return &DuplicateLinkError{PR: p}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if remoteID != nil {
			err := tx.QueryRow(`SELECT id FROM prs WHERE remote_id = ?`, *remoteID).Scan(&existing)
			if err == nil {
				return conflict("PR %d already has remote id %s", existing, *remoteID)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		now := s.now()
		created := now
		// Both are TimeFormat, so comparing the strings compares the times.
		if createdAt != "" && createdAt < now {
			created = createdAt
		}
		var projectID *int64
		if in.Project != nil && strings.TrimSpace(*in.Project) != "" {
			id, _, err := ensureProject(tx, strings.TrimSpace(*in.Project), in.ProjectType, now)
			if err != nil {
				return err
			}
			projectID = &id
		}
		res, err := tx.Exec(`INSERT INTO prs (link, repo, number, title, requester, project_id, priority,
			status, created_at, updated_at, remote_id) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?)`,
			link, repo, number, strings.TrimSpace(in.Title), strings.TrimSpace(in.Requester),
			projectID, priority, created, now, remoteID)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		tagIDs, _, err := ensureTags(tx, in.Tags, now)
		if err != nil {
			return err
		}
		if err := setTags(tx, id, tagIDs); err != nil {
			return err
		}
		if pr, err = getPR(tx, id); err != nil {
			return err
		}
		var data any = pr
		if in.Source != "" {
			data = addedData{pr, in.Source}
		}
		return addEvent(tx, id, "added", nil, nil, data, in.Note, now)
	})
	if err != nil {
		return nil, err
	}
	return pr, nil
}

// addedData is the "added" event's data when the PR came from somewhere
// other than a person: the PR's fields plus "source".
type addedData struct {
	*PR
	Source string `json:"source"`
}

type PRFilter struct {
	Statuses    []string
	Project     string
	Tag         string
	ClosedSince string // RFC 3339
}

func (s *Store) ListPRs(f PRFilter) ([]*PR, error) {
	var where []string
	var args []any
	if len(f.Statuses) > 0 {
		ph := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			if !oneOf(st, Statuses) {
				return nil, invalid("unknown status %q", st)
			}
			ph[i] = "?"
			args = append(args, st)
		}
		where = append(where, "p.status IN ("+strings.Join(ph, ",")+")")
	}
	if f.Project != "" {
		where = append(where, "pj.name = ?")
		args = append(args, f.Project)
	}
	if f.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM pr_tags pt JOIN tags t ON t.id = pt.tag_id WHERE pt.pr_id = p.id AND t.name = ?)")
		args = append(args, f.Tag)
	}
	if f.ClosedSince != "" {
		t, err := ParseTime(f.ClosedSince)
		if err != nil {
			return nil, err
		}
		where = append(where, "p.closed_at >= ?")
		args = append(args, t)
	}
	q := prSelect
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.Query(q+queueOrder, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prs := []*PR{}
	for rows.Next() {
		p, err := scanPR(rows)
		if err != nil {
			return nil, err
		}
		prs = append(prs, p)
	}
	return prs, rows.Err()
}

// Patch lists the fields PATCH /api/prs/{id} may change. A nil pointer (or a
// false Set flag) means "leave as is".
type Patch struct {
	Link, Repo, Title, Requester *string
	SetNumber                    bool
	Number                       *int64
	SetProject                   bool
	Project                      *string
	ProjectType                  *string
	SetTags                      bool
	Tags                         []string
	Priority                     *int
	Note                         string
}

type change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

// UpdatePR applies a patch. It records "priority_changed" for a priority
// change and one "updated" event listing every other changed field. A patch
// that changes nothing writes nothing.
func (s *Store) UpdatePR(id int64, p Patch) (*PR, error) {
	if p.Priority != nil {
		if err := validPriority(*p.Priority); err != nil {
			return nil, err
		}
	}
	if p.ProjectType != nil {
		if err := validProjectType(*p.ProjectType); err != nil {
			return nil, err
		}
	}
	if p.Link != nil && strings.TrimSpace(*p.Link) == "" {
		return nil, invalid("link cannot be empty")
	}

	var out *PR
	err := s.tx(func(tx *sql.Tx) error {
		cur, err := getPR(tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		next := *cur
		changes := map[string]change{}

		if p.Link != nil {
			next.Link = strings.TrimSpace(*p.Link)
			if next.Link != cur.Link {
				var other int64
				err := tx.QueryRow(`SELECT id FROM prs WHERE link = ? AND id <> ?`, next.Link, id).Scan(&other)
				if err == nil {
					return conflict("PR %d already has this link", other)
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				// A new link from a known host re-derives repo and number,
				// unless the patch sets them itself.
				if repo, num := ParseLink(next.Link); num != nil {
					if p.Repo == nil {
						next.Repo = repo
					}
					if !p.SetNumber {
						next.Number = num
					}
				}
			}
		}
		if p.Repo != nil {
			next.Repo = strings.TrimSpace(*p.Repo)
		}
		if p.SetNumber {
			next.Number = p.Number
		}
		if p.Title != nil {
			next.Title = strings.TrimSpace(*p.Title)
		}
		if p.Requester != nil {
			next.Requester = strings.TrimSpace(*p.Requester)
		}

		str := func(field, a, b string) {
			if a != b {
				changes[field] = change{a, b}
			}
		}
		str("link", cur.Link, next.Link)
		str("repo", cur.Repo, next.Repo)
		str("title", cur.Title, next.Title)
		str("requester", cur.Requester, next.Requester)
		if !eqInt(cur.Number, next.Number) {
			changes["number"] = change{cur.Number, next.Number}
		}

		var projectID *int64
		if err := tx.QueryRow(`SELECT project_id FROM prs WHERE id = ?`, id).Scan(&projectID); err != nil {
			return err
		}
		if p.SetProject {
			next.Project = nil
			projectID = nil
			if p.Project != nil && strings.TrimSpace(*p.Project) != "" {
				typ := ""
				if p.ProjectType != nil {
					typ = *p.ProjectType
				}
				pid, name, err := ensureProject(tx, strings.TrimSpace(*p.Project), typ, now)
				if err != nil {
					return err
				}
				projectID, next.Project = &pid, &name
			}
			if !eqStr(cur.Project, next.Project) {
				changes["project"] = change{cur.Project, next.Project}
			}
		}

		var tagIDs []int64
		if p.SetTags {
			ids, names, err := ensureTags(tx, p.Tags, now)
			if err != nil {
				return err
			}
			tagIDs = ids
			if strings.Join(names, "\x1f") != strings.Join(cur.Tags, "\x1f") {
				changes["tags"] = change{cur.Tags, names}
			}
		}

		priorityChanged := p.Priority != nil && *p.Priority != cur.Priority
		if len(changes) == 0 && !priorityChanged {
			out = cur
			return nil
		}
		if p.Priority != nil {
			next.Priority = *p.Priority
		}

		if _, err := tx.Exec(`UPDATE prs SET link = ?, repo = ?, number = ?, title = ?, requester = ?,
			project_id = ?, priority = ?, updated_at = ? WHERE id = ?`,
			next.Link, next.Repo, next.Number, next.Title, next.Requester, projectID, next.Priority, now, id); err != nil {
			return err
		}
		if _, ok := changes["tags"]; ok {
			if err := setTags(tx, id, tagIDs); err != nil {
				return err
			}
		}
		if priorityChanged {
			if err := addEvent(tx, id, "priority_changed", nil, nil,
				map[string]int{"from": cur.Priority, "to": next.Priority}, p.Note, now); err != nil {
				return err
			}
		}
		if len(changes) > 0 {
			if err := addEvent(tx, id, "updated", nil, nil, changes, p.Note, now); err != nil {
				return err
			}
		}
		out, err = getPR(tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func eqInt(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func eqStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// DeletePR removes a PR and, through ON DELETE CASCADE, its events and tag links.
func (s *Store) DeletePR(id int64) error {
	res, err := s.db.Exec(`DELETE FROM prs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return notFound("PR")
	}
	return nil
}
