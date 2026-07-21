package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// laneWatchInput is the argument schema for lane_watch.
type laneWatchInput struct {
	TaskID int64 `json:"task_id" jsonschema:"id of the task whose lane you want to watch"`
}

// laneWatch returns the watch command (and worktree/branch) for a started task,
// so you can get it again after closing the terminal — without re-opening the lane.
func (h *handlers) laneWatch(ctx context.Context, _ *mcp.CallToolRequest, in laneWatchInput) (*mcp.CallToolResult, any, error) {
	task, err := h.store.GetTask(ctx, in.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	if task.WorktreePath == "" {
		return reply.Emit(reply.Fail("no-lane", "open a lane first with task_start", fmt.Sprintf("task %d has no open lane", in.TaskID)))
	}

	env := reply.Envelope{
		"task_id":       task.ID,
		"name":          task.DisplayName(),
		"branch":        task.Branch,
		"worktree_path": task.WorktreePath,
		"watch_command": watchCommand(task.WorktreePath),
	}
	next := "run watch_command in a spare terminal to track changes live"
	if u := laneURL(h.dashBase(), task.ID); u != "" {
		env["dashboard_url"] = u
		next = "open dashboard_url to watch changes live"
	}
	return reply.Emit(reply.OK(next, env))
}
