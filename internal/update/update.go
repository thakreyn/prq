// Package update checks, about once a day, whether a newer prq has been
// released. It asks GitHub for the latest release of thakreyn/prq and
// compares its tag with the running version. The request carries no token
// and none of the user's data: only prq's version, in the User-Agent. The
// answer is kept in the settings table, so a restart does not ask again.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

// DefaultURL is GitHub's latest-release endpoint for prq.
const DefaultURL = "https://api.github.com/repos/thakreyn/prq/releases/latest"

// Settings keys. offSetting holds "off" when the check was switched off
// with PUT /api/config; cacheSetting holds the last answer as JSON.
const (
	offSetting   = "update_check"
	cacheSetting = "update_latest"
)

// releasePrefix is where a release page must live for the dashboard to link to it.
const releasePrefix = "https://github.com/thakreyn/prq/releases/"

// Settings is where the switch and the last answer are kept: store.Store.
type Settings interface {
	Setting(key string) (string, error)
	SetSetting(key, value string) error
}

// Config sets up a Checker. Zero values get the defaults.
type Config struct {
	Current string // the running version, as GET /api/health reports it
	// Allowed is false when -update-check=false or PRQ_UPDATE_CHECK=off:
	// prq then never checks, whatever is saved.
	Allowed  bool
	Store    Settings
	URL      string        // default DefaultURL
	Client   *http.Client  // default: a client with a 15s timeout
	Interval time.Duration // between checks; default 24h
	Retry    time.Duration // after a failed check; default 6h
	Delay    time.Duration // first check after start, at the earliest; default 1m
	Logf     func(format string, args ...any)
	Now      func() time.Time
}

// Status is what the API reports.
type Status struct {
	// Enabled is whether prq checks: allowed by flag and environment, not
	// switched off, and running a release or pseudo-version (not "dev").
	Enabled   bool   `json:"enabled"`
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	URL       string `json:"url,omitempty"` // the release page of Latest
	Available bool   `json:"available"`     // Latest is newer than Current
	CheckedAt string `json:"checked_at,omitempty"`
}

// cache is the last answer, as stored under cacheSetting.
type cache struct {
	Version   string `json:"version"`
	URL       string `json:"url"`
	ETag      string `json:"etag,omitempty"`
	CheckedAt string `json:"checked_at"`
}

// Checker runs the checks. Its methods are safe for concurrent use.
type Checker struct {
	cfg  Config
	wake chan struct{}

	mu     sync.Mutex
	off    bool // switched off with SetEnabled(false)
	last   cache
	nextAt time.Time
}

// New returns a Checker with the switch and last answer read from the store.
func New(cfg Config) *Checker {
	if cfg.URL == "" {
		cfg.URL = DefaultURL
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 24 * time.Hour
	}
	if cfg.Retry <= 0 {
		cfg.Retry = 6 * time.Hour
	}
	if cfg.Delay <= 0 {
		cfg.Delay = time.Minute
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := &Checker{cfg: cfg, wake: make(chan struct{}, 1)}
	if v, err := cfg.Store.Setting(offSetting); err != nil {
		cfg.Logf("update check: reading the setting: %v", err)
	} else {
		c.off = v == "off"
	}
	if v, err := cfg.Store.Setting(cacheSetting); err != nil {
		cfg.Logf("update check: reading the last answer: %v", err)
	} else if v != "" {
		var last cache
		if json.Unmarshal([]byte(v), &last) == nil && validRelease(last.Version, last.URL) {
			c.last = last
		}
	}
	return c
}

// checkable reports whether the running version can be compared at all.
func (c *Checker) checkable() bool { return semver.IsValid(c.cfg.Current) }

// Status returns what is known now. It never makes a request.
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := Status{
		Enabled:   c.cfg.Allowed && !c.off && c.checkable(),
		Current:   c.cfg.Current,
		Latest:    c.last.Version,
		URL:       c.last.URL,
		CheckedAt: c.last.CheckedAt,
	}
	st.Available = c.checkable() && st.Latest != "" && semver.Compare(st.Latest, st.Current) > 0
	return st
}

// Allowed reports whether the check can be switched on: false when the
// flag or environment turned it off for good.
func (c *Checker) Allowed() bool { return c.cfg.Allowed }

// On reports the saved switch: false after SetEnabled(false).
func (c *Checker) On() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.off
}

