package tools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ping is the health check. Input type `any` means no arguments; it returns a
// plain text result rather than an envelope (there's no state to report).
func (h *handlers) ping(_ context.Context, _ *mcp.CallToolRequest, _ any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: "pong"}},
	}, nil, nil
}
