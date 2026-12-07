package ghsync

import (
	"fmt"
	"time"

	"github.com/thakreyn/prq/internal/store"
)

// Status reports the current state. It reads only memory, so the
// dashboard's 10-second refresh costs nothing, and it is safe to call
// from any goroutine.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := Status{Enabled: e.enabled}
	if e.last != nil {
		at := e.last.at.UTC().Format(store.TimeFormat)
		st.LastRun = &at
		st.Added, st.Tracked = e.last.added, e.last.tracked
	}
	if !e.enabled {
		st.Code, st.State, st.Message = CodeDisabled, stateOf(CodeDisabled), "Sync with GitHub is off."
		return st
	}
	now := e.now()
	next := e.next
	if next.IsZero() {
		next = now
	}
	n := next.UTC().Format(store.TimeFormat)
	st.NextRun = &n
	if e.last == nil {
		st.Code, st.State, st.Message = CodeOK, stateOf(CodeOK), "Waiting for the first sync with GitHub."
		return st
	}
	st.Code, st.Message, st.Fix = describe(e.last.err, now, next, e.cfg.Token != "")
	st.State = stateOf(st.Code)
	if e.last.capped && st.Code == CodeOK {
		st.Message = fmt.Sprintf("Up to date with GitHub, but only the oldest %d review requests were read.", maxSearchPages*searchPageSize)
	}
	return st
}

// stateOf is the icon colour for a code.
func stateOf(code string) string {
	switch code {
	case CodeOK:
		return "ok"
	case CodeDisabled, CodeNoToken, CodeGHMissing:
		return "off"
	case CodeTokenInvalid:
		return "error"
	}
	return "warn"
}

// describe turns a run's error into the code, one-sentence message and
// fix the dashboard shows. next is when the next run is due.
// envToken is true when the token comes from PRQ_GITHUB_TOKEN, where gh
// commands would not help.
func describe(se *syncError, now, next time.Time, envToken bool) (string, string, *Fix) {
	retryIn := next.Sub(now)
	if se == nil {
		return CodeOK, "Up to date with GitHub.", nil
	}
	switch se.code {
	case CodeNoToken:
		return se.code, "prq couldn't find a GitHub token; log in with the GitHub CLI, then Retry.", &Fix{Command: "gh auth login"}
	case CodeGHMissing:
		return se.code, "GitHub CLI (gh) not found; under launchd this is often PATH, since /opt/homebrew/bin is not on it.", &Fix{Command: "brew install gh"}
	case CodeTokenInvalid:
		if envToken {
			return se.code, "The token in PRQ_GITHUB_TOKEN has expired or been revoked.", nil
		}
		return se.code, "The GitHub token has expired or been revoked.", &Fix{Command: "gh auth refresh"}
	case CodeSSORequired:
		return se.code, "An organization needs SSO approval for this token; other organizations still sync.", &Fix{URL: orDefault(se.fixURL, ssoDocsURL)}
	case CodeNoAccess:
		if envToken {
			return se.code, "The token in PRQ_GITHUB_TOKEN can't read some pull requests; give it read access to pull requests.", nil
		}
		return se.code, "The token can't read some pull requests, likely in private repos.", &Fix{Command: "gh auth refresh -s repo"}
	case CodeRateLimited:
		return se.code, "GitHub's rate limit is used up; sync is paused until " + next.Local().Format("15:04") + " (" + roundDur(retryIn) + ").", nil
	case CodeOffline:
		return se.code, "Can't reach GitHub; retrying in " + roundDur(retryIn) + ".", nil
	}
	return se.code, se.Error(), nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// roundDur prints a wait as "40s", "4m" or "1h5m".
func roundDur(d time.Duration) string {
	switch {
	case d < time.Second:
		return "a moment"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int((d + 30*time.Second).Minutes()))
	}
	d = d.Round(time.Minute)
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}
