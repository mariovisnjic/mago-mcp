package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxLabelBytes caps the dispatch label. It is a chip caption, not a report,
// so it is bounded far tighter than the shared maxTextBytes free-text limit —
// a caption keeps the dashboard chip and the ETag hash input small.
const maxLabelBytes = 200

// maxHandleBytes caps the opaque resume handle. It is a longer token than a
// caption (a session/agent id, a tmux target, a UUID) but still bounded — mago
// only measures its bytes; it never parses it, so any harness's format fits.
const maxHandleBytes = 512

// dispatchOpenInput is the argument schema for dispatch_open.
type dispatchOpenInput struct {
	TaskID int64  `json:"task_id" jsonschema:"id of the task the subagent works on"`
	Label  string `json:"label" jsonschema:"a short label (max 200 bytes) for the dispatched subagent — e.g. investigate, tdd-red, green, review:security, review:validity, review:coverage, review:refuter, consolidator"`
	Handle string `json:"handle,omitempty" jsonschema:"OPTIONAL opaque agent handle (max 512 bytes) to resume this subagent with later — whatever token the lead's harness returns at spawn (a Claude Code Agent id, a tmux target, a UUID). Stored verbatim and never parsed; omit it when the lead cannot resume. Read it back with dispatch_list after a compaction."`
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
	if len(label) > maxLabelBytes {
		return reply.Emit(reply.Fail("invalid-argument", "keep the label short — it's a chip caption, not a report", "label exceeds 200 bytes"))
	}
	// The handle is opaque: measured in bytes, never trimmed or parsed, so a
	// resume token round-trips byte-identical. Empty stays empty here and the
	// store maps it to NULL (a lead that cannot resume).
	if len(in.Handle) > maxHandleBytes {
		return reply.Emit(reply.Fail("invalid-argument", "keep the handle short — it's an opaque resume token, not a report", "handle exceeds 512 bytes"))
	}

	id, err := h.store.OpenDispatch(ctx, in.TaskID, label, in.Handle)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "a closed task has no in-flight work — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrTooManyDispatches):
		return reply.Emit(reply.Fail("too-many-dispatches", "close finished dispatches with dispatch_close — a task shouldn't have this many agents open at once", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "agent dispatched — close it with dispatch_close on the completion wake-up so the dashboard chip clears"
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":     in.TaskID,
		"dispatch_id": id,
		"label":       label,
	}))
}
