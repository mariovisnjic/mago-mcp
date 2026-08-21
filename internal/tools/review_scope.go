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

// reviewScopeInput is the argument schema for review_scope.
type reviewScopeInput struct {
	TaskID     int64  `json:"task_id" jsonschema:"id of the task whose review round to scope"`
	Numstat    string `json:"numstat" jsonschema:"the CUMULATIVE lane diff's shape, verbatim: the output of 'git diff --numstat --no-renames <base>' in the worktree — run 'git add -A' in the lane FIRST, or untracked (new) files are invisible to git diff and their omission narrows the roster"`
	NameStatus string `json:"name_status,omitempty" jsonschema:"optional: verbatim output of 'git diff --name-status --no-renames <base>' — declaring it unlocks the leaf class for additions-only diffs"`
	// The round DELTA (the diff since the previous round's commit). From round 2
	// on, the roster derives from THIS, not the ever-growing cumulative, so a
	// one-line revise no longer re-runs the full panel. Ignored on round 1.
	DeltaNumstat    string `json:"delta_numstat,omitempty" jsonschema:"optional (round >= 2): the ROUND delta's shape, verbatim 'git diff --numstat --no-renames <prev-round-commit>' — the roster derives from this, not the cumulative"`
	DeltaNameStatus string `json:"delta_name_status,omitempty" jsonschema:"optional companion: verbatim 'git diff --name-status --no-renames <prev-round-commit>' for the round delta"`
}

// reviewScope records the lane's declared diff shape and returns the checker
// roster the server derived from it: docs-only diffs need coverage alone,
// small code diffs need security + validity + refuter (the drift check
// already screened coverage), additions-only code diffs proven by a
// cross-checked name_status declaration need validity + coverage + refuter
// (the leaf class — no existing file touched), everything else needs all
// four. The refuter — the adversarial seat — joins every roster containing
// a code seat; only a docs-only round runs without it. The roster is
// recorded at the current stage head; review_close then requires exactly
// those reports. No declaration means the full roster — declaring can only
// reduce work, never skip it silently.
func (h *handlers) reviewScope(ctx context.Context, _ *mcp.CallToolRequest, in reviewScopeInput) (*mcp.CallToolResult, any, error) {
	numstat := strings.TrimSpace(in.Numstat)
	if numstat == "" {
		return reply.Emit(reply.Fail("invalid-argument", "paste the verbatim `git diff --numstat --no-renames` output of the lane's diff", "numstat is required"))
	}
	if tooLong(numstat) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the declaration under 64KB — numstat lines only, not the diff body", "numstat exceeds the 64KB limit"))
	}
	nameStatus := strings.TrimSpace(in.NameStatus)
	if tooLong(nameStatus) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the declaration under 64KB — name-status lines only, not the diff body", "name_status exceeds the 64KB limit"))
	}
	deltaNumstat := strings.TrimSpace(in.DeltaNumstat)
	if tooLong(deltaNumstat) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the delta declaration under 64KB — numstat lines only, not the diff body", "delta_numstat exceeds the 64KB limit"))
	}
	deltaNameStatus := strings.TrimSpace(in.DeltaNameStatus)
	if tooLong(deltaNameStatus) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the delta declaration under 64KB — name-status lines only, not the diff body", "delta_name_status exceeds the 64KB limit"))
	}

	sc, err := h.store.RecordScope(ctx, in.TaskID, numstat, nameStatus, deltaNumstat, deltaNameStatus)
	switch {
	case errors.Is(err, store.ErrBadDeltaNumstat):
		return reply.Emit(reply.Fail("invalid-argument", "each delta_numstat line must be `added<TAB>removed<TAB>path` — the verbatim `git diff --numstat --no-renames <prev-round-commit>` output", err.Error()))
	case errors.Is(err, store.ErrBadDeltaNameStatus):
		return reply.Emit(reply.Fail("invalid-argument", "each delta_name_status line must be `STATUS<TAB>path` with status A, M or D — the verbatim `git diff --name-status --no-renames <prev-round-commit>` output, describing the same diff as delta_numstat", err.Error()))
	case errors.Is(err, store.ErrBadNumstat):
		return reply.Emit(reply.Fail("invalid-argument", "each line must be `added<TAB>removed<TAB>path` — the verbatim `git diff --numstat --no-renames` output (rename syntax is refused: the old name must not speak for the new file)", err.Error()))
	case errors.Is(err, store.ErrBadNameStatus):
		return reply.Emit(reply.Fail("invalid-argument", "each name_status line must be `STATUS<TAB>path` with status A, M or D — the verbatim `git diff --name-status --no-renames` output, describing the same diff as the numstat", err.Error()))
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — scope the review once task_advance reaches 'green'", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "spawn the required checkers (" + strings.Join(sc.Roster, ", ") + ") and record each with review_report — after a passing drift_check"
	env := reply.OK(next, reply.Envelope{
		"task_id": in.TaskID,
		"class":   sc.Class,
		"roster":  sc.Roster,
		"why":     sc.Why,
		// The severity floor this round's consolidator judges new findings
		// against — whatever a review_close recorded, or the default until one
		// does. Unconditional: a consolidator that has to go ASK for the floor
		// re-derives it instead, which is the round count this exists to cut
		// (task 139 ran five because its floor was invented in round 4).
		"termination_rule": sc.TerminationRule,
		"roster_why":       sc.RosterWhy,
		"round":            sc.Round,
		"stage_log_id":     sc.StageLogID,
	})

	// The round-delta guidance. All three conjuncts are load-bearing: the round is
	// the SERVER's (0012's "derived, not declared"), so round 1 — which has no
	// previous round — is structurally excluded; an already-declared delta leaves
	// this path exactly as it was before the feature existed; and with no recorded
	// commit there is no hash to name, so a task that never adopts the field never
	// sees a warning it could not act on.
	//
	// A WARN, never a refusal. Neither new field may gate anything mechanically;
	// omitting the delta yields the WIDER (cumulative) roster, which is the
	// conservative outcome a refusal would be blocking in order to make cheaper;
	// and mago never runs git, so it cannot check that the stored hash still
	// resolves — refusing on a hash it cannot validate would strand a lead whose
	// only way forward is a fabricated paste.
	if sc.Round >= 2 && deltaNumstat == "" && sc.PriorRoundCommit != "" {
		env["issues"] = []string{fmt.Sprintf(
			"round %d declared no delta_numstat, so the roster was derived from the CUMULATIVE lane diff — "+
				"which only grows, so a small revise pays a full panel (task 139: cumulative diffs of "+
				"758-911 lines for round deltas of ~30-120). Round %d's close recorded round_commit %s. "+
				"Re-run review_scope with delta_numstat=`git diff --numstat --no-renames %s` and "+
				"delta_name_status=`git diff --name-status --no-renames %s` to scope the roster to what THIS "+
				"round changed. Not a refusal: the cumulative roster is the conservative one, and mago never "+
				"runs git, so it cannot check that hash for you.",
			sc.Round, sc.Round-1, sc.PriorRoundCommit, sc.PriorRoundCommit, sc.PriorRoundCommit)}
	}
	return reply.Emit(env)
}