// SetEnabled saves the switch. Switching on checks soon if a check is due;
// switching off stops future checks (one in flight finishes).
func (c *Checker) SetEnabled(on bool) error {
	v := ""
	if !on {
		v = "off"
	}
	if err := c.cfg.Store.SetSetting(offSetting, v); err != nil {
		return err
	}
	c.mu.Lock()
	c.off = !on
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return nil
}

// Start checks on a schedule until ctx is done: no sooner than Delay after
// start, then every Interval after the last answer (Retry after a failure).
// It returns at once when the check is not allowed or the version is "dev".
func (c *Checker) Start(ctx context.Context) {
	if !c.cfg.Allowed || !c.checkable() {
		return
	}
	now := c.cfg.Now()
	c.mu.Lock()
	c.nextAt = now.Add(c.cfg.Delay)
	if t, err := time.Parse(time.RFC3339, c.last.CheckedAt); err == nil {
		if due := t.Add(c.cfg.Interval); due.After(c.nextAt) {
			c.nextAt = due
		}
	}
	c.mu.Unlock()

	// Since Go 1.23, Reset drops a value the timer already sent, so the
	// timer can be reset whichever case of the select ran.
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		c.mu.Lock()
		off, wait := c.off, c.nextAt.Sub(c.cfg.Now())
		c.mu.Unlock()
		if off {
			wait = c.cfg.Interval // nothing to do until SetEnabled wakes us
		}
		timer.Reset(max(wait, 0))
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			continue
		case <-timer.C:
		}
		if c.On() && !c.cfg.Now().Before(c.nextAtLocked()) {
			c.CheckNow(ctx)
		}
	}
}

func (c *Checker) nextAtLocked() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nextAt
}

// CheckNow asks GitHub once and returns the new status. It schedules the
// next check either way. It checks even when switched off; Start does not
// call it then.
func (c *Checker) CheckNow(ctx context.Context) Status {
	now := c.cfg.Now()
	got, err := c.fetch(ctx)
	c.mu.Lock()
	if err != nil {
		c.nextAt = now.Add(c.cfg.Retry)
		c.mu.Unlock()
		if ctx.Err() == nil {
			c.cfg.Logf("update check: %v; trying again in %s", err, c.cfg.Retry)
		}
		return c.Status()
	}
	got.CheckedAt = now.UTC().Format(time.RFC3339)
	isNew := got.Version != c.last.Version
	c.last = got
	c.nextAt = now.Add(c.cfg.Interval)
	c.mu.Unlock()

	if b, err := json.Marshal(got); err == nil {
		if err := c.cfg.Store.SetSetting(cacheSetting, string(b)); err != nil {
			c.cfg.Logf("update check: saving the answer: %v", err)
		}
	}
	st := c.Status()
	if isNew && st.Available {
		c.cfg.Logf("update check: prq %s is available (running %s): %s", st.Latest, st.Current, st.URL)
	}
	return st
}

// fetch asks for the latest release. A 304 (nothing changed since the
// ETag) returns the last answer again.
func (c *Checker) fetch(ctx context.Context) (cache, error) {
	c.mu.Lock()
	last := c.last
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		return cache{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "prq/"+c.cfg.Current)
	if last.ETag != "" && last.Version != "" {
		req.Header.Set("If-None-Match", last.ETag)
	}
	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return cache{}, errors.New("GitHub could not be reached")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		if last.Version == "" {
			return cache{}, errors.New("GitHub answered 304 with nothing cached")
		}
		return last, nil
	case http.StatusOK:
	default:
		return cache{}, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}

	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return cache{}, fmt.Errorf("reading the answer: %v", err)
	}
	if !validRelease(rel.TagName, rel.HTMLURL) {
		return cache{}, fmt.Errorf("the latest release (%q, %q) is not a prq version with a release page", rel.TagName, rel.HTMLURL)
	}
	return cache{Version: rel.TagName, URL: rel.HTMLURL, ETag: resp.Header.Get("ETag")}, nil
}

// validRelease accepts a release tag that is a plain version (v1.2.3, no
// pre-release or build suffix) and a release page on prq's GitHub, so the
// dashboard never links anywhere else.
func validRelease(tag, url string) bool {
	return semver.IsValid(tag) && semver.Canonical(tag) == tag && semver.Prerelease(tag) == "" &&
		strings.HasPrefix(url, releasePrefix) && !strings.ContainsAny(url, " \"'<>\\")
}
