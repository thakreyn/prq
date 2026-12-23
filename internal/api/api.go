// Package api serves the prq JSON API, the API docs and the dashboard.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
	"github.com/thakreyn/prq/internal/update"
)

type server struct {
	st *store.Store
	// defaultName is the greeting name from -name or PRQ_NAME. A name saved
	// with PUT /api/config takes precedence.
	defaultName string
	// sync is the GitHub sync engine, nil when this build has none.
	sync ghsync.Syncer
	// upd is the update checker, nil when there is none (as in tests).
	upd *update.Checker
	// version is the running version, for the update status without a checker.
	version string
}

// Handler returns the full HTTP handler. static holds the dashboard files
// (index.html at its root); docs is the API.md served at /api/docs; name is
// the default greeting name, empty for none; sync is the GitHub sync engine,
// nil when sync is not built in; upd checks for new releases, nil for none.
func Handler(st *store.Store, static fs.FS, docs []byte, name, version string, sync ghsync.Syncer, upd *update.Checker) http.Handler {
	s := &server{st: st, defaultName: name, sync: sync, upd: upd, version: version}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version, "update": s.updateStatus()})
	})
	mux.HandleFunc("GET /api/config", s.getConfig)
	mux.HandleFunc("PUT /api/config", s.putConfig)
	mux.HandleFunc("GET /api/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Write(docs)
	})

	mux.HandleFunc("POST /api/prs", s.createPR)
	mux.HandleFunc("GET /api/prs", s.listPRs)
	mux.HandleFunc("POST /api/prs/pick-next", s.pickNext)
	mux.HandleFunc("GET /api/prs/{id}", s.getPR)
	mux.HandleFunc("PATCH /api/prs/{id}", s.patchPR)
	mux.HandleFunc("DELETE /api/prs/{id}", s.deletePR)
	mux.HandleFunc("POST /api/prs/{id}/{action}", s.movePR)

	mux.HandleFunc("GET /api/projects", s.listProjects)
	mux.HandleFunc("POST /api/projects", s.createProject)
	mux.HandleFunc("PATCH /api/projects/{id}", s.patchProject)
	mux.HandleFunc("GET /api/tags", s.listTags)
	mux.HandleFunc("POST /api/tags", s.createTag)
	mux.HandleFunc("PATCH /api/tags/{id}", s.patchTag)

	mux.HandleFunc("GET /api/events", s.listEvents)
	mux.HandleFunc("GET /api/summary", s.summary)
	mux.HandleFunc("GET /api/analytics", s.analytics)
	mux.HandleFunc("POST /api/query", s.query)

	mux.HandleFunc("GET /api/sync", s.getSync)
	mux.HandleFunc("POST /api/sync/run", s.runSync)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	})

	files := http.FileServerFS(static)
	mux.HandleFunc("GET /analytics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "analytics.html")
	})
	// "/" rather than "GET /": "GET /" would overlap "/api/" with neither
	// pattern more specific, which ServeMux rejects.
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))

	return logRequests(mux)
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(rw, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s %d", r.Method, r.URL.RequestURI(), rw.status)
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// fail maps a store error to its status code.
func fail(w http.ResponseWriter, err error) {
	var dup *store.DuplicateLinkError
	switch {
	case errors.As(err, &dup):
		writeJSON(w, http.StatusConflict, map[string]any{"error": dup.Error(), "pr": dup.PR})
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid: "))
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, strings.TrimPrefix(err.Error(), "not found: "))
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, strings.TrimPrefix(err.Error(), "conflict: "))
	default:
		log.Printf("error: %v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

// decode reads a JSON body into v. An empty body is fine when optional is true.
func decode(r *http.Request, v any, optional bool) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		return errors.New("cannot read body: " + err.Error())
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		if optional {
			return nil
		}
		return errors.New("body is required")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return errors.New("bad JSON: " + err.Error())
	}
	return nil
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
