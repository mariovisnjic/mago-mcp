package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskUpdateInput is the argument schema for task_update. Subject and Status are
// *pointers* so we can tell "field omitted" (nil) from "field set to empty" —
// omitting a field leaves it unchanged.
type taskUpdateInput struct {
	TaskID  int64   `json:"task_id" jsonschema:"id of the task to update"`
	Subject *string `json:"subject,omitempty" jsonschema:"new subject (omit to leave unchanged)"`
	Status  *string `json:"status,omitempty" jsonschema:"new status: pending|in_progress|completed|abandoned (omit to leave unchanged)"`
}

// taskUpdate changes a task's subject and/or status.
func (h *handlers) taskUpdate(ctx context.Context, _ *mcp.CallToolRequest, in taskUpdateInput) (*mcp.CallToolResult, any, error) {
	if in.Subject == nil && in.Status == nil {
		return reply.Emit(reply.Fail("invalid-argument", "provide subject and/or status to change", "nothing to update"))
	}

	// Validate + normalize the provided fields before touching the DB.
	var subject *string
	if in.Subject != nil {
		s := strings.TrimSpace(*in.Subject)
		if s == "" {
			return reply.Emit(reply.Fail("invalid-argument", "subject must be non-empty", "subject is empty"))
		}
		subject = &s
	}
	if in.Status != nil && !store.IsValidStatus(*in.Status) {
		return reply.Emit(reply.Fail(
			"invalid-argument",
			"use one of: "+strings.Join(store.ValidStatuses, ", "),
			"unknown status: "+*in.Status,
		))
	}

	// The TDD gate, pre-checked here for a friendly refusal (the CHECK
	// constraint in the DB is the backstop): completion requires green.
	if in.Status != nil && *in.Status == "completed" {
		task, err := h.store.GetTask(ctx, in.TaskID)
		if errors.Is(err, store.ErrNotFound) {
			return reply.Emit(reply.NotFound(in.TaskID))
		}
		if err != nil {
			return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
		}
		if task.Stage != "green" {
			return reply.Emit(reply.Fail(
				"tdd-gate",
				"TDD order first: task_advance to 'red' with failing test output, then to 'green' with passing output, then complete",
				fmt.Sprintf("task %d is at stage %q — completion requires green", in.TaskID, task.Stage),
			))
		}
	}

	task, err := h.store.UpdateTask(ctx, in.TaskID, subject, in.Status)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	return reply.Emit(reply.OK("updated", reply.Envelope{
		"task_id":    task.ID,
		"subject":    task.Subject,
		"status":     task.Status,
		"stage":      task.Stage,
		"created_at": task.CreatedAt,
		"updated_at": task.UpdatedAt,
	}))
}
