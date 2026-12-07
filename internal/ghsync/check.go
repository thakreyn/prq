package ghsync

import (
	"context"
	"fmt"
	"net/http"
)

// Check does one dry run for `prq sync check`: it reads the token, asks
// GitHub who it belongs to and how much rate limit is left, and returns the
// Status that a sync would report. It writes nothing; cfg.Store may be nil,
// and is only read for the on/off setting.
func Check(ctx context.Context, cfg Config) Status {
	cfg = cfg.withDefaults()
	st := Status{Enabled: enabledFrom(cfg)}
	fail := func(err error) Status {
		se := asSyncError(err)
		now := cfg.Now()
		st.Code, st.Message, st.Fix = describe(se, now, now, cfg.Token != "")
		if se.code == CodeRateLimited && !se.retryAt.IsZero() {
			st.Code, st.Message, st.Fix = describe(se, now, se.retryAt, cfg.Token != "")
		}
		if se.code == CodeOffline {
			st.Message = "Can't reach GitHub: " + scrubToken(se.detail, cfg.Token) + "."
		}
		st.State = stateOf(st.Code)
		return st
	}
	token, err := readToken(ctx, cfg)
	if err != nil {
		return fail(err)
	}
	c := &client{http: &http.Client{Timeout: httpTimeout}, url: cfg.GitHubURL, token: token, now: cfg.Now}
	res, err := c.do(ctx, request{viewer: true})
	if err != nil {
		return fail(scrubErr(err, token))
	}
	var v struct {
		Login string `json:"login"`
	}
	var rl struct {
		Remaining int `json:"remaining"`
	}
	if err := res.field("viewer", &v); err != nil {
		return fail(err)
	}
	if err := res.field("rateLimit", &rl); err != nil {
		return fail(err)
	}
	st.Code, st.State = CodeOK, stateOf(CodeOK)
	st.Message = fmt.Sprintf("Signed in to GitHub as %s, with %d of the hourly rate limit left.", v.Login, rl.Remaining)
	if !st.Enabled {
		st.Message += " Sync is off; turn it on from the dashboard."
	}
	return st
}

func scrubErr(err error, token string) error {
	se := asSyncError(err)
	se.detail = scrubToken(se.detail, token)
	return se
}
