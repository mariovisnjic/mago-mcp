// Command dashboard serves a loopback web view of the harness's open lanes and
// their live worktree diffs. It reads the same SQLite store the MCP server uses
// (MAGO_DB, default ~/.mago-mcp/store.db) and refreshes in the browser.
package main

import (
	"errors"
	"flag"
	"log"
	"os"

	"github.com/mariovisnjic/mago-mcp/internal/dashboard"
	"github.com/mariovisnjic/mago-mcp/internal/store"
)

func main() {
	// Loopback-only by default: this exposes local git diffs, so it should not
	// listen on a public interface.
	addr := flag.String("addr", "127.0.0.1:8787", "address to listen on (keep it loopback)")
	flag.Parse()

	st, err := store.Open(os.Getenv("MAGO_DB"))
	switch {
	// Name the variable, for the same reason mago-mcp does: this is the same
	// MAGO_DB, read by a second process that must fail the same way.
	case errors.Is(err, store.ErrBadDBPath):
		log.Fatalf("dashboard: MAGO_DB is not a usable database path: %v", err)
	case errors.Is(err, store.ErrStoreVersionAhead):
		log.Fatalf("dashboard: %v", err)
	case err != nil:
		log.Fatalf("dashboard: open store: %v", err)
	}
	defer st.Close()

	log.Printf("mago dashboard: http://%s", *addr)
	// ListenAndServe refuses a non-loopback addr and claims the port-holder
	// nonce so an embedded mago can safely adopt this standalone.
	if err := dashboard.ListenAndServe(st, *addr); err != nil {
		log.Fatalf("dashboard: %v", err)
	}
}
