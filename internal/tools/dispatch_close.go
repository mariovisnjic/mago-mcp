package tools

import (
	"context"
	"errors"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dispatchCloseInput is the argument schema for dispatch_close.
type dispatchCloseInput struct {
	DispatchID int64 `json:"dispatch_id" jsonschema:"the id returned by dispatch_open"`
}

// dispatchClose stamps a dispatch ended so the dashboard's 'agent running' chip
// clears. The lead calls it on the completion wake-up. Closing an unknown or
// already-closed dispatch is a not-found — the id keys a dispatch, not a task,
// so this uses reply.Fail("not-found", ...) rather than reply.NotFound (which
// phrases the detail as a task id).
func (h *handlers) dispatchClose(ctx context.Context, _ *mcp.CallToolRequest, in dispatchCloseInput) (*mcp.CallToolResult, any, error) {
	err := h.store.CloseDispatch(ctx, in.DispatchID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.Fail("not-found", "no open dispatch with that id — it may already be closed", "no open dispatch with the given id"))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	return reply.Emit(reply.OK("dispatch closed", reply.Envelope{
		"dispatch_id": in.DispatchID,
	}))
}
