package tools

import (
	"context"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskListInput is the argument schema for task_list. Status is optional
// (omitempty → not required); empty means "all tasks".
type taskListInput struct {
	Status string `json:"status,omitempty" jsonschema:"optional filter: only tasks with this status (pending|in_progress|completed|abandoned); omit for all"`
}

// taskList returns all tasks, optionally filtered by status.
func (h *handlers) taskList(ctx context.Context, _ *mcp.CallToolRequest, in taskListInput) (*mcp.CallToolResult, any, error) {
	status := strings.TrimSpace(in.Status)
	if status != "" && !store.IsValidStatus(status) {
		return reply.Emit(reply.Fail(
			"invalid-argument",
			"use one of: "+strings.Join(store.ValidStatuses, ", ")+" (or omit for all)",
			"unknown status: "+status,
		))
	}

	tasks, err := h.store.ListTasks(ctx, status)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	// Project each task to a compact summary for the list view; include lane
	// info + a watch command for any task that has an open lane. One dashboard
	// check covers the whole list — not one probe per row.
	dashBase := h.dashBase()
	items := make([]reply.Envelope, 0, len(tasks))
	for _, t := range tasks {
		item := reply.Envelope{
			"task_id": t.ID,
			"subject": t.Subject,
			"name":    t.DisplayName(),
			"status":  t.Status,
			"stage":   t.Stage,
		}
		if t.WorktreePath != "" {
			item["branch"] = t.Branch
			item["worktree_path"] = t.WorktreePath
			item["watch_command"] = watchCommand(t.WorktreePath)
			if u := laneURL(dashBase, t.ID); u != "" {
				item["dashboard_url"] = u
			}
		}
		items = append(items, item)
	}

	next := "read one with task_read, or change one with task_update"
	if len(tasks) == 0 {
		next = "no tasks yet — create one with task_create"
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"tasks": items,
		"count": len(tasks),
	}))
}
