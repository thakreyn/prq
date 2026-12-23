package ghsync

import (
	"sort"
	"strings"
)

// Review-driven moves (phase 2). Sync turns what happened on GitHub since
// the PR's floor into a list of events, in GitHub time order, and makes the
// moves each one calls for from the PR's status at that point:
//
//	you comment or request changes   queued: pick, comment; reviewing: comment;
//	                                 changes, done: reopen, pick, comment
//	you approve                      queued: pick, done; reviewing or
//	                                 waiting_on_author: done
//	your review is requested again   waiting_on_author: resume; done: reopen
//	your request is removed, and     queued: drop
//	  you have not reviewed
//
// Nothing else moves a PR: not a push, not a draft (pending) review, not a
// dismissed review, not a reply in a review thread, not a request to a
// team. A PR the viewer wrote is never moved by review events.

// Values of "github_event" in the data of sync's moves.
const (
	evCommented        = "review_commented"
	evChangesRequested = "review_changes_requested"
	evApproved         = "review_approved"
	evRerequested      = "rerequested"
	evRequestRemoved   = "request_removed"
)

// ghEvent is one thing that happened on GitHub that can move a PR.
type ghEvent struct {
	kind string // one of the ev* constants
	at   string // GitHub time
}

// floor is the time before which sync ignores GitHub events on p: the
// later of the mark and the user's last state move. The user's move wins
// over anything that happened on GitHub before it. "" means p has no mark
// yet: sync then sets one and makes no review moves.
func floor(p *PR) string {
	if p.SyncedAt == nil || *p.SyncedAt == "" {
		return ""
	}
	return latest(*p.SyncedAt, p.LastManualMove)
}

// reviewEvents lists the events on n after floor, oldest first. It is
// empty for a PR with no floor, or one the viewer wrote.
func (n *prNode) reviewEvents(viewer, floor string) []ghEvent {
	if floor == "" || viewer == "" || (n.Author != nil && strings.EqualFold(n.Author.Login, viewer)) {
		return nil
	}
	var evs []ghEvent
	_, reviewed := n.viewerReview()
	for i := range n.Reviews.Nodes {
		r := &n.Reviews.Nodes[i]
		if !r.ViewerDidAuthor {
			continue
		}
		var kind string
		switch r.State {
		case "COMMENTED":
			if n.threadReply(r) {
				continue
			}
			kind = evCommented
		case "CHANGES_REQUESTED":
			kind = evChangesRequested
		case "APPROVED":
			kind = evApproved
		default: // DISMISSED, PENDING
			continue
		}
		if newer(r.SubmittedAt, floor) {
			evs = append(evs, ghEvent{kind, r.SubmittedAt})
		}
	}
	requests := n.viewerRequests(viewer)
	for _, at := range requests {
		if newer(at, floor) {
			evs = append(evs, ghEvent{evRerequested, at})
		}
	}
	if !reviewed {
		// Only a request that named the viewer, and only if no request
		// came after it: a remove then a re-request leaves the PR queued.
		var last string
		for _, it := range n.TimelineItems.Nodes {
			if it.Typename == removedEvent && it.names(viewer) && newer(it.CreatedAt, floor) {
				last = latest(last, it.CreatedAt)
			}
		}
		if last != "" {
			again := false
			for _, at := range requests {
				again = again || !newer(last, at)
			}
			if !again {
				evs = append(evs, ghEvent{evRequestRemoved, last})
			}
		}
	}
	sort.SliceStable(evs, func(i, j int) bool { return newer(evs[j].at, evs[i].at) })
	return evs
}

// threadReply reports whether a COMMENTED review by the viewer is only a
// reply in a review thread: no summary, and all its comments are replies.
// One whose comments were not all read counts as a review; one older than
// recent counts as a reply, so an old review never moves the PR.
func (n *prNode) threadReply(r *review) bool {
	if strings.TrimSpace(r.Body) != "" {
		return false
	}
	for _, rr := range n.Recent.Nodes {
		if rr.ID == "" || rr.ID != r.ID {
			continue
		}
		c := rr.Comments
		if len(c.Nodes) == 0 || c.TotalCount > len(c.Nodes) {
			return false
		}
		for _, cm := range c.Nodes {
			if cm.ReplyTo == nil {
				return false
			}
		}
		return true
	}
	return true
}

// steps are the moves an event calls for from a status.
func steps(kind, status string) []string {
	switch kind {
	case evApproved:
		switch status {
		case "queued":
			return []string{"pick", "done"}
		case "reviewing", "waiting_on_author":
			return []string{"done"}
		}
	case evCommented, evChangesRequested:
		switch status {
		case "queued":
			return []string{"pick", "comment"}
		case "reviewing":
			return []string{"comment"}
		case "done": // approved before; a comment alone does not take that back
			if kind == evChangesRequested {
				return []string{"reopen", "pick", "comment"}
			}
		}
	case evRerequested:
		switch status {
		case "waiting_on_author":
			return []string{"resume"}
		case "done": // approved before
			return []string{"reopen"}
		}
	case evRequestRemoved:
		if status == "queued" {
			return []string{"drop"}
		}
	}
	return nil
}
