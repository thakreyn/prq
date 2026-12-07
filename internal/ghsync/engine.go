package ghsync

import (
	"context"
	"errors"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

const (
	defaultInterval = 2 * time.Minute
	maxBackoff      = 30 * time.Minute
	httpTimeout     = 30 * time.Second
)

// Config sets up an Engine. Only Store is required.
type Config struct {
	Store     Store
	TokenCmd  []string      // default gh auth token
	Token     string        // PRQ_GITHUB_TOKEN; wins over TokenCmd when set
	Interval  time.Duration // default 2m
	GitHubURL string        // default https://api.github.com; tests point it at httptest
	DefaultOn bool          // used when the github_sync setting is empty
	Logf      func(string, ...any)
	Now       func() time.Time
}

func (c Config) withDefaults() Config {
	if c.TokenCmd == nil {
		c.TokenCmd = []string{"gh", "auth", "token"}
	}
	if c.Interval <= 0 {
		c.Interval = defaultInterval
	}
	if c.GitHubURL == "" {
		c.GitHubURL = "https://api.github.com"
	}
	if c.Logf == nil {
		c.Logf = log.Printf
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// enabledFrom reads the saved on/off choice, falling back to DefaultOn.
func enabledFrom(cfg Config) bool {
	if cfg.Store == nil {
		return cfg.DefaultOn
	}
	v, err := cfg.Store.Setting(settingKey)
	if err != nil {
		cfg.Logf("github sync: reading setting: %v", err)
		return cfg.DefaultOn
	}
	switch v {
	case "on":
		return true
	case "off":
		return false
	}
	return cfg.DefaultOn
}

// Engine is the sync engine. It implements Syncer.
type Engine struct {
	cfg    Config
	http   *http.Client
	runSem chan struct{} // one run at a time, from the loop or RunNow
	wake   chan struct{} // tells the loop to re-read enabled and next

	mu        sync.Mutex
	enabled   bool
	token     string // cached; "" means read it on the next run
	last      *outcome
	next      time.Time // zero: run as soon as the loop sees it
	notBefore time.Time // GitHub's rate-limit reset or Retry-After; nothing runs earlier
	failures  int
	cancelRun context.CancelFunc
	missing   map[int64]bool // tracked PRs GitHub can't find; skipped until RunNow
}

var _ Syncer = (*Engine)(nil)

// outcome is the result of the last run, as Status reports it.
type outcome struct {
	err     *syncError // nil when the run succeeded
	capped  bool       // only the first maxSearchPages of requests were read
	at      time.Time
	added   int
	tracked int
}

// New makes an Engine. It reads the saved on/off choice and the last
// recorded run, so the dashboard has a status before the first tick.
func New(cfg Config) *Engine {
	cfg = cfg.withDefaults()
	e := &Engine{
		cfg:     cfg,
		http:    &http.Client{Timeout: httpTimeout},
		runSem:  make(chan struct{}, 1),
		wake:    make(chan struct{}, 1),
		enabled: enabledFrom(cfg),
		missing: map[int64]bool{},
	}
	if run, err := cfg.Store.LastSyncRun(); err == nil && run != nil {
		if at, err := time.Parse(time.RFC3339, run.FinishedAt); err == nil {
			o := &outcome{at: at, added: run.Added}
			if run.Code != CodeOK && run.Code != "" {
				o.err = &syncError{code: run.Code, detail: run.Error}
			}
			e.last = o
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		cfg.Logf("github sync: reading last run: %v", err)
	}
	return e
}

func (e *Engine) now() time.Time { return e.cfg.Now().UTC() }

// Start runs the sync loop until ctx is done. While sync is off it waits
// for SetEnabled.
func (e *Engine) Start(ctx context.Context) {
	for {
		e.mu.Lock()
		enabled, next := e.enabled, e.next
		e.mu.Unlock()
		var timer *time.Timer
		var fire <-chan time.Time
		if enabled {
			timer = time.NewTimer(max(next.Sub(e.now()), 0))
			fire = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-e.wake:
			if timer != nil {
				timer.Stop()
			}
		case <-fire:
			e.run(ctx, false)
		}
	}
}

func (e *Engine) poke() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// RunNow re-reads the token, syncs once and returns the new status. It
// also asks again about PRs GitHub could not find. While sync is off, or
// GitHub has said to wait (rate limit), it only returns the status.
func (e *Engine) RunNow(ctx context.Context) Status {
	e.run(ctx, true)
	return e.Status()
}

// noteMissing remembers tracked PRs GitHub could not find, so later ticks
// stop asking, and logs each once.
func (e *Engine) noteMissing(ids []int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		if id != 0 && !e.missing[id] {
			e.missing[id] = true
			e.cfg.Logf("github sync: GitHub can't find PR %d (deleted repo or wrong number?); skipping it until Retry", id)
		}
	}
}

// SetEnabled saves the choice, then wakes the loop: on runs a sync right
// away, off stops a run in progress and pauses ticks.
func (e *Engine) SetEnabled(on bool) error {
	v := "off"
	if on {
		v = "on"
	}
	if err := e.cfg.Store.SetSetting(settingKey, v); err != nil {
		return err
	}
	e.mu.Lock()
	if on == e.enabled {
		// Already there: toggling must not skip a backoff or a rate limit.
		e.mu.Unlock()
		return nil
	}
	e.enabled = on
	e.failures = 0
	e.next = e.notBefore // zero, or GitHub's reset time
	if !on && e.cancelRun != nil {
		e.cancelRun()
	}
	e.mu.Unlock()
	e.poke()
	return nil
}

// run syncs once and records the result. A run stopped by ctx or by
// SetEnabled(false) records nothing.
func (e *Engine) run(ctx context.Context, rereadToken bool) {
	select {
	case e.runSem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-e.runSem }()

	e.mu.Lock()
	now := e.now()
	// A loop tick that fires while RunNow holds the run finds next moved
	// on by that run, and waits for it rather than syncing back to back.
	if !e.enabled || now.Before(e.notBefore) || (!rereadToken && now.Before(e.next)) {
		e.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancelRun = cancel
	if rereadToken {
		e.token = ""
		clear(e.missing)
	}
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		e.cancelRun = nil
		e.mu.Unlock()
	}()

	started := e.now()
	res := e.syncOnce(runCtx)
	if runCtx.Err() != nil {
		return
	}
	finished := e.now()
	if res.err != nil {
		res.err.detail = e.scrub(res.err.detail, res.token)
	}

	rec := SyncRun{
		StartedAt:     started.Format(store.TimeFormat),
		FinishedAt:    finished.Format(store.TimeFormat),
		Code:          CodeOK,
		Added:         res.added,
		RateRemaining: res.rateRemaining,
	}
	if res.err != nil {
		rec.Code, rec.Error = res.err.code, res.err.detail
	}
	if err := e.cfg.Store.RecordSyncRun(rec); err != nil {
		e.cfg.Logf("github sync: recording run: %v", err)
	}

	e.mu.Lock()
	prev := e.last
	e.last = &outcome{err: res.err, capped: res.capped, at: finished, added: res.added, tracked: res.tracked}
	e.next = e.schedule(res.err, finished)
	if res.err != nil && res.err.code == CodeRateLimited {
		e.notBefore = e.next
	}
	e.mu.Unlock()
	e.poke()

	if res.err != nil && (prev == nil || prev.err == nil || prev.err.code != res.err.code) {
		e.cfg.Logf("github sync: %s", res.err.Error())
	} else if res.err == nil && prev != nil && prev.err != nil {
		e.cfg.Logf("github sync: ok again")
	}
	if res.capped && (prev == nil || !prev.capped) {
		e.cfg.Logf("github sync: more than %d review requests; only the oldest %d were read", maxSearchPages*searchPageSize, maxSearchPages*searchPageSize)
	}
	if res.added > 0 || res.moved > 0 {
		e.cfg.Logf("github sync: added %d, moved %d", res.added, res.moved)
	}
}

// schedule picks the next run: the interval plus up to 10% jitter after a
// run that synced, or an exponential backoff (interval, 2x, 4x ... up to
// 30m) after one that failed, never earlier than GitHub's retry time.
// Called with e.mu held.
func (e *Engine) schedule(se *syncError, now time.Time) time.Time {
	interval := e.cfg.Interval
	if se == nil || se.code == CodeSSORequired || se.code == CodeNoAccess {
		// Partial results: the rest still synced, so keep the normal pace.
		e.failures = 0
		return now.Add(interval + jitter(interval))
	}
	e.failures++
	at := now.Add(backoff(interval, e.failures))
	if se.code == CodeRateLimited && se.retryAt.After(at) {
		at = se.retryAt
	}
	return at
}

func jitter(d time.Duration) time.Duration {
	if d < 10 {
		return 0
	}
	return rand.N(d / 10)
}

// backoff is interval * 2^(failures-1), capped at 30m (or at the interval
// when that is longer).
func backoff(interval time.Duration, failures int) time.Duration {
	limit := max(maxBackoff, interval)
	d := interval
	for i := 1; i < failures && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// scrub removes the token from text bound for logs and the database. The
// code never puts it there; this is a second line of defence.
func (e *Engine) scrub(s, used string) string {
	e.mu.Lock()
	tok := e.token
	e.mu.Unlock()
	for _, t := range []string{used, tok, e.cfg.Token} {
		s = scrubToken(s, t)
	}
	return s
}

func scrubToken(s, token string) string {
	if t := strings.TrimSpace(token); t != "" {
		s = strings.ReplaceAll(s, t, "[redacted]")
	}
	return s
}
