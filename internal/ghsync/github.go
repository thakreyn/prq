package ghsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// Oldest first, so pages stay stable while new requests arrive: they
	// land at the end instead of shifting earlier pages.
	searchQuery    = "is:open is:pr review-requested:@me archived:false sort:created-asc"
	searchPageSize = 50
	maxSearchPages = 5 // 250 open requests is far more than anyone reviews
	nodesBatch     = 100
	lookupBatch    = 25
	maxBody        = 10 << 20
)

// prFragment is everything sync reads about a PR. Phase 2 added the review
// bodies, the last 20 COMMENTED reviews with their first comments (to tell
// a reply in a thread from a review), and removed review requests; the
// request count stays the same.
//
// recent adds about 20 rate-limit points to a request of 100 PRs (each of
// its reviews is one more connection); reading comments under all 100
// reviews would cost about 100. A tick only needs the reviews since the
// last one, which are the most recent.
const prFragment = `
fragment pr on PullRequest {
  id number url title state createdAt updatedAt closedAt mergedAt
  author { login }
  repository { nameWithOwner }
  reviews(last: 100, states: [APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED]) {
    nodes { id viewerDidAuthor state body submittedAt commit { oid } }
  }
  recent: reviews(last: 20, states: [COMMENTED]) {
    nodes { id comments(first: 5) { totalCount nodes { replyTo { id } } } }
  }
  viewerLatestReview { state submittedAt commit { oid } }
  timelineItems(itemTypes: [REVIEW_REQUESTED_EVENT, REVIEW_REQUEST_REMOVED_EVENT], last: 30) {
    nodes {
      __typename
      ... on ReviewRequestedEvent { createdAt requestedReviewer { ... on User { login } ... on Team { slug } } }
      ... on ReviewRequestRemovedEvent { createdAt requestedReviewer { ... on User { login } ... on Team { slug } } }
    }
  }
}`

type prNode struct {
	ID        string `json:"id"`
	Number    int64  `json:"number"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	State     string `json:"state"` // OPEN, CLOSED or MERGED
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	ClosedAt  string `json:"closedAt"`
	MergedAt  string `json:"mergedAt"`
	Author    *struct {
		Login string `json:"login"`
	} `json:"author"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Reviews struct {
		Nodes []review `json:"nodes"`
	} `json:"reviews"`
	Recent struct {
		Nodes []recentReview `json:"nodes"`
	} `json:"recent"`
	ViewerLatestReview *review `json:"viewerLatestReview"`
	TimelineItems      struct {
		Nodes []timelineItem `json:"nodes"`
	} `json:"timelineItems"`
}

// timelineItem is a ReviewRequestedEvent or a ReviewRequestRemovedEvent.
type timelineItem struct {
	Typename          string `json:"__typename"`
	CreatedAt         string `json:"createdAt"`
	RequestedReviewer *struct {
		Login string `json:"login"` // a user
		Slug  string `json:"slug"`  // a team
	} `json:"requestedReviewer"`
}

const (
	requestedEvent = "ReviewRequestedEvent"
	removedEvent   = "ReviewRequestRemovedEvent"
)

// names reports whether the item names the viewer.
func (it timelineItem) names(viewer string) bool {
	return it.RequestedReviewer != nil && it.RequestedReviewer.Login != "" && strings.EqualFold(it.RequestedReviewer.Login, viewer)
}

// team reports whether the item names a team.
func (it timelineItem) team() bool {
	return it.RequestedReviewer != nil && it.RequestedReviewer.Slug != ""
}

type review struct {
	ID              string `json:"id"`
	ViewerDidAuthor bool   `json:"viewerDidAuthor"`
	State           string `json:"state"`
	Body            string `json:"body"`
	SubmittedAt     string `json:"submittedAt"`
	Commit          *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

// recentReview is one of the last 20 COMMENTED reviews, with its first
// comments.
type recentReview struct {
	ID       string `json:"id"`
	Comments struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			ReplyTo *struct {
				ID string `json:"id"`
			} `json:"replyTo"`
		} `json:"nodes"`
	} `json:"comments"`
}

func (r *review) sha() string {
	if r.Commit == nil {
		return ""
	}
	return r.Commit.OID
}

// viewerReview returns the head commit of the viewer's latest submitted
// review, and whether there is one. Pending (draft) reviews do not count.
// reviews is filtered to submitted states, so a draft never hides an
// earlier submitted review (latestReviews keeps one entry per author and
// would). viewerLatestReview covers a PR with more than 100 reviews.
func (n *prNode) viewerReview() (sha string, ok bool) {
	rs := n.Reviews.Nodes
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].ViewerDidAuthor && rs[i].State != "PENDING" {
			return rs[i].sha(), true
		}
	}
	if r := n.ViewerLatestReview; r != nil && r.State != "" && r.State != "PENDING" {
		return r.sha(), true
	}
	return "", false
}

// requestedAt is when the viewer's review was last requested: the latest
// request naming them, else the latest request at all (a team they are
// on), else "" for unknown. Only add uses it, for created_at, where a
// rough time is better than none.
func (n *prNode) requestedAt(viewer string) string {
	var fallback string
	items := n.TimelineItems.Nodes
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Typename != requestedEvent || it.CreatedAt == "" {
			continue
		}
		if it.names(viewer) {
			return it.CreatedAt
		}
		if fallback == "" {
			fallback = it.CreatedAt
		}
	}
	return fallback
}

