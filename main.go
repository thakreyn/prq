// Command prq serves a local PR review queue: a JSON API and a dashboard
// backed by SQLite.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/thakreyn/prq/docs"
	"github.com/thakreyn/prq/internal/api"
	"github.com/thakreyn/prq/internal/ghsync"
	"github.com/thakreyn/prq/internal/store"
	"github.com/thakreyn/prq/internal/syncstore"
	"github.com/thakreyn/prq/internal/update"
	"github.com/thakreyn/prq/web"
)

// options are the command-line flags.
type options struct {
	addr, db, name string
	version        bool
	sync, syncSet  bool // syncSet: -sync was given, so it wins over PRQ_SYNC
	upd, updSet    bool // updSet: -update-check was given, so it wins over PRQ_UPDATE_CHECK
	tokenCmd       string
	syncInterval   time.Duration
	args           []string // what is left: empty, or "sync check"
}

// parseFlags reads flags from args. Flags may come before or after the
// sync check subcommand: prq -db x sync check and prq sync check -db x
// both work.
func parseFlags(args []string, stderr io.Writer) (*options, error) {
	o := &options{}
	fs := flag.NewFlagSet("prq", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.addr, "addr", "127.0.0.1:7777", "listen address")
	fs.StringVar(&o.db, "db", "~/.prq/prq.db", "SQLite database file")
	fs.StringVar(&o.name, "name", "", "name for the dashboard greeting (default $PRQ_NAME)")
	fs.BoolVar(&o.version, "version", false, "print the version and exit")
	fs.BoolVar(&o.sync, "sync", false, "sync with GitHub when nothing is saved from the dashboard (default $PRQ_SYNC, else off)")
	fs.StringVar(&o.tokenCmd, "github-token-cmd", "gh auth token", "command that prints a GitHub token (PRQ_GITHUB_TOKEN wins when set)")
	fs.BoolVar(&o.upd, "update-check", true, "check once a day for a new prq release; false never checks (default $PRQ_UPDATE_CHECK, else on)")
	fs.DurationVar(&o.syncInterval, "sync-interval", 2*time.Minute, "time between syncs with GitHub (at least 30s)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: prq [flags]             serve the queue")
		fmt.Fprintln(stderr, "       prq [flags] sync check  check GitHub sync and print the fix")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	rest := fs.Args()
	if len(rest) >= 2 && rest[0] == "sync" && rest[1] == "check" {
		if err := fs.Parse(rest[2:]); err != nil {
			return nil, err
		}
		if fs.NArg() > 0 {
			return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		rest = []string{"sync", "check"}
	} else if len(rest) > 0 {
		fs.Usage()
		return nil, fmt.Errorf("unknown command %q", strings.Join(rest, " "))
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "sync":
			o.syncSet = true
		case "update-check":
			o.updSet = true
		}
	})
	o.args = rest
	return o, nil
}

func main() {
	o, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "prq:", err)
		os.Exit(2)
	}

	ver := version()
	if o.version {
		fmt.Println("prq", ver)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(o.args) > 0 { // sync check
		code := syncCheck(ctx, o, os.Getenv, os.Stdout)
		stop()
		os.Exit(code)
	}

	path, err := expandHome(o.db)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Fatal(err)
	}

	st, err := store.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	// A bad name is cosmetic: warn and carry on, rather than exit and have
	// launchd restart prq in a loop.
	greeting, err := store.CleanName(greetingName(o.name, os.Getenv("PRQ_NAME")))
	if err != nil {
		log.Printf("ignoring -name / PRQ_NAME: %v", err)
		greeting = ""
	}

	cfg, err := syncConfig(o, os.Getenv, syncstore.New(st), log.Printf)
	if err != nil {
		log.Fatal(err)
	}
	engine := ghsync.New(cfg)
	engineDone := make(chan struct{})
	go func() {
		defer close(engineDone)
		engine.Start(ctx)
	}()

	allowed, err := updateAllowed(o.updSet, o.upd, os.Getenv("PRQ_UPDATE_CHECK"))
	if err != nil {
		log.Print(err)
	}
	checker := update.New(update.Config{
		Current: ver,
		Allowed: allowed,
		Store:   st,
		URL:     os.Getenv("PRQ_UPDATE_URL"),
		Logf:    log.Printf,
	})
	checkerDone := make(chan struct{})
	go func() {
		defer close(checkerDone)
		checker.Start(ctx)
	}()

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: o.addr, Handler: api.Handler(st, static, docs.API, greeting, ver, engine, checker), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	log.Printf("prq %s listening on http://%s (db %s, github sync %s, update check %s)", ver, o.addr, path, onOff(engine.Status().Enabled), onOff(checker.Status().Enabled))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	// The engine and checker stop with ctx; wait so no write races st.Close.
	<-engineDone
	<-checkerDone
	log.Printf("prq stopped")
}

// updateAllowed is whether prq may check for updates: the -update-check
// flag when given, else PRQ_UPDATE_CHECK, else on. Off here means never,
// whatever is saved from the API. A bad PRQ_UPDATE_CHECK leaves it on and
// returns an error to log.
func updateAllowed(flagSet, flagValue bool, env string) (bool, error) {
	if flagSet {
		return flagValue, nil
	}
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "", "on", "true", "1", "yes":
		return true, nil
	case "off", "false", "0", "no":
		return false, nil
	}
	return true, fmt.Errorf("PRQ_UPDATE_CHECK=%q is not on or off; the update check stays on", env)
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// expandHome turns a leading ~ into the home directory.
func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
	}
	return path, nil
}

// greetingName picks the dashboard greeting name: the -name flag, or
// PRQ_NAME when the flag is empty or unset. Surrounding space is dropped.
func greetingName(flagValue, env string) string {
	if n := strings.TrimSpace(flagValue); n != "" {
		return n
	}
	return strings.TrimSpace(env)
}

// version is the module version Go stamped into the binary: the release tag
// (v0.1.0) when built at one, otherwise a pseudo-version, with +dirty for
// uncommitted changes. Builds without git information, such as go run or the
// Docker sandbox, report "dev".
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	return info.Main.Version
}
