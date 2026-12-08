// Package fakegithub is a stand-in for GitHub's GraphQL API, for tests
// only. It answers the queries internal/ghsync sends (viewer, rate limit,
// review-request search, nodes by ID and lookups by owner/name/number)
// from PRs a test scripts, and can fail the way GitHub does (401, SSO,
// rate limit, 403, network errors).
//
// Tests drive it from Go, or over HTTP through the /_fake/ endpoints when it
// runs as its own process (internal/fakegithub/cmd/fakegithub), as the
// browser tests do. Nothing here ever talks to the real GitHub.
package fakegithub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Failure modes for Fail.
const (
	OK           = ""
	Unauthorized = "unauthorized" // 401: token expired or revoked
	SSO          = "sso"          // 403 with X-GitHub-SSO
	RateLimited  = "rate_limited" // 403 with X-RateLimit-Remaining: 0 and Retry-After
	NoAccess     = "no_access"    // plain 403
	Offline      = "offline"      // the connection is dropped without an answer
)

// SSOURL is the authorization link the SSO failure sends.
const SSOURL = "https://github.com/orgs/acme/sso?authorization_request=fake"

const timeFormat = "2006-01-02T15:04:05Z"

// Review is one submitted review.
type Review struct {
	ID          string
	ByViewer    bool
	State       string // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED
	Body        string // the summary; "" for a reply or a single comment
	Reply       bool   // only a reply in an existing review thread
	Line        bool   // a single new line comment with no summary
	SubmittedAt string
	SHA         string
}

// Request is a review request for the viewer, or its removal.
type Request struct {
	Removed bool
	At      string
}

// PR is a pull request as the fake knows it.
type PR struct {
	ID, Repo, Title, Author string
	Number                  int64
	State                   string // OPEN, CLOSED or MERGED
	CreatedAt, UpdatedAt    string
	ClosedAt, MergedAt      string
	Requested               bool   // the viewer's review is requested
	RequestedAt             string // when it was last requested
	Requests                []Request
	Reviews                 []Review
}

// Server is a fake GitHub. Its zero value is not usable; call New.
type Server struct {
	mu         sync.Mutex
	token      string
	viewer     string
	prs        map[string]*PR
	order      []string
	failure    string
	retryAfter int
	requests   int
	clock      time.Time // last time handed out; every change moves it on
}

// New makes a fake GitHub that accepts only token and answers as viewer.
func New(token, viewer string) *Server {
	return &Server{token: token, viewer: viewer, prs: map[string]*PR{}, retryAfter: 1}
}

// tick returns a time after every earlier one, so each change on the fake
// is strictly later than the last, as on GitHub. Called with s.mu held.
func (s *Server) tick() string {
	now := time.Now().UTC().Truncate(time.Second)
	if !now.After(s.clock) {
		now = s.clock.Add(time.Second)
	}
	s.clock = now
	return now.Format(timeFormat)
}

// ID is the node ID the fake gives repo#number.
func ID(repo string, number int64) string {
	return fmt.Sprintf("PR_%s_%d", strings.ReplaceAll(repo, "/", "_"), number)
}

// RequestReview opens repo#number (if new) and requests the viewer's
// review. It returns the PR's node ID.
func (s *Server) RequestReview(repo string, number int64, title, author string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := ID(repo, number)
	p, ok := s.prs[id]
	if !ok {
		at := s.tick()
		p = &PR{ID: id, Repo: repo, Number: number, Title: title, Author: author, State: "OPEN", CreatedAt: at}
		s.prs[id] = p
		s.order = append(s.order, id)
	}
	at := s.tick()
	p.Requested, p.RequestedAt, p.UpdatedAt = true, at, at
	p.Requests = append(p.Requests, Request{At: at})
	return id
}

// RemoveRequest removes the viewer's review request, as the author can.
func (s *Server) RemoveRequest(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.prs[id]
	if !ok {
		return fmt.Errorf("no PR %s", id)
	}
	at := s.tick()
	p.Requested, p.UpdatedAt = false, at
	p.Requests = append(p.Requests, Request{Removed: true, At: at})
	return nil
}

// Reply records a reply by the viewer in a review thread, which GitHub
// stores as a COMMENTED review with no summary.
func (s *Server) Reply(id string) error {
	return s.addReview(id, Review{ByViewer: true, State: "COMMENTED", Reply: true, SHA: "abc123"})
}

