package ghsync

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// syncError is a failure sorted into one of the status codes. detail is
// for the log and sync_runs.error; it never holds the token or headers.
type syncError struct {
	code    string
	detail  string
	fixURL  string    // sso_required: the authorization link from GitHub
	retryAt time.Time // rate_limited: when GitHub says to come back
}

func (e *syncError) Error() string {
	if e.detail == "" {
		return e.code
	}
	return e.code + ": " + e.detail
}

// asSyncError sorts any error into a *syncError. Anything unknown is a
// network-level failure: prq could not get an answer from GitHub.
func asSyncError(err error) *syncError {
	var se *syncError
	if errors.As(err, &se) {
		return se
	}
	return &syncError{code: CodeOffline, detail: err.Error()}
}

// ssoDocsURL explains SSO authorization when GitHub sends no direct link,
// as it does for GraphQL ("partial-results; organizations=...").
const ssoDocsURL = "https://docs.github.com/en/enterprise-cloud@latest/authentication/authenticating-with-saml-single-sign-on/authorizing-a-personal-access-token-for-use-with-saml-single-sign-on"

// classifyHTTP sorts a non-200 GitHub response.
func classifyHTTP(resp *http.Response, now time.Time) *syncError {
	h := resp.Header
	code := resp.StatusCode
	switch {
	case code == http.StatusUnauthorized:
		return &syncError{code: CodeTokenInvalid, detail: "GitHub returned 401"}
	case code == http.StatusForbidden || code == http.StatusTooManyRequests:
		if h.Get("X-RateLimit-Remaining") == "0" || h.Get("Retry-After") != "" || code == http.StatusTooManyRequests {
			return &syncError{code: CodeRateLimited, detail: fmt.Sprintf("GitHub returned %d", code), retryAt: retryAt(h, now)}
		}
		if sso := h.Get("X-GitHub-SSO"); sso != "" {
			return &syncError{code: CodeSSORequired, detail: "organization requires SSO authorization", fixURL: ssoURL(sso)}
		}
		return &syncError{code: CodeNoAccess, detail: "GitHub returned 403"}
	case code == http.StatusNotFound:
		return &syncError{code: CodeNoAccess, detail: "GitHub returned 404"}
	default:
		return &syncError{code: CodeOffline, detail: fmt.Sprintf("GitHub returned %d", code)}
	}
}

// retryAt reads when to try again from Retry-After (seconds) or
// X-RateLimit-Reset (Unix time). Zero means GitHub did not say.
func retryAt(h http.Header, now time.Time) time.Time {
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s >= 0 {
		return now.Add(time.Duration(s) * time.Second)
	}
	if s, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil && s > 0 {
		if t := time.Unix(s, 0); t.After(now) {
			return t
		}
	}
	return time.Time{}
}

// ssoURL pulls the authorization link out of an X-GitHub-SSO header such as
// "required; url=https://github.com/orgs/acme/sso?authorization_request=...".
// It only accepts https links on github.com, since the dashboard shows the
// link as something to click.
func ssoURL(header string) string {
	for _, part := range strings.Split(header, ";") {
		v, ok := strings.CutPrefix(strings.TrimSpace(part), "url=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "https" && u.Host == "github.com" {
			return u.String()
		}
	}
	return ssoDocsURL
}

// gqlError is one entry of a GraphQL "errors" array.
type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// classifyGraphQL sorts the errors of a 200 GraphQL response, which can
// come with partial data: a PR in an SSO-protected org is null while the
// rest still syncs. The worst error wins.
func classifyGraphQL(errs []gqlError, h http.Header, now time.Time) *syncError {
	if len(errs) == 0 {
		return nil
	}
	var worst *syncError
	rank := map[string]int{CodeRateLimited: 4, CodeSSORequired: 3, CodeNoAccess: 2, CodeOffline: 1}
	for _, e := range errs {
		var se *syncError
		switch {
		case e.Type == "RATE_LIMITED":
			se = &syncError{code: CodeRateLimited, detail: "GraphQL rate limit", retryAt: retryAt(h, now)}
		case strings.Contains(e.Message, "SAML") || (e.Type == "FORBIDDEN" && h.Get("X-GitHub-SSO") != ""):
			se = &syncError{code: CodeSSORequired, detail: "organization requires SSO authorization", fixURL: ssoURL(h.Get("X-GitHub-SSO"))}
		case e.Type == "FORBIDDEN" || e.Type == "NOT_FOUND":
			se = &syncError{code: CodeNoAccess, detail: "GitHub: " + e.Message}
		default:
			se = &syncError{code: CodeOffline, detail: "GitHub: " + e.Message}
		}
		if worst == nil || rank[se.code] > rank[worst.code] {
			worst = se
		}
	}
	return worst
}

// perPR reports whether a GraphQL error is about one tracked PR that
// GitHub cannot find: a node ID or owner/name/number lookup in a deleted
// repo, or a mistyped number. That is the PR's problem, not the token's,
// so it must not pin the whole status to no_access.
func perPR(e gqlError) bool {
	if e.Type != "NOT_FOUND" || len(e.Path) == 0 {
		return false
	}
	top, _ := e.Path[0].(string)
	return top == "nodes" || isLookupAlias(top)
}

// isLookupAlias matches the l0, l1, ... aliases request.build gives lookups.
func isLookupAlias(s string) bool {
	if len(s) < 2 || s[0] != 'l' {
		return false
	}
	for _, c := range s[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
