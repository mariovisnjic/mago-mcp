package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// reviewReportInput is the argument schema for review_report.
type reviewReportInput struct {
	TaskID  int64  `json:"task_id" jsonschema:"id of the task under review"`
	Checker string `json:"checker" jsonschema:"which checker this report is from: security | validity | coverage | refuter (the adversarial seat: 'this code has a bug; find it')"`
	Verdict string `json:"verdict" jsonschema:"the checker's verdict: pass | fail"`
	Report  string `json:"report" jsonschema:"the checker's full report, verbatim — findings, or an explicit 'no findings'"`
}

// reviewReport records one checker's report for the task's current review
// round. The closing step spawns the roster's checkers — security, validity,
// coverage (against the task's brief), and the refuter (adversarial: "this
// code has a bug; find it") — collects their reports, and records each here
// verbatim before deciding the round with review_close.
func (h *handlers) reviewReport(ctx context.Context, _ *mcp.CallToolRequest, in reviewReportInput) (*mcp.CallToolResult, any, error) {
	checker := strings.TrimSpace(in.Checker)
	if !store.IsValidChecker(checker) {
		return reply.Emit(reply.Fail("invalid-argument", "use checker security, validity, coverage, or refuter", "unknown checker: "+truncEcho(checker)))
	}
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument", "use verdict pass or fail", "unknown verdict: "+truncEcho(verdict)))
	}
	report := strings.TrimSpace(in.Report)
	if report == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the checker's report text — 'no findings' is a valid report, an empty one is not", "report is required"))
	}
	if tooLong(report) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the report under 64KB — summarize findings, cite file:line instead of pasting code", "report exceeds the 64KB limit"))
	}

	round, missing, err := h.store.RecordReview(ctx, in.TaskID, checker, verdict, report)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — review starts once task_advance reaches 'green'", err.Error()))
	case errors.Is(err, store.ErrNoDriftPass):
		return reply.Emit(reply.Fail("no-drift-pass", "run drift_check first — review starts once the current code has a passing drift check (criteria coverage vs the brief, scope, test fidelity)", err.Error()))
	case errors.Is(err, store.ErrAlreadyReported):
		return reply.Emit(reply.Fail("already-reported", "this checker already reported on the current code — review_close the round (ship|revise); it can report again once new code lands (task_advance) or a new round opens", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "all checkers reported — spawn the consolidator over the round's reports (task_read returns them; it applies the FP screen) and record its proposal with review_consolidate, then review_close"
	if len(missing) > 0 {
		next = "record reports from: " + strings.Join(missing, ", ")
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id": in.TaskID,
		"round":   round,
		"checker": checker,
		"verdict": verdict,
		"missing": missing,
	}))
}
