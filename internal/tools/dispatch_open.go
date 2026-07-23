package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dispatchOpenInput is the argument schema for dispatch_open.
type dispatchOpenInput struct {
	TaskID int64  `json:"task_id" jsonschema:"id of the task the subagent works on"`
	Label  string `json:"label" jsonschema:"a short label for the dispatched subagent — e.g. investigate, tdd-red, green, review:security, review:validity, review:coverage, consolidator"`
}

// dispatchOpen records a running build subagent for a task and returns its id.
// The lead calls it when it spawns a background subagent; the returned id is
// the close key for the completion wake-up. While the row is open the dashboard
// renders it as an 'agent running' chip, so stage-less work (investigate, the
// review seats) is visible independent of the TDD stage.
func (h *handlers) dispatchOpen(ctx context.Context, _ *mcp.CallToolRequest, in dispatchOpenInput) (*mcp.CallToolResult, any, error) {
	label := strings.TrimSpace(in.Label)
	if label == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include a label — it names the running subagent on the dashboard chip", "label is required"))
	}
	if tooLong(label) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the label short — it's a chip caption, not a report", "label exceeds the 64KB limit"))
	}

	id, err := h.store.OpenDispatch(ctx, in.TaskID, label)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "a closed task has no in-flight work — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	next := "agent dispatched — close it with dispatch_close on the completion wake-up so the dashboard chip clears"
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":     in.TaskID,
		"dispatch_id": id,
		"label":       label,
	}))
}