// LineComment records "Add single comment" by the viewer: a COMMENTED
// review with no summary and one new line comment.
func (s *Server) LineComment(id string) error {
	return s.addReview(id, Review{ByViewer: true, State: "COMMENTED", Line: true, SHA: "abc123"})
}

// Review records a review with a summary on the PR, by the viewer when
// byViewer is true.
func (s *Server) Review(id string, byViewer bool, state, sha string) error {
	return s.addReview(id, Review{ByViewer: byViewer, State: state, Body: "Review notes", SHA: sha})
}

func (s *Server) addReview(id string, r Review) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.prs[id]
	if !ok {
		return fmt.Errorf("no PR %s", id)
	}
	at := s.tick()
	r.ID, r.SubmittedAt = fmt.Sprintf("PRR_%s_%d", id, len(p.Reviews)+1), at
	p.Reviews = append(p.Reviews, r)
	p.UpdatedAt = at
	if r.ByViewer {
		p.Requested = false // GitHub clears the request once you review
	}
	return nil
}

// Close closes the PR, merging it when merged is true.
func (s *Server) Close(id string, merged bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.prs[id]
	if !ok {
		return fmt.Errorf("no PR %s", id)
	}
	at := s.tick()
	p.State, p.ClosedAt, p.UpdatedAt = "CLOSED", at, at
	if merged {
		p.State, p.MergedAt = "MERGED", at
	}
	return nil
}

// Fail makes every GraphQL request fail in mode, or succeed with OK.
func (s *Server) Fail(mode string) error {
	switch mode {
	case OK, Unauthorized, SSO, RateLimited, NoAccess, Offline:
	default:
		return fmt.Errorf("unknown failure mode %q", mode)
	}
	s.mu.Lock()
	s.failure = mode
	s.mu.Unlock()
	return nil
}

// Requests is how many GraphQL requests have reached the fake.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Get returns a copy of the PR with the given node ID.
func (s *Server) Get(id string) (PR, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.prs[id]
	if !ok {
		return PR{}, false
	}
	c := *p
	c.Reviews = append([]Review(nil), p.Reviews...)
	c.Requests = append([]Request(nil), p.Requests...)
	return c, true
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_fake/") {
		s.control(w, r)
		return
	}
	if r.URL.Path != "/graphql" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	s.graphql(w, r)
}

