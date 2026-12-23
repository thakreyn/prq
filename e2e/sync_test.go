package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/thakreyn/prq/internal/fakegithub"
	"github.com/thakreyn/prq/internal/ghsync"
)

// TestSyncScenario drives one queue through phase 1 of GitHub sync over
// HTTP only: off by default, turned on from the dashboard's PUT
// /api/config, a requested review added, picked, reviewed and merged to
// done, and a PR closed without a review dropped.
func TestSyncScenario(t *testing.T) {
	e := newEnv(t, ghsync.Config{})

	// Off by default: nothing reaches GitHub, even on Retry.
	if s := e.sync(); s.Enabled || s.Code != ghsync.CodeDisabled || s.State != "off" {
		t.Fatalf("default status = %+v, want disabled/off", s)
	}
	var cfg map[string]any
	e.do("GET", "/api/config", nil, &cfg)
	if cfg["sync"] != false {
		t.Fatalf("config.sync = %v, want false", cfg["sync"])
	}
	shop := e.gh.RequestReview("acme/shop", 481, "Fix checkout rounding", "alice")
	if s := e.run(); s.Code != ghsync.CodeDisabled {
		t.Fatalf("run while off = %+v", s)
	}
	if n := e.gh.Requests(); n != 0 {
		t.Fatalf("%d requests reached GitHub while sync was off", n)
	}
	if len(e.prs()) != 0 {
		t.Fatal("a PR was added while sync was off")
	}

	// Turn it on: it syncs at once and adds the requested PR.
	if code := e.do("PUT", "/api/config", map[string]any{"sync": true}, &cfg); code != 200 || cfg["sync"] != true {
		t.Fatalf("PUT sync:true = %d %v", code, cfg)
	}
	waitFor(t, "the first sync", func() bool { return e.sync().LastRun != nil })
	s := e.sync()
	if !s.Enabled || s.Code != ghsync.CodeOK || s.State != "ok" || s.Added != 1 || s.Tracked != 1 || s.NextRun == nil {
		t.Fatalf("after enabling: %+v", s)
	}
	var summary struct {
		Sync ghsync.Status `json:"sync"`
	}
	e.do("GET", "/api/summary", nil, &summary)
	if summary.Sync.Code != ghsync.CodeOK || summary.Sync.Tracked != 1 {
		t.Fatalf("summary.sync = %+v", summary.Sync)
	}
	p := e.pr(shop)
	if p.Link != "https://github.com/acme/shop/pull/481" || p.Repo != "acme/shop" || *p.Number != 481 ||
		p.Title != "Fix checkout rounding" || p.Requester != "alice" || p.Status != "queued" || p.Priority != 2 {
		t.Fatalf("added PR = %+v", p)
	}
	if d := e.eventData(p.ID, "added"); d["source"] != "github" {
		t.Fatalf("added event data = %v, want source github", d)
	}

	// The user picks it; GitHub records a review that does not approve, and
	// the merge.
	e.move(p.ID, "pick")
	e.gh.Review(shop, true, "CHANGES_REQUESTED", "c0ffee")
	e.gh.Close(shop, true)
	if s := e.run(); s.Code != ghsync.CodeOK {
		t.Fatalf("run = %+v", s)
	}
	if p = e.pr(shop); p.Status != "done" {
		t.Fatalf("merged after review: status %s, want done", p.Status)
	}
	if d := e.eventData(p.ID, "done"); d["source"] != "github" || d["github_state"] != "merged" {
		t.Fatalf("done event data = %v", d)
	}

	// A second PR closed without a review is dropped.
	api := e.gh.RequestReview("acme/api", 7, "Bump deps", "bob")
	e.run()
	if p := e.pr(api); p.Status != "queued" {
		t.Fatalf("second PR = %s, want queued", p.Status)
	}
	e.gh.Close(api, false)
	e.run()
	dropped := e.pr(api)
	if dropped.Status != "dropped" {
		t.Fatalf("closed without review: %s, want dropped", dropped.Status)
	}
	if d := e.eventData(dropped.ID, "dropped"); d["source"] != "github" || d["github_state"] != "closed" {
		t.Fatalf("drop event data = %v", d)
	}

	if s := e.sync(); s.Code != ghsync.CodeOK || s.Tracked != 0 {
		t.Fatalf("after the closes: %+v", s)
	}
}

// TestNoTokenEndToEnd: a token command that prints nothing shows up in
// /api/sync with its fix, and nothing is sent to GitHub.
func TestNoTokenEndToEnd(t *testing.T) {
	e := newEnv(t, ghsync.Config{DefaultOn: true, TokenCmd: []string{"true"}})
	s := e.run()
	if s.Code != ghsync.CodeNoToken || s.State != "off" || s.Fix == nil || s.Fix.Command != "gh auth login" {
		t.Fatalf("status %+v, want no_token with fix gh auth login", s)
	}
	if n := e.gh.Requests(); n != 0 {
		t.Fatalf("%d requests reached GitHub without a token", n)
	}
}

