// Command mago-mcp is a minimal Model Context Protocol server.
// Step 1: a single `ping` tool spoken over stdio.
package main

import (
	"context"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	// Run over stdio: Claude Code launches this binary and exchanges
	// newline-delimited JSON-RPC over stdin/stdout. Blocks until the client
	// disconnects (EOF on stdin) or the context is cancelled. A disconnect is a
	// normal shutdown, so log it but don't exit non-zero.
	if err := newServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("mago-mcp: %v", err)
	}
}

// newServer builds the MCP server with every tool registered. It's separated
// from main so tests can drive it over an in-memory transport without stdio.
func newServer() *mcp.Server {
	// The server identifies itself to the client during the MCP handshake.
	// Name + version are all a barebones server needs.
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "mago-mcp",
		Version: "0.1.0",
	}, nil)

	// Register one tool. AddTool is generic over the handler's input/output
	// types; here both are `any`, which the SDK reads as "no arguments, no
	// structured result" — ping just returns text.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "ping",
		Description: `Health check. Returns "pong" to confirm the server is alive.`,
	}, ping)

	return server
}

// ping is the tool handler. Its shape is fixed by the SDK's ToolHandlerFor:
// (context, request, typed input) -> (result, typed output, error).
// With input type `any` there are no arguments to read, so we ignore all three
// parameters and return an unstructured text result.
func ping(_ context.Context, _ *mcp.CallToolRequest, _ any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "pong"},
		},
	}, nil, nil
}
