// Package syncstore connects the sync engine (internal/ghsync) to the
// SQLite store (internal/store). ghsync declares the slice of the store it
// needs with its own small types; this package maps between the two.
package syncstore

import (
	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
)

// Adapter adapts *store.Store to the slice of it that ghsync uses. Errors
// pass through unchanged, so ghsync can match store.ErrConflict and
// store.ErrNotFound with errors.Is.
type Adapter struct{ st *store.Store }

// New wraps st for ghsync.
func New(st *store.Store) Adapter { return Adapter{st} }

var _ ghsync.Store = Adapter{}

func toSyncPR(p *store.PR) *ghsync.PR {
	if p == nil {
		return nil
	}
	return &ghsync.PR{
		ID:            p.ID,
		Repo:          p.Repo,
		Number:        p.Number,
		Status:        p.Status,
		RemoteID:      p.RemoteID,
		LastReviewSHA: p.LastReviewSHA,
		SyncedAt:      p.SyncedAt,
	}
}

func (s Adapter) CreatePR(in ghsync.NewPR) (*ghsync.PR, error) {
	repo, number, remoteID := in.Repo, in.Number, in.RemoteID
	p, err := s.st.CreatePR(store.NewPR{
		Link:      in.Link,
		Repo:      &repo,
		Number:    &number,
		Title:     in.Title,
		Requester: in.Requester,
		RemoteID:  &remoteID,
		Source:    in.Source,
		CreatedAt: in.CreatedAt,
	})
	return toSyncPR(p), err
}

func (s Adapter) MoveWithData(id int64, action, note string, data map[string]any) (*ghsync.PR, error) {
	p, err := s.st.MoveWithData(id, action, note, data)
	return toSyncPR(p), err
}

func (s Adapter) FindByRepoNumber(host, repo string, number int64) (*ghsync.PR, error) {
	p, err := s.st.FindByRepoNumber(host, repo, number)
	if err != nil {
		return nil, err
	}
	out := toSyncPR(p)
	return out, s.addManual(out)
}

func (s Adapter) ListTrackedGitHub() ([]*ghsync.PR, error) {
	return s.toSyncPRs(s.st.ListTrackedGitHub())
}

func (s Adapter) ListApprovedGitHub(since string) ([]*ghsync.PR, error) {
	return s.toSyncPRs(s.st.ListApprovedGitHub(since))
}

func (s Adapter) toSyncPRs(prs []*store.PR, err error) ([]*ghsync.PR, error) {
	if err != nil {
		return nil, err
	}
	out := make([]*ghsync.PR, len(prs))
	for i, p := range prs {
		out[i] = toSyncPR(p)
	}
	return out, s.addManual(out...)
}

// addManual fills in the times of the user's last move and last reopen.
func (s Adapter) addManual(prs ...*ghsync.PR) error {
	ids := make([]int64, len(prs))
	for i, p := range prs {
		ids[i] = p.ID
	}
	moves, err := s.st.LastManualMoves(ids...)
	if err != nil {
		return err
	}
	reopens, err := s.st.LastManualReopens(ids...)
	if err != nil {
		return err
	}
	for _, p := range prs {
		p.LastManualMove, p.LastManualReopen = moves[p.ID], reopens[p.ID]
	}
	return nil
}

func (s Adapter) SetSyncFields(id int64, remoteID, lastReviewSHA *string, syncedAt string) error {
	return s.st.SetSyncFields(id, remoteID, lastReviewSHA, syncedAt)
}

func (s Adapter) RecordSyncRun(r ghsync.SyncRun) error {
	return s.st.RecordSyncRun(store.SyncRun(r))
}

func (s Adapter) LastSyncRun() (*ghsync.SyncRun, error) {
	r, err := s.st.LastSyncRun()
	if r == nil || err != nil {
		return nil, err
	}
	out := ghsync.SyncRun(*r)
	return &out, nil
}

func (s Adapter) Setting(key string) (string, error) { return s.st.Setting(key) }
func (s Adapter) SetSetting(key, value string) error { return s.st.SetSetting(key, value) }
