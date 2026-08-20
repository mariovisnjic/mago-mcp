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

// reviewCloseInput is the argument schema for review_close.
type reviewCloseInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task whose review round to close"`
	Decision string `json:"decision" jsonschema:"the closing decision: 'ship' (unlocks completion) or 'revise' (another round of changes is needed)"`
	Notes    string `json:"notes,omitempty" jsonschema:"why — especially for revise: what must change before the next round"`
}

// reviewClose records the closing step's decision on the current review round.
// It refuses to close a round that is missing checker reports, and names the
// missing ones so the closer can go get them.
func (h *handlers) reviewClose(ctx context.Context, _ *mcp.CallToolRequest, in reviewCloseInput) (*mcp.CallToolResult, any, error) {
	decision := strings.TrimSpace(in.Decision)
	if !store.IsValidDecision(decision) {
		return reply.Emit(reply.Fail("invalid-argument", "use decision ship or revise", "unknown decision: "+truncEcho(decision)))
	}

	notes := strings.TrimSpace(in.Notes)
	if tooLong(notes) {
		return reply.Emit(reply.Fail("invalid-argument", "keep notes under 64KB — summarize", "notes exceeds the 64KB limit"))
	}

	round, missing, proposal, err := h.store.CloseReview(ctx, in.TaskID, decision, notes)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "the task is already closed", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — review starts once task_advance reaches 'green'", err.Error()))
	case errors.Is(err, store.ErrNoDriftPass):
		return reply.Emit(reply.Fail("no-drift-pass", "the newest drift check on the current code is not a pass — fix the drift (a fresh red→green cycle if code changes) or re-run drift_check, then close", err.Error()))
	case errors.Is(err, store.ErrNoVerifyPass):
		return reply.Emit(reply.Fail("no-verify-pass", "run the artifact and record the observation with verify (a passing run on the current code) before shipping", err.Error()))
	case errors.Is(err, store.ErrReviewIncomplete):
		return reply.Emit(reply.Fail("incomplete-review", "record reports from: "+strings.Join(missing, ", ")+" with review_report, then review_close", err.Error()))
	case errors.Is(err, store.ErrNoConsolidation):
		return reply.Emit(reply.Fail("no-consolidation", "spawn the consolidator over the round's reports (task_read returns them) and record its proposal with review_consolidate, then review_close — a report landing after a consolidation voids it, so the seat re-runs", err.Error()))
	case errors.Is(err, store.ErrUnacknowledgedFail):
		return reply.Emit(reply.Fail("unacknowledged-fail", "the round has fail verdicts — ship only with notes acknowledging them, or decide revise", err.Error()))
	case errors.Is(err, store.ErrReroundCap):
		// The re-round cap: name the count so this can't read as a generic
		// error, demand the human decision, and forbid a mechanical next round.
		// The count rides out on the typed error CloseReview returns.
		var n, limit int
		var capErr *store.ReroundCapError
		if errors.As(err, &capErr) {
			n, limit = capErr.PriorRevise, capErr.Cap
		}
		next := fmt.Sprintf("STOP — do not open another review round automatically. This task has already been "+
			"revised %d times (cap %d); a %s revise means the review is churning on nits or the approach is "+
			"wrong. Take it to the human. To proceed only on an explicit human decision, re-issue "+
			"review_close(decision=revise) with notes recording that decision.", n, limit, ordinal(n+1))
		issue := fmt.Sprintf("re-round cap reached: %d prior revise closes; acknowledgment required in notes.", n)
		return reply.Emit(reply.Fail("reround-cap", next, issue))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	// A recorded ship IS a current-head ship — CloseReview lands at the
	// current stage head — so the shipped reply is the one place the
	// completion-unlocked wording is true.
	next := greenNext(true)
	if decision == "revise" {
		// Indicative, and a READ pointer only: with nothing recorded finding_list
		// answers "no open findings in this scope", so the sentence creates no
		// obligation. It goes on the revise close alone — this is the one reply the
		// next round's reader is guaranteed to see, and the brief's second
		// consequence is that a round's required items otherwise survive only as
		// prose that reader cannot check off.
		//
		// The pointer describes THE QUERY IT NAMES, which is not round-scoped: store's
		// FindingFilter has no Round field and its where() emits a bare
		// `f.required = 1`, so this call returns every required item still open on the
		// task, from every round it ever ran. Said as "required for this round" it
		// hands a round-2 closer round 1's leftovers as its own check-off list. The
		// round filter is a capability this tool does not have; the sentence is
		// scoped to the one it does.
		//
		// The pre-mortem leads, because it is now the ENFORCED next step: the
		// green→red advance below is refused until one lands at this head, and this
		// reply is where the closer learns that before hitting the refusal.
		next = fmt.Sprintf("FIRST, before implementing: sketch the fix you intend (ten lines of pseudocode is "+
			"enough) and have one adversarial seat attack the SKETCH, then record both with "+
			"premortem_record(task_id=%d) — task_advance green→red is refused until it lands, and a 'fail' "+
			"verdict blocks nothing (changing the fix before writing code is the whole saving). Then make the "+
			"changes (task_advance green→red for a new TDD cycle if code changes) and "+
			"run a fresh review round — the items still open and marked required on this task are at "+
			"finding_list(task_id=%d, required=true), which spans every round they were raised in: that query "+
			"has no round filter", in.TaskID, in.TaskID)
	}
	env := reply.OK(next, reply.Envelope{
		"task_id":  in.TaskID,
		"round":    round,
		"decision": decision,
		"proposal": proposal,
	})
	// The closing step owns the decision, but overruling the consolidator
	// goes on the record — surfaced, not gated.
	if decision != proposal {
		env["issues"] = []string{"the decision diverges from the consolidator's proposal (" + proposal + ")"}
	}
	return reply.Emit(env)
}

// ordinal renders an English ordinal — 1→"1st", 2→"2nd", 3→"3rd", 4→"4th" —
// with the 11–13 exception ("11th"/"12th"/"13th"). The re-round-cap refusal uses
// it so the message reads "a 3rd revise", not "a 3th revise"; n+1 can exceed 3
// once the cap is acknowledged past, so the full rule is worth having.
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}
