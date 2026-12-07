package ghsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// tokenTimeout bounds `gh auth token`, which can hang on a keychain prompt.
const tokenTimeout = 10 * time.Second

// readToken returns Config.Token, or the output of TokenCmd. On failure it
// returns a *syncError with code gh_missing (the command could not be
// started) or no_token (it ran but gave no token). Neither the token nor the
// command's output is ever put in the error: gh may echo a hint that
// includes part of the token, and errors end up in logs and sync_runs.
func readToken(ctx context.Context, cfg Config) (string, error) {
	if t := strings.TrimSpace(cfg.Token); t != "" {
		return t, nil
	}
	if len(cfg.TokenCmd) == 0 {
		return "", &syncError{code: CodeNoToken}
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.TokenCmd[0], cfg.TokenCmd[1:]...)
	out, err := cmd.Output()
	if err != nil {
		var execErr *exec.Error
		var pathErr *os.PathError
		if errors.As(err, &execErr) || errors.As(err, &pathErr) {
			// Not found or not executable. Under launchd this is usually
			// PATH: /opt/homebrew/bin is not on it.
			return "", &syncError{code: CodeGHMissing, detail: cfg.TokenCmd[0] + " not found"}
		}
		return "", &syncError{code: CodeNoToken, detail: cfg.TokenCmd[0] + " gave no token"}
	}
	t := strings.TrimSpace(string(out))
	if t == "" || strings.ContainsAny(t, " \t\n") {
		// Empty, or a message rather than a token.
		return "", &syncError{code: CodeNoToken, detail: cfg.TokenCmd[0] + " gave no token"}
	}
	return t, nil
}