// viewerRequests returns the times a request named the viewer, for review
// moves. A request to a team never counts: sync cannot tell which teams
// the viewer is on, and code owner rules add teams on their own, so a
// team request would resume or reopen PRs the viewer has finished with.
func (n *prNode) viewerRequests(viewer string) []string {
	var out []string
	for _, it := range n.TimelineItems.Nodes {
		if it.Typename == requestedEvent && it.CreatedAt != "" && it.names(viewer) {
			out = append(out, it.CreatedAt)
		}
	}
	return out
}

// lookup is a tracked PR with no remote ID yet, found by owner/name/number.
type lookup struct {
	prID        int64
	owner, name string
	number      int64
}

// request is one GraphQL request: any mix of the viewer, a search page, a
// batch of node IDs and a batch of lookups.
type request struct {
	viewer  bool
	search  bool
	after   string
	ids     []string
	lookups []lookup
}

func (r request) build() (string, map[string]any) {
	var params, body []string
	vars := map[string]any{}
	usesPR := false
	if r.viewer {
		body = append(body, "viewer { login }", "rateLimit { remaining resetAt }")
	}
	if r.search {
		params = append(params, "$q: String!", "$after: String")
		vars["q"] = searchQuery
		if r.after != "" {
			vars["after"] = r.after
		} else {
			vars["after"] = nil
		}
		body = append(body, fmt.Sprintf("search(query: $q, type: ISSUE, first: %d, after: $after) { pageInfo { hasNextPage endCursor } nodes { ...pr } }", searchPageSize))
		usesPR = true
	}
	if len(r.ids) > 0 {
		params = append(params, "$ids: [ID!]!")
		vars["ids"] = r.ids
		body = append(body, "nodes(ids: $ids) { ...pr }")
		usesPR = true
	}
	for i, l := range r.lookups {
		o, n, p := "o"+strconv.Itoa(i), "n"+strconv.Itoa(i), "p"+strconv.Itoa(i)
		params = append(params, "$"+o+": String!", "$"+n+": String!", "$"+p+": Int!")
		vars[o], vars[n], vars[p] = l.owner, l.name, l.number
		body = append(body, fmt.Sprintf("l%d: repository(owner: $%s, name: $%s) { pullRequest(number: $%s) { ...pr } }", i, o, n, p))
		usesPR = true
	}
	q := "query"
	if len(params) > 0 {
		q += "(" + strings.Join(params, ", ") + ")"
	}
	q += " {\n  " + strings.Join(body, "\n  ") + "\n}"
	if usesPR {
		q += "\n" + prFragment
	}
	return q, vars
}

// client posts GraphQL requests. It holds the token only in memory and
// never puts it, or any header, in an error.
type client struct {
	http  *http.Client
	url   string
	token string
	now   func() time.Time
}

// result is one decoded response.
type result struct {
	data          map[string]json.RawMessage
	partial       *syncError // GraphQL errors that came with data
	missing       []gqlError // per-PR NOT_FOUND errors, see perPR
	rateRemaining *int
	date          string // GitHub's clock (the Date header), RFC 3339, or ""
}

func (c *client) do(ctx context.Context, r request) (*result, error) {
	q, vars := r.build()
	payload, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.url, "/")+"/graphql", bytes.NewReader(payload))
	if err != nil {
		return nil, &syncError{code: CodeOffline, detail: "bad GitHub URL"}
	}
	req.Header.Set("Authorization", "bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "prq")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// *url.Error names the method and URL only, never headers.
		return nil, &syncError{code: CodeOffline, detail: err.Error()}
	}
	defer resp.Body.Close()
	res := &result{}
	if v, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining")); err == nil {
		res.rateRemaining = &v
	}
	if t, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		res.date = t.UTC().Format(time.RFC3339)
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return res, classifyHTTP(resp, c.now())
	}
	var body struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []gqlError                 `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body); err != nil {
		return res, &syncError{code: CodeOffline, detail: "unreadable response from GitHub"}
	}
	var global []gqlError
	for _, e := range body.Errors {
		if perPR(e) {
			res.missing = append(res.missing, e)
		} else {
			global = append(global, e)
		}
	}
	gerr := classifyGraphQL(global, resp.Header, c.now())
	if len(body.Data) == 0 && len(body.Errors) > 0 && gerr == nil {
		gerr = classifyGraphQL(body.Errors, resp.Header, c.now())
	}
	if len(body.Data) == 0 {
		if gerr == nil {
			gerr = &syncError{code: CodeOffline, detail: "empty response from GitHub"}
		}
		return res, gerr
	}
	res.data, res.partial = body.Data, gerr
	return res, nil
}

// field decodes data[key] into v. A missing or null key leaves v alone.
func (r *result) field(key string, v any) error {
	raw, ok := r.data[key]
	if !ok || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return &syncError{code: CodeOffline, detail: "unexpected " + key + " in GitHub response"}
	}
	return nil
}

func itoa(i int) string     { return strconv.Itoa(i) }
func itoa64(i int64) string { return strconv.FormatInt(i, 10) }