// TestSyncReviewScenario runs phase 2 against the real store, engine and
// API: a PR goes round a review on GitHub, and another is unrequested and
// requested again.
func TestSyncReviewScenario(t *testing.T) {
	e := newEnv(t, ghsync.Config{})
	var cfg map[string]any
	if code := e.do("PUT", "/api/config", map[string]any{"sync": true}, &cfg); code != 200 {
		t.Fatalf("PUT sync:true = %d", code)
	}
	waitFor(t, "the first sync", func() bool { return e.sync().LastRun != nil })

	step := func(what, wantStatus, wantEvent string) {
		t.Helper()
		if s := e.run(); s.Code != ghsync.CodeOK {
			t.Fatalf("%s: run = %+v", what, s)
		}
		p := e.pr(fakegithub.ID("acme/shop", 12))
		if p.Status != wantStatus {
			t.Fatalf("%s: status %s, want %s", what, p.Status, wantStatus)
		}
		if wantEvent != "" {
			if d := e.events(p.ID)[0]; !strings.Contains(string(d.Data), `"github_event":"`+wantEvent+`"`) {
				t.Fatalf("%s: newest event %s %s, want github_event %s", what, d.Type, d.Data, wantEvent)
			}
		}
	}

	shop := e.gh.RequestReview("acme/shop", 12, "Refund flow", "alice")
	step("requested", "queued", "")
	e.gh.Review(shop, true, "CHANGES_REQUESTED", "aaa")
	step("changes requested", "waiting_on_author", "review_changes_requested")
	e.gh.Reply(shop)
	step("thread reply", "waiting_on_author", "review_changes_requested")
	e.gh.RequestReview("acme/shop", 12, "", "")
	step("requested again", "reviewing", "rerequested")
	e.gh.Review(shop, true, "APPROVED", "bbb")
	step("approved", "done", "review_approved")
	e.gh.Review(shop, true, "CHANGES_REQUESTED", "bbb")
	step("changes after the approval", "waiting_on_author", "review_changes_requested")
	e.gh.Review(shop, true, "APPROVED", "ccc")
	step("approved again", "done", "review_approved")
	if got := len(e.events(e.pr(shop).ID)); got != 9 { // added, picked, commented, resumed, done, reopened, picked, commented, done
		t.Fatalf("%d events, want 9: %+v", got, e.events(e.pr(shop).ID))
	}

	api := e.gh.RequestReview("acme/api", 3, "Rate limits", "bob")
	e.run()
	e.gh.RemoveRequest(api)
	e.run()
	if p := e.pr(api); p.Status != "dropped" {
		t.Fatalf("unrequested: %s, want dropped", p.Status)
	}
	e.gh.RequestReview("acme/api", 3, "", "")
	e.run()
	p := e.pr(api)
	if p.Status != "queued" {
		t.Fatalf("requested again: %s, want queued", p.Status)
	}
	if d := e.eventData(p.ID, "reopened"); d["source"] != "github" || d["github_event"] != "rerequested" {
		t.Fatalf("reopen data = %v", d)
	}

	// A single line comment, then a reply in a thread, before one sync:
	// the line comment still counts.
	e.gh.LineComment(api)
	e.gh.Reply(api)
	e.run()
	if p := e.pr(api); p.Status != "waiting_on_author" {
		t.Fatalf("line comment then reply: %s, want waiting_on_author", p.Status)
	}
}

// TestReopenAfterApprovalAndMerge: sync leaves alone a PR the user brings
// back after it was approved and merged, through the real store.
func TestReopenAfterApprovalAndMerge(t *testing.T) {
	e := newEnv(t, ghsync.Config{DefaultOn: true})
	id := e.gh.RequestReview("acme/shop", 12, "Refund flow", "alice")
	e.run()
	e.gh.Review(id, true, "APPROVED", "aaa")
	e.run()
	p := e.pr(id)
	if p.Status != "done" {
		t.Fatalf("approved: %s, want done", p.Status)
	}
	e.gh.Close(id, true)
	// The fake's clock runs ahead of ours; the user acts after the merge.
	e.store.Now = func() time.Time { return time.Now().Add(time.Minute) }
	e.move(p.ID, "reopen")
	e.move(p.ID, "pick")
	e.run()
	if p := e.pr(id); p.Status != "reviewing" {
		t.Fatalf("after the reopen: %s, want reviewing", p.Status)
	}
}
