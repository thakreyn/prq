// Command prq serves a local PR review queue: a JSON API and a dashboard
// backed by SQLite.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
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
	"github.com/thakreyn/prq/internal/store"
	"github.com/thakreyn/prq/web"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7777", "listen address")
	dbPath := flag.String("db", "~/.prq/prq.db", "SQLite database file")
	name := flag.String("name", "", "name for the dashboard greeting (default $PRQ_NAME)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	ver := version()
	if *showVersion {
		fmt.Println("prq", ver)
		return
	}

	path := *dbPath
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal(err)
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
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
	greeting, err := store.CleanName(greetingName(*name, os.Getenv("PRQ_NAME")))
	if err != nil {
		log.Printf("ignoring -name / PRQ_NAME: %v", err)
		greeting = ""
	}

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: *addr, Handler: api.Handler(st, static, docs.API, greeting, ver, nil), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	log.Printf("prq %s listening on http://%s (db %s)", ver, *addr, path)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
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
