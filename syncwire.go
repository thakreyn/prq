package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/thakreyn/prq/internal/ghsync"
)

// minSyncInterval keeps -sync-interval from hammering GitHub.
const minSyncInterval = 30 * time.Second

// syncDefault is whether sync is on when nothing is saved from the
// dashboard: the -sync flag when given, else PRQ_SYNC, else off. A value
// saved from the dashboard wins over both (ghsync reads it).
func syncDefault(flagSet, flagValue bool, env string) (bool, error) {
	if flagSet {
		return flagValue, nil
	}
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "", "off", "false", "0", "no":
		return false, nil
	case "on", "true", "1", "yes":
		return true, nil
	}
	return false, fmt.Errorf("PRQ_SYNC=%q is not on or off; sync stays off", env)
}

// splitCommand splits -github-token-cmd into words. Words are separated by
// spaces; single or double quotes keep spaces inside a word, so a path such
// as "/Users/a b/bin/gh" works. There is no shell: no variables, globs or
// pipes.
func splitCommand(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case unicode.IsSpace(r):
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unclosed %c quote", quote)
	}
	if inWord {
		words = append(words, cur.String())
	}
	if len(words) == 0 {
		return nil, errors.New("empty command")
	}
	return words, nil
}

// syncConfig builds the engine's settings from the flags and environment.
// PRQ_GITHUB_TOKEN is for running in the foreground; PRQ_GITHUB_URL points
// sync at a fake GitHub in tests and is not for real use.
func syncConfig(o *options, getenv func(string) string, st ghsync.Store, logf func(string, ...any)) (ghsync.Config, error) {
	cmd, err := splitCommand(o.tokenCmd)
	if err != nil {
		return ghsync.Config{}, fmt.Errorf("-github-token-cmd: %w", err)
	}
	if o.syncInterval < minSyncInterval {
		return ghsync.Config{}, fmt.Errorf("-sync-interval must be at least %s", minSyncInterval)
	}
	on, err := syncDefault(o.syncSet, o.sync, getenv("PRQ_SYNC"))
	if err != nil {
		logf("%v", err)
	}
	cfg := ghsync.Config{
		Store:     st,
		TokenCmd:  cmd,
		Token:     strings.TrimSpace(getenv("PRQ_GITHUB_TOKEN")),
		Interval:  o.syncInterval,
		DefaultOn: on,
		Logf:      logf,
	}
	if u := strings.TrimSpace(getenv("PRQ_GITHUB_URL")); u != "" {
		pu, err := url.Parse(u)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return ghsync.Config{}, fmt.Errorf("PRQ_GITHUB_URL=%q is not an http(s) URL", u)
		}
		logf("github sync: PRQ_GITHUB_URL is set; talking to %s instead of GitHub (for tests only)", pu.Host)
		cfg.GitHubURL = u
	}
	return cfg, nil
}

// settingsReader reads the saved on/off choice for `prq sync check` from a
// read-only connection, so the check never creates or migrates a database.
// Only Setting is implemented; ghsync.Check reads nothing else.
type settingsReader struct {
	ghsync.Store // nil: any other method panics, which a test would catch
	db           *sql.DB
}

func (r settingsReader) Setting(key string) (string, error) {
	var v string
	err := r.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// openSettings opens path read-only. It returns nil when there is no
// database yet or it can't be read; Check then uses the -sync default.
func openSettings(path string) (*settingsReader, func()) {
	if _, err := os.Stat(path); err != nil {
		return nil, func() {}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, func() {}
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, func() {}
	}
	r := &settingsReader{db: db}
	if _, err := r.Setting("github_sync"); err != nil {
		db.Close()
		return nil, func() {}
	}
	return r, func() { db.Close() }
}

// syncCheck runs `prq sync check`: one read-only request to GitHub with the
// same token lookup as the server. It prints the result and the fix and
// returns the exit code: 0 when sync would work, 1 otherwise.
func syncCheck(ctx context.Context, o *options, getenv func(string) string, stdout io.Writer) int {
	var st ghsync.Store
	path, err := expandHome(o.db)
	if err == nil {
		if r, closeFn := openSettings(path); r != nil {
			defer closeFn()
			st = r
		}
	}
	cfg, err := syncConfig(o, getenv, st, func(f string, a ...any) { fmt.Fprintf(stdout, f+"\n", a...) })
	if err != nil {
		fmt.Fprintln(stdout, "prq sync check:", err)
		return 1
	}
	s := ghsync.Check(ctx, cfg)
	return printCheck(stdout, s)
}

// printCheck writes a Status as `prq sync check` shows it.
func printCheck(w io.Writer, s ghsync.Status) int {
	mark := "ok"
	if s.Code != ghsync.CodeOK {
		mark = "problem"
	}
	fmt.Fprintf(w, "GitHub sync check: %s (%s)\n", mark, s.Code)
	fmt.Fprintln(w, s.Message)
	if s.Fix != nil && s.Fix.Command != "" {
		fmt.Fprintf(w, "Fix: run   %s\n", s.Fix.Command)
		if s.Code == ghsync.CodeGHMissing {
			fmt.Fprintln(w, "     then  make install   (so the launchd plist records where gh is)")
		}
	}
	if s.Fix != nil && s.Fix.URL != "" {
		fmt.Fprintf(w, "Fix: open  %s\n", s.Fix.URL)
	}
	if s.Code == ghsync.CodeOK {
		return 0
	}
	fmt.Fprintln(w, "More help: https://github.com/thakreyn/prq#github-sync")
	return 1
}
