// Package ghsync keeps the prq queue in step with GitHub: it adds PRs whose
// review is requested of the user and moves tracked PRs as reviews happen.
package ghsync

import "context"

// Status codes, one per case the dashboard explains.
const (
	CodeOK           = "ok"
	CodeDisabled     = "disabled"
	CodeNoToken      = "no_token"
	CodeGHMissing    = "gh_missing"
	CodeTokenInvalid = "token_invalid"
	CodeSSORequired  = "sso_required"
	CodeNoAccess     = "no_access"
	CodeRateLimited  = "rate_limited"
	CodeOffline      = "offline"
)

// Status is what GET /api/sync returns and what /api/summary carries as
// "sync". State is the icon colour: "ok" (green), "off" (grey or muted),
// "warn" (amber) or "error" (red).
type Status struct {
	Enabled bool    `json:"enabled"`
	State   string  `json:"state"`
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Fix     *Fix    `json:"fix,omitempty"`
	LastRun *string `json:"last_run"` // RFC 3339 UTC, nil before the first run
	NextRun *string `json:"next_run"` // nil when disabled
	Tracked int     `json:"tracked"`  // open GitHub PRs in the queue
	Added   int     `json:"added"`    // PRs added by the last run
}

// Fix is the one thing the user can do about a Status: a command to copy,
// a link to open, or both.
type Fix struct {
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Syncer is what the API needs from the sync engine.
type Syncer interface {
	Status() Status
	// RunNow re-reads the token, syncs once and returns the new status.
	RunNow(ctx context.Context) Status
	// SetEnabled saves the on/off choice and starts or stops syncing
	// without a restart.
	SetEnabled(on bool) error
}
