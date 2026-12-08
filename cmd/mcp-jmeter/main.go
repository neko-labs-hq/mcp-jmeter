// mcp-jmeter is an MCP server for JMeter running over stdio.
//
// stdout carries only the MCP protocol; all logs go to stderr.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/mark3labs/mcp-go/server"

	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// Version metadata injected at build time:
//
//	go build -ldflags "-X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD)"
//
// Manual builds without flags default to "dev".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-version" || os.Args[1] == "version") {
		fmt.Printf("mcp-jmeter %s (commit %s, built %s)\n", version, commit, date)
		return
	}
	log.SetOutput(os.Stderr)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("mcp-jmeter %s (commit %s, built %s)", version, commit, date)

	s := server.NewMCPServer(
		"jmeter",
		version,
		server.WithToolCapabilities(false),
		server.WithInstructions(jmserver.Instructions),
	)
	jmserver.RegisterAll(s)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Client disconnect = stdin EOF. mcp-go defaults to draining in-flight
	// tool calls on EOF (run_test can take tens of minutes). Wrapping stdin
	// cancels the Listen ctx on EOF, which cancels every in-flight tool call
	// ctx so the runner kills the process tree and the server exits in bounded
	// time. Jobs already submitted to a coordinator have an independent async
	// lifecycle and are unaffected.
	stdioCtx, stopStdio := context.WithCancel(context.Background())
	defer stopStdio()
	stdin := &eofCancelReader{r: os.Stdin, cancel: stopStdio}

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.NewStdioServer(s).Listen(stdioCtx, stdin, os.Stdout)
	}()

	select {
	case <-ctx.Done():
		log.Println("mcp-jmeter: nhận tín hiệu dừng, thoát")
	case err := <-errCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "mcp-jmeter: lỗi server: %v\n", err)
			os.Exit(1)
		}
	}
}

// eofCancelReader wraps stdin and cancels the stdio server context on the
// first Read that returns io.EOF. Fires once; EOF is terminal.
type eofCancelReader struct {
	r      io.Reader
	cancel context.CancelFunc
	once   sync.Once
}

func (e *eofCancelReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.once.Do(e.cancel)
	}
	return n, err
}
