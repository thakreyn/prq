package api

import (
	"net/http"

	"github.com/thakreyn/prq/internal/ghsync"
)

// unavailable is the status when prq was built without a sync engine.
var unavailable = ghsync.Status{
	Enabled: false,
	State:   "off",
	Code:    ghsync.CodeDisabled,
	Message: "GitHub sync is not available in this build",
}

// syncStatus is the syncer's status, or unavailable when there is none.
func (s *server) syncStatus() ghsync.Status {
	if s.sync == nil {
		return unavailable
	}
	return s.sync.Status()
}

func (s *server) getSync(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.syncStatus())
}

// runSync syncs once and returns the new status. It blocks until the run
// ends or the client goes away.
func (s *server) runSync(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeJSON(w, http.StatusOK, unavailable)
		return
	}
	writeJSON(w, http.StatusOK, s.sync.RunNow(r.Context()))
}
