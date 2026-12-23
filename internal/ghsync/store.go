package ghsync

// The store changes for sync (remote_id, sync_runs, MoveWithData, ...) are
// built in parallel with this package, so ghsync declares the small slice of
// the store it needs in its own types. The integration step adapts
// *store.Store to Store in a few lines; errors keep their store sentinels
// (store.ErrConflict, store.ErrNotFound), which ghsync checks with errors.Is.

// PR is what sync needs to know about a PR in the queue.
type PR struct {
	ID            int64
	Repo          string // owner/name as stored
	Number        *int64
	Status        string
	RemoteID      *string // GitHub node ID
	LastReviewSHA *string // head commit of the user's latest review
	SyncedAt      *string // store.TimeFormat; a GitHub time, see Engine.update
	// LastManualMove is the time of the latest state move sync did not
	// make (store.TimeFormat, local clock), or "" for none. Set by
	// ListTrackedGitHub, ListApprovedGitHub and FindByRepoNumber.
	LastManualMove string
	// LastManualReopen is the same for the latest reopen alone.
	LastManualReopen string
}

// NewPR is a PR to add from GitHub. It maps onto store.NewPR with Repo,
// Number and RemoteID as pointers and no project, tags or priority, so new
// PRs come in as P2.
type NewPR struct {
	Link      string
	Repo      string
	Number    int64
	Title     string
	Requester string
	RemoteID  string
	Source    string // "github"
	CreatedAt string // store.TimeFormat; when the review was requested, or "" for now
}

// SyncRun is one row of sync_runs. Its fields match store.SyncRun, so the
// adapter converts with store.SyncRun(r).
type SyncRun struct {
	StartedAt, FinishedAt, Code, Error string
	Added                              int
	RateRemaining                      *int
}

// Store is the part of *store.Store that sync uses.
type Store interface {
	// CreatePR returns an error wrapping store.ErrConflict for a duplicate link.
	CreatePR(NewPR) (*PR, error)
	// MoveWithData returns an error wrapping store.ErrConflict when the
	// state machine does not allow the move.
	MoveWithData(id int64, action, note string, data map[string]any) (*PR, error)
	// FindByRepoNumber returns an error wrapping store.ErrNotFound when none.
	// Like ListTrackedGitHub, it fills in LastManualMove and
	// LastManualReopen.
	FindByRepoNumber(host, repo string, number int64) (*PR, error)
	// ListTrackedGitHub lists github.com PRs in queued, reviewing or
	// waiting_on_author, with LastManualMove and LastManualReopen.
	ListTrackedGitHub() ([]*PR, error)
	// ListApprovedGitHub lists github.com PRs that sync moved to done for
	// the user's approval at or after since, with the same two times.
	ListApprovedGitHub(since string) ([]*PR, error)
	SetSyncFields(id int64, remoteID, lastReviewSHA *string, syncedAt string) error
	RecordSyncRun(SyncRun) error
	LastSyncRun() (*SyncRun, error) // nil, nil before the first run
	Setting(key string) (string, error)
	SetSetting(key, value string) error
}

// settingKey holds "on", "off", or nothing (use Config.DefaultOn).
const settingKey = "github_sync"
