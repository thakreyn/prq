package api

import "github.com/thakreyn/prq/internal/update"

// updateStatus is the checker's status, or "not checking" when there is none.
func (s *server) updateStatus() update.Status {
	if s.upd == nil {
		return update.Status{Current: s.version}
	}
	return s.upd.Status()
}

// updateOn is the update check switch as GET /api/config reports it: on
// unless switched off, or turned off for good by flag or environment.
func (s *server) updateOn() bool {
	return s.upd != nil && s.upd.Allowed() && s.upd.On()
}
