package tools

import (
	"context"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskListInput is the argument schema for task_list. Both fields are optional
// (omitempty → not required): an empty Status means "all tasks", and Lane false
// means the lean row.
type taskListInput struct {
	Status string `json:"status,omitempty" jsonschema:"optional filter: only tasks with this status (pending|in_progress|completed|abandoned); omit for all"`
	Lane   bool   `json:"lane,omitempty" jsonschema:"add each open lane's branch, worktree_path, watch_command and dashboard_url to its row; omit for the lean row (task_id, name, subject, status, stage)"`
}

// taskList returns all tasks, optionally filtered by status.
func (h *handlers) taskList(ctx context.Context, _ *mcp.CallToolRequest, in taskListInput) (*mcp.CallToolResult, any, error) {
	status := strings.TrimSpace(in.Status)
	if status != "" && !store.IsValidStatus(status) {
		return reply.Emit(reply.Fail(
			"invalid-argument",
			"use one of: "+strings.Join(store.ValidStatuses, ", ")+" (or omit for all)",
			"unknown status: "+truncEcho(status),
		))
	}

	tasks, err := h.store.ListTasks(ctx, status)
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	// Project each task to a lean summary row. The lane fields ride along only
	// when asked for: watch_command alone is a ~250-byte shell one-liner that is
	// a pure function of worktree_path (lane.go), so shipping the four of them
	// per row is what pushed the full list past the client's token ceiling.
	// Nothing is capped — every task is always returned, so no task is hidden
	// and there is no cap to declare in `issues`. One dashboard check covers the
	// whole list, and a lean list needs none at all.
	dashBase := ""
	if in.Lane {
		dashBase = h.dashBase()
	}
	items := make([]reply.Envelope, 0, len(tasks))
	for _, t := range tasks {
		item := reply.Envelope{
			"task_id": t.ID,
			"subject": t.Subject,
			"name":    t.DisplayName(),
			"status":  t.Status,
			"stage":   t.Stage,
		}
		// The risk class rides the LEAN row: it is one short word, and which tasks
		// are concurrent or destructive is exactly what a lead scanning the list
		// wants to see. Not behind `lane` — a class is independent of whether a lane
		// was ever opened — and omitted when unset, so an unclassed task's row costs
		// precisely what it cost before this field existed, which is what keeps the
		// budget note above true for the hundred-plus tasks already in the store.
		if t.RiskClass != "" {
			item["risk_class"] = t.RiskClass
		}
		if in.Lane && t.LaneOpen() {
			item["branch"] = t.Branch
			item["worktree_path"] = t.WorktreePath
			item["watch_command"] = watchCommand(t.WorktreePath)
			if u := laneURL(dashBase, t.ID); u != "" {
				item["dashboard_url"] = u
			}
		}
		items = append(items, item)
	}

	next := "read one with task_read (detail=manifest first on a long task), or change one with task_update"
	if len(tasks) == 0 {
		next = "no tasks yet — create one with task_create"
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"tasks": items,
		"count": len(tasks),
	}))
}
