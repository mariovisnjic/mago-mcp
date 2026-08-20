package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dispatchCloseInput is the argument schema for dispatch_close.
//
// Tokens and DurationMS are *int64 for the reason task_update's Subject/Status
// are pointers (task_update.go:14-16): only a pointer distinguishes "field
// omitted" from "field set to zero". Every other optional integer on this
// surface (`limit`, `task_id`) gets away with zero-as-absent because zero is
// meaningless there; here it is not — a seat that cost 0 tokens is a
// measurement, and dispatch_list SUMS a reported zero while it COUNTS an
// omission. An explicit JSON null decodes to nil and so reads as "not reported",
// which is the same statement made a different way.
type dispatchCloseInput struct {
	DispatchID int64  `json:"dispatch_id" jsonschema:"the id returned by dispatch_open"`
	Tokens     *int64 `json:"tokens,omitempty" jsonschema:"OPTIONAL total subagent tokens this dispatch cost, as the harness reported it on the completion wake-up. OMITTING it means NOT REPORTED, which is not the same as 0: dispatch_list sums a reported 0 and counts an omission separately. Non-negative; recorded verbatim, never validated further."`
	DurationMS *int64 `json:"duration_ms,omitempty" jsonschema:"OPTIONAL wall-clock milliseconds this dispatch ran. Same absent-vs-zero rule as tokens. Non-negative; recorded verbatim."`
}

// optCount renders an optional count for a refusal's detail line, so "(absent)"
// and "0" cannot read as the same thing in the very message explaining that they
// differ. No truncEcho: an int64 has no oversized form to echo.
func optCount(p *int64) string {
	if p == nil {
		return "(absent)"
	}
	return strconv.FormatInt(*p, 10)
}

// dispatchClose stamps a dispatch ended so the dashboard's 'agent running' chip
// clears. The lead calls it on the completion wake-up. Closing an unknown or
// already-closed dispatch is a not-found — the id keys a dispatch, not a task,
// so this uses reply.Fail("not-found", ...) rather than reply.NotFound (which
// phrases the detail as a task id).
//
// It is also where the seat's cost is recorded (task 147), and the close is the
// only chance: the store's ended_at IS NULL guard makes a second call a
// not-found, so a value not passed here can never be added later.
func (h *handlers) dispatchClose(ctx context.Context, _ *mcp.CallToolRequest, in dispatchCloseInput) (*mcp.CallToolResult, any, error) {
	// The non-negative screen runs BEFORE the write, and that ordering is the
	// point: a refusal that had already stamped ended_at would leave a closed row
	// whose cost is unrecordable forever. Refused rather than clamped — a -1
	// silently stored as 0 would join the SUM as a genuine zero and shrink both
	// the total and the missing-count, which is the exact misreport the totals
	// block exists to prevent. The DB CHECK in 0027 backstops this.
	if (in.Tokens != nil && *in.Tokens < 0) || (in.DurationMS != nil && *in.DurationMS < 0) {
		return reply.Emit(reply.Fail("invalid-argument",
			"tokens and duration_ms are counts — pass them as non-negative integers, or omit the one the "+
				"harness did not report (omitting means NOT REPORTED, which is not the same as 0)",
			fmt.Sprintf("negative telemetry: tokens=%s, duration_ms=%s",
				optCount(in.Tokens), optCount(in.DurationMS))))
	}

	err := h.store.CloseDispatch(ctx, in.DispatchID, in.Tokens, in.DurationMS)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.Fail("not-found", "no open dispatch with that id — it may already be closed", "no open dispatch with the given id"))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	// Echo only what was actually recorded, so the reply distinguishes the two
	// states the way the store does: a present key is a measurement (0 included),
	// an absent key is an omission. The round-trip is confirmable at the call the
	// lead already makes, without a second read.
	env := reply.Envelope{"dispatch_id": in.DispatchID}
	if in.Tokens != nil {
		env["tokens"] = *in.Tokens
	}
	if in.DurationMS != nil {
		env["duration_ms"] = *in.DurationMS
	}
	// The warning branches on BOTH fields, because both are independently
	// optional and either one missing is a permanent loss: the ended_at guard
	// makes a second close a not-found, so this reply is the last moment either
	// number can be supplied.
	//
	// A PARTIAL close is not a failed one. Branching on tokens alone told a close
	// that reported duration_ms and no tokens that it "will not count toward the
	// task's dispatch_list totals" — false about data the server had just
	// written, since it counts toward totals.duration_ms and toward its bucket's.
	// So each case names the axis the seat DOES join as well as the one it
	// misses.
	next := "dispatch closed"
	switch {
	case in.Tokens == nil && in.DurationMS == nil:
		next = "dispatch closed — no cost recorded: neither `tokens` nor `duration_ms` was passed, so this seat " +
			"joins neither dispatch_list total. The close is once-only, so there is no later chance to supply them."
	case in.Tokens == nil:
		next = "dispatch closed — no `tokens` recorded, so this seat is summed into the duration total but not " +
			"the token one. The close is once-only, so pass tokens on the close when the harness reports them."
	case in.DurationMS == nil:
		next = "dispatch closed — no `duration_ms` recorded, so this seat is summed into the token total but not " +
			"the duration one. The close is once-only, so pass duration_ms on the close when the harness reports it."
	}
	return reply.Emit(reply.OK(next, env))
}
