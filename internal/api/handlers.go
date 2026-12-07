package api

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
)

func (s *server) createPR(w http.ResponseWriter, r *http.Request) {
	var in store.NewPR
	if err := decode(r, &in, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pr, err := s.st.CreatePR(in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pr)
}

func (s *server) listPRs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	prs, err := s.st.ListPRs(store.PRFilter{
		Statuses:    splitList(q.Get("status")),
		Project:     q.Get("project"),
		Tag:         q.Get("tag"),
		ClosedSince: q.Get("closed_since"),
	})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prs": prs})
}

func (s *server) getPR(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	pr, err := s.st.GetPR(id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

// patchPR reads the body as raw fields so it can tell "absent" from "null".
func (s *server) patchPR(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if err := decode(r, &raw, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var p store.Patch
	isNull := func(v json.RawMessage) bool { return string(v) == "null" }
	for k, v := range raw {
		var err error
		switch k {
		case "link":
			err = json.Unmarshal(v, &p.Link)
		case "repo":
			err = json.Unmarshal(v, &p.Repo)
		case "title":
			err = json.Unmarshal(v, &p.Title)
		case "requester":
			err = json.Unmarshal(v, &p.Requester)
		case "number":
			p.SetNumber = true
			err = json.Unmarshal(v, &p.Number)
		case "project":
			p.SetProject = true
			err = json.Unmarshal(v, &p.Project)
		case "project_type":
			err = json.Unmarshal(v, &p.ProjectType)
		case "tags":
			p.SetTags = true
			err = json.Unmarshal(v, &p.Tags)
		case "priority":
			if isNull(v) {
				writeErr(w, http.StatusBadRequest, "priority cannot be null")
				return
			}
			err = json.Unmarshal(v, &p.Priority)
		case "note":
			err = json.Unmarshal(v, &p.Note)
		case "status":
			writeErr(w, http.StatusBadRequest, "status cannot be changed here; use POST /api/prs/{id}/{action}")
			return
		default:
			continue // ignore unknown fields
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad "+k+": "+err.Error())
			return
		}
		// null on a text field means "leave it": only number and project accept null.
		if isNull(v) && (k == "link" || k == "repo" || k == "title" || k == "requester") {
			writeErr(w, http.StatusBadRequest, k+" cannot be null")
			return
		}
	}
	pr, err := s.st.UpdatePR(id, p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *server) deletePR(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.DeletePR(id); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type noteBody struct {
	Note string `json:"note"`
}

func (s *server) movePR(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	action := r.PathValue("action")
	if !store.IsAction(action) {
		writeErr(w, http.StatusNotFound, "unknown action "+strconv.Quote(action))
		return
	}
	var body noteBody
	if err := decode(r, &body, true); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pr, err := s.st.Move(id, action, body.Note)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *server) pickNext(w http.ResponseWriter, r *http.Request) {
	var body noteBody
	if err := decode(r, &body, true); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pr, err := s.st.PickNext(r.URL.Query().Get("project"), body.Note)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.st.ListProjects()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": ps})
}

type projectBody struct {
	Name *string `json:"name"`
	Type *string `json:"type"`
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var b projectBody
	if err := decode(r, &b, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := s.st.CreateProject(deref(b.Name), deref(b.Type))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) patchProject(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b projectBody
	if err := decode(r, &b, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := s.st.UpdateProject(id, b.Name, b.Type)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *server) listTags(w http.ResponseWriter, r *http.Request) {
	ts, err := s.st.ListTags()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": ts})
}

type tagBody struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (s *server) createTag(w http.ResponseWriter, r *http.Request) {
	var b tagBody
	if err := decode(r, &b, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	t, err := s.st.CreateTag(deref(b.Name), deref(b.Description))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *server) patchTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b tagBody
	if err := decode(r, &b, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	t, err := s.st.UpdateTag(id, b.Name, b.Description)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *server) listEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.EventFilter{Types: splitList(q.Get("type")), Since: q.Get("since"), Until: q.Get("until")}
	for _, p := range []struct {
		name string
		dst  *int64
	}{{"pr_id", &f.PRID}, {"limit", nil}} {
		v := q.Get(p.name)
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, p.name+" must be a positive integer")
			return
		}
		if p.dst != nil {
			*p.dst = n
		} else {
			f.Limit = int(min(n, store.MaxEvents))
		}
	}
	evs, err := s.st.ListEvents(f)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (s *server) summary(w http.ResponseWriter, r *http.Request) {
	sum, err := s.st.Summary(r.URL.Query().Get("project"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		*store.Summary
		Sync ghsync.Status `json:"sync"`
	}{sum, s.syncStatus()})
}

func (s *server) analytics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a, err := s.st.Analytics(q.Get("range"), q.Get("project"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *server) query(w http.ResponseWriter, r *http.Request) {
	var b struct {
		SQL string `json:"sql"`
	}
	if err := decode(r, &b, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.st.Query(b.SQL)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// nameSetting is the settings key for the greeting name saved from the page.
const nameSetting = "name"

type config struct {
	Name string `json:"name"`
	Sync bool   `json:"sync"`
}

func (s *server) config() (*config, error) {
	saved, err := s.st.Setting(nameSetting)
	if err != nil {
		return nil, err
	}
	c := &config{Name: s.defaultName, Sync: s.syncStatus().Enabled}
	if saved != "" {
		c.Name = saved
	}
	return c, nil
}

func (s *server) getConfig(w http.ResponseWriter, r *http.Request) {
	c, err := s.config()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// putConfig saves the fields it is sent: the greeting name, sync on or off,
// or both. An empty name clears the saved one, so the -name / PRQ_NAME
// default applies again. Every field is checked before anything is saved.
func (s *server) putConfig(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decode(r, &raw, false); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rawName, hasName := raw["name"]
	rawSync, hasSync := raw["sync"]
	if !hasName && !hasSync {
		writeErr(w, http.StatusBadRequest, "send name, sync or both (use \"name\": \"\" to clear the name)")
		return
	}

	var name string
	if hasName {
		var n *string
		if err := json.Unmarshal(rawName, &n); err != nil || n == nil {
			writeErr(w, http.StatusBadRequest, "name must be a string (use \"\" to clear it)")
			return
		}
		var err error
		if name, err = store.CleanName(*n); err != nil {
			fail(w, err)
			return
		}
	}
	var on bool
	if hasSync {
		var b *bool
		if err := json.Unmarshal(rawSync, &b); err != nil || b == nil {
			writeErr(w, http.StatusBadRequest, "sync must be true or false")
			return
		}
		on = *b
		if on && s.sync == nil {
			writeErr(w, http.StatusConflict, "GitHub sync is not available in this build")
			return
		}
	}

	// Sync first: it is the change most likely to fail. If the name then
	// fails to save, put sync back, so a failed request changes nothing.
	switched := false
	if hasSync && s.sync != nil {
		was := s.sync.Status().Enabled
		if err := s.sync.SetEnabled(on); err != nil {
			fail(w, err)
			return
		}
		switched = was != on
	}
	if hasName {
		if err := s.st.SetSetting(nameSetting, name); err != nil {
			if switched {
				if rerr := s.sync.SetEnabled(!on); rerr != nil {
					log.Printf("error: putting sync back after a failed name save: %v", rerr)
				}
			}
			fail(w, err)
			return
		}
	}
	s.getConfig(w, r)
}