func (s *Server) graphql(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"message":"Problems parsing JSON"}`, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++

	switch s.failure {
	case Offline:
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	case RateLimited:
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", fmt.Sprint(s.retryAfter))
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "API rate limit exceeded"})
		return
	case SSO:
		w.Header().Set("X-GitHub-SSO", "required; url="+SSOURL)
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "Resource protected by organization SAML enforcement."})
		return
	case NoAccess:
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "Resource not accessible by personal access token"})
		return
	}
	if r.Header.Get("Authorization") != "bearer "+s.token || s.failure == Unauthorized {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Bad credentials"})
		return
	}

	data := map[string]any{}
	if strings.Contains(body.Query, "viewer {") {
		data["viewer"] = map[string]any{"login": s.viewer}
		data["rateLimit"] = map[string]any{"remaining": 4990, "resetAt": time.Now().Add(time.Hour).UTC().Format(timeFormat)}
	}
	if strings.Contains(body.Query, "search(") {
		nodes := []any{}
		for _, id := range s.order {
			if p := s.prs[id]; p.State == "OPEN" && p.Requested {
				nodes = append(nodes, s.node(p))
			}
		}
		data["search"] = map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
			"nodes":    nodes,
		}
	}
	if ids, ok := body.Variables["ids"].([]any); ok {
		out := make([]any, len(ids))
		for i, id := range ids {
			if key, ok := id.(string); ok {
				if p, ok := s.prs[key]; ok {
					out[i] = s.node(p)
				}
			}
		}
		data["nodes"] = out
	}
	for i := 0; ; i++ {
		owner, ok := body.Variables[fmt.Sprintf("o%d", i)].(string)
		if !ok {
			break
		}
		name, _ := body.Variables[fmt.Sprintf("n%d", i)].(string)
		number, _ := body.Variables[fmt.Sprintf("p%d", i)].(float64)
		var pr any
		for _, p := range s.prs {
			if strings.EqualFold(p.Repo, owner+"/"+name) && p.Number == int64(number) {
				pr = s.node(p)
			}
		}
		data[fmt.Sprintf("l%d", i)] = map[string]any{"pullRequest": pr}
	}
	w.Header().Set("X-RateLimit-Remaining", "4990")
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// node is p in the shape of the PullRequest fragment ghsync asks for.
func (s *Server) node(p *PR) map[string]any {
	null := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	reviews, recent := []any{}, []any{}
	var latest any
	for _, r := range p.Reviews {
		rv := map[string]any{"id": r.ID, "viewerDidAuthor": r.ByViewer, "state": r.State, "body": r.Body,
			"submittedAt": r.SubmittedAt, "commit": map[string]any{"oid": r.SHA}}
		reviews = append(reviews, rv)
		if r.State == "COMMENTED" {
			cs := []any{}
			switch {
			case r.Reply:
				cs = append(cs, map[string]any{"replyTo": map[string]any{"id": "PRRC_parent"}})
			case r.Line:
				cs = append(cs, map[string]any{"replyTo": nil})
			}
			recent = append(recent, map[string]any{"id": r.ID, "comments": map[string]any{"totalCount": len(cs), "nodes": cs}})
		}
		if r.ByViewer {
			latest = rv
		}
	}
	if len(recent) > 20 {
		recent = recent[len(recent)-20:]
	}
	timeline := []any{}
	for _, rq := range p.Requests {
		typ := "ReviewRequestedEvent"
		if rq.Removed {
			typ = "ReviewRequestRemovedEvent"
		}
		timeline = append(timeline, map[string]any{"__typename": typ, "createdAt": rq.At, "requestedReviewer": map[string]any{"login": s.viewer}})
	}
	return map[string]any{
		"id": p.ID, "number": p.Number, "url": fmt.Sprintf("https://github.com/%s/pull/%d", p.Repo, p.Number),
		"title": p.Title, "state": p.State, "createdAt": p.CreatedAt, "updatedAt": p.UpdatedAt,
		"closedAt": null(p.ClosedAt), "mergedAt": null(p.MergedAt),
		"author":             map[string]any{"login": p.Author},
		"repository":         map[string]any{"nameWithOwner": p.Repo},
		"reviews":            map[string]any{"nodes": reviews},
		"recent":             map[string]any{"nodes": recent},
		"viewerLatestReview": latest,
		"timelineItems":      map[string]any{"nodes": timeline},
	}
}

// control serves the /_fake/ endpoints, for driving the fake from another
// process:
//
//	POST /_fake/request {"repo","number","title","author"} -> {"id"}
//	POST /_fake/review  {"id","by_viewer","state","sha"}
//	POST /_fake/unrequest {"id"}   (the author removes the viewer's request)
//	POST /_fake/reply   {"id"}      (the viewer replies in a review thread)
//	POST /_fake/line    {"id"}      (the viewer adds a single line comment)
//	POST /_fake/close   {"id","merged"}
//	POST /_fake/fail    {"mode"}  ("" to succeed again)
//	GET  /_fake/requests          -> {"count"}
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_fake/requests" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"count": s.Requests()})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use POST"})
		return
	}
	var in struct {
		ID       string `json:"id"`
		Repo     string `json:"repo"`
		Number   int64  `json:"number"`
		Title    string `json:"title"`
		Author   string `json:"author"`
		ByViewer *bool  `json:"by_viewer"`
		State    string `json:"state"`
		SHA      string `json:"sha"`
		Merged   bool   `json:"merged"`
		Mode     string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	var err error
	out := map[string]any{"ok": true}
	switch r.URL.Path {
	case "/_fake/request":
		if in.Repo == "" || in.Number <= 0 {
			err = fmt.Errorf("repo and number are required")
			break
		}
		out["id"] = s.RequestReview(in.Repo, in.Number, in.Title, orDefault(in.Author, "alice"))
	case "/_fake/review":
		err = s.Review(in.ID, in.ByViewer == nil || *in.ByViewer, orDefault(in.State, "APPROVED"), orDefault(in.SHA, "abc123"))
	case "/_fake/unrequest":
		err = s.RemoveRequest(in.ID)
	case "/_fake/reply":
		err = s.Reply(in.ID)
	case "/_fake/line":
		err = s.LineComment(in.ID)
	case "/_fake/close":
		err = s.Close(in.ID, in.Merged)
	case "/_fake/fail":
		err = s.Fail(in.Mode)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown endpoint"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
