// Command fakegithub runs the fake GitHub from internal/fakegithub as its own
// process, for the browser tests (scripts/browser.sh). It listens on
// 127.0.0.1 only and prints url=... once it is ready. Never point a real
// prq at it: it is for tests.
//
//	go run ./internal/fakegithub/cmd/fakegithub -token TOKEN [-viewer me]
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/thakreyn/prq/internal/fakegithub"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	token := flag.String("token", "", "the only token the fake accepts (required)")
	viewer := flag.String("viewer", "me", "login of the token's user")
	flag.Parse()
	if *token == "" {
		log.Fatal("fakegithub: -token is required")
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Handler: fakegithub.New(*token, *viewer), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	fmt.Printf("url=http://%s\n", ln.Addr())
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
