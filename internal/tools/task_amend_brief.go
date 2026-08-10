package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskAmendBriefInput is the argument schema for task_amend_brief.
type taskAmendBriefInput struct {
	TaskID int64  `json:"task_id" jsonschema:"id of the task whose brief to amend"`
	Text   string `json:"text" jsonschema:"the addendum to append to the brief — e.g. a ticket's newly-added acceptance criteria, or AoC part 2 text"`
}

// taskAmendBrief appends an addendum to a task's brief. The original brief
// stays verbatim; the addendum extends it (append-only, allowed at any open
// stage). The reply CONFIRMS the append — the seq it landed at and the composed
// brief's size — instead of echoing the composed brief back to the caller that
// just wrote it: the text is task_read's to return, and echoing it grew every
// amend reply by the whole accumulated brief.
func (h *handlers) taskAmendBrief(ctx context.Context, _ *mcp.CallToolRequest, in taskAmendBriefInput) (*mcp.CallToolResult, any, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the addendum text — an empty amend adds nothing", "text is required"))
	}
	if tooLong(text) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the addendum under 64KB — the added ask, not its attachments", "text exceeds the 64KB limit"))
	}

	seq, err := h.store.AmendBrief(ctx, in.TaskID, text)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't amended — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	composed, err := h.store.ComposedBrief(ctx, in.TaskID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	next := "brief amended — read the composed brief with task_read and pass it to the coverage checker and drift_check"
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":     in.TaskID,
		"seq":         seq,
		"brief_bytes": len(composed),
	}))
}
