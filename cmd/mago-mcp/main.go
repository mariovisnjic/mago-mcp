// Command mago-mcp is a minimal Model Context Protocol server: a SQLite-backed
// task store spoken over stdio. Everything lives in internal/ packages; this
// file just wires them together and runs.
package main

import (
	"context"
	"errors"
	"log"
	"os"

	"github.com/mariovisnjic/mago-mcp/internal/dashboard"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/mariovisnjic/mago-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	// Open (or create) the store. MAGO_DB overrides the path; empty means the
	// default ~/.mago-mcp/store.db. Migrations self-apply here.
	st, err := store.Open(os.Getenv("MAGO_DB"))
	switch {
	// Name the variable. The value came from the environment, so an operator who
	// only reads "database path is not a filesystem path" has no way to know
	// WHICH setting to go and fix.
	case errors.Is(err, store.ErrBadDBPath):
		log.Fatalf("mago-mcp: MAGO_DB is not a usable database path: %v", err)
	case errors.Is(err, store.ErrStoreVersionAhead):
		log.Fatalf("mago-mcp: %v", err)
	case err != nil:
		log.Fatalf("mago-mcp: open store: %v", err)
	}
	defer st.Close()

	// Serve the dashboard from this process, so it's up whenever mago is —
	// nothing separate to launch. MAGO_DASH_ADDR overrides the loopback
	// default. If another mago instance already holds the port, its dashboard
	// is reused; if the dashboard is unavailable for any other reason that's
	// not fatal — the lane tools just omit their dashboard_url field.
	dashAddr := os.Getenv("MAGO_DASH_ADDR")
	if dashAddr == "" {
		dashAddr = "127.0.0.1:8787"
	}
	dash := dashboard.NewEnsurer(st, dashAddr)
	dashURL, startedDash, err := dash.Ensure()
	switch {
	case err != nil:
		log.Printf("mago-mcp: dashboard unavailable: %v", err)
	case startedDash:
		log.Printf("mago-mcp: dashboard serving at %s", dashURL)
	default:
		log.Printf("mago-mcp: reusing dashboard at %s", dashURL)
	}

	// Run over stdio: Claude Code launches this binary and exchanges
	// newline-delimited JSON-RPC over stdin/stdout. Blocks until the client
	// disconnects (EOF on stdin) or the context is cancelled. A disconnect is a
	// normal shutdown, so log it but don't exit non-zero.
	if err := tools.NewServer(st, dash).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("mago-mcp: %v", err)
	}
}
