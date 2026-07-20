// Command mago-mcp is a minimal Model Context Protocol server: a SQLite-backed
// task store spoken over stdio. Everything lives in internal/ packages; this
// file just wires them together and runs.
package main

import (
	"context"
	"log"
	"os"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/mariovisnjic/mago-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	// Open (or create) the store. MAGO_DB overrides the path; empty means the
	// default ~/.mago-mcp/store.db. Migrations self-apply here.
	st, err := store.Open(os.Getenv("MAGO_DB"))
	if err != nil {
		log.Fatalf("mago-mcp: open store: %v", err)
	}
	defer st.Close()

	// Run over stdio: Claude Code launches this binary and exchanges
	// newline-delimited JSON-RPC over stdin/stdout. Blocks until the client
	// disconnects (EOF on stdin) or the context is cancelled. A disconnect is a
	// normal shutdown, so log it but don't exit non-zero.
	if err := tools.NewServer(st).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("mago-mcp: %v", err)
	}
}
