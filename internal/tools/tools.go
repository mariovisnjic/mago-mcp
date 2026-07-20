// Package tools is the MCP adapter layer: each tool parses its typed input,
// calls the store, and returns a reply envelope. Every tool lives in its own
// file; NewServer below is the one place they are registered.
package tools

import (
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// handlers carries the dependencies every tool method needs (just the store,
// for now). Tool methods hang off this type, one per file.
type handlers struct {
	store *store.Store
}

// NewServer builds the MCP server with every tool registered. main and the
// tests both call this, so they exercise the exact same wiring.
//
// To add a tool: create a new file with its method on *handlers, then add one
// AddTool line here.
func NewServer(st *store.Store) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "mago-mcp",
		Version: "0.2.0",
	}, nil)

	h := &handlers{store: st}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "ping",
		Description: `Health check. Returns "pong" to confirm the server is alive.`,
	}, h.ping)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_create",
		Description: "Create a new task (status 'pending'). Returns the new task_id in an {ok, next, issues} envelope.",
	}, h.taskCreate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_read",
		Description: "Read one task by id. Returns its fields, or a not-found envelope if no such task.",
	}, h.taskRead)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_list",
		Description: "List all tasks (id, subject, status), optionally filtered by status.",
	}, h.taskList)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_update",
		Description: "Update a task's subject and/or status by id. Omitted fields are left unchanged.",
	}, h.taskUpdate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_start",
		Description: "Open a lane for a task: compose a branch + worktree path, flip it to in_progress, and return the git 'worktree add' command plus a watch command to run. The server never runs git.",
	}, h.taskStart)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "lane_watch",
		Description: "Return the worktree, branch, and paste-able watch command for a task that already has an open lane.",
	}, h.laneWatch)

	return server
}
