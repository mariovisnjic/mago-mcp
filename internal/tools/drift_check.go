package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// driftCheckInput is the argument schema for drift_check.
type driftCheckInput struct {
	TaskID  int64  `json:"task_id" jsonschema:"id of the task to drift-check"`
	Verdict string `json:"verdict" jsonschema:"the drift verdict: pass | fail"`
	Report  string `json:"report" jsonschema:"the drift report, verbatim — criteria coverage vs the brief, scope, test fidelity; or an explicit 'no drift'"`
}

// driftCheck records the cheap post-green pass that gates the review round:
// criteria coverage vs the brief, scope, test fidelity. Review reports are
// refused until the current stage head has a passing drift check, so the
// checkers' effort is never spent on drifted code. A re-run at the same head
// supersedes — the newest verdict is what gates.
func (h *handlers) driftCheck(ctx context.Context, _ *mcp.CallToolRequest, in driftCheckInput) (*mcp.CallToolResult, any, error) {
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument", "use verdict pass or fail", "unknown verdict: "+truncEcho(verdict)))
	}
	report := strings.TrimSpace(in.Report)
	if report == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the drift report — 'no drift' is a valid report, an empty one is not", "report is required"))
	}
	if tooLong(report) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the report under 64KB — cite the drifted clauses, don't paste the diff", "report exceeds the 64KB limit"))
	}

	dc, err := h.store.RecordDrift(ctx, in.TaskID, verdict, report)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't drift-checked — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — the drift check runs on passing code, once task_advance reaches 'green'", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "drift pass — spawn the roster's checker agents (security, validity, coverage, and the refuter with its adversarial framing: 'this code has a bug; find it') and record each with review_report"
	if verdict == "fail" {
		next = "drift fail — fix the drift (a fresh red→green cycle if code changes), then re-run drift_check"
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":      in.TaskID,
		"verdict":      verdict,
		"stage_log_id": dc.StageLogID,
	}))
}
