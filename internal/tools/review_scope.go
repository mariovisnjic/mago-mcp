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
	DeltaNameStatus string `json:"delta_name_status,omitempty" jsonschema:"companion to delta_numstat: verbatim 'git diff --name-status --no-renames <prev-round-commit>' for the round delta. The OPTIONAL TIER requires it — the numstat alone cannot tell an added file from a modified one, so without it no seat is tagged optional and everything the size class derives stays required; an A line likewise keeps every seat required (new content no prior pass read). The size narrowing itself never needs it"`
	// The escape hatch for the optional tier (task 146). Guidance is asymmetric
	// on purpose: risk_class never forces this mechanically — task 139, the
	// tier's own grounding case, was destructive, and auto-forcing would nullify
	// the feature exactly where its waste was measured.
	ForceFullRoster bool `json:"force_full_roster,omitempty" jsonschema:"optional (round >= 2): keep every derived seat REQUIRED — suppress the optional tier a previous-round pass would otherwise earn. The size derivation is unchanged; only the tiering is. Reach for it when a fresh full panel matters more than the saved seats (destructive-risk tasks may want it)"`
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

	sc, err := h.store.RecordScope(ctx, in.TaskID, numstat, nameStatus, deltaNumstat, deltaNameStatus,
		store.ScopeOptions{ForceFullRoster: in.ForceFullRoster})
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
	if len(sc.OptionalRoster) > 0 {
		next += ". Optional this round (passed last round; delta within their cleared surface): " +
			strings.Join(sc.OptionalRoster, ", ") + " — running one is always allowed and its report counts, but the round closes without it"
	}
	env := reply.OK(next, reply.Envelope{
		"task_id": in.TaskID,
		"class":   sc.Class,
		"roster":  sc.Roster,
		// The optional tier, unconditional like roster: an empty list is the
		// statement "nothing was excused this round", which a reader must be
		// able to tell from a server that does not report one.
		"optional_roster": sc.OptionalRoster,
		"why":             sc.Why,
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

	// The round-delta guidance. TWO conjuncts, not three: the round is the
	// SERVER's (0012's "derived, not declared"), so round 1 — which has no previous
	// round — is structurally excluded, and an already-declared delta leaves this
	// path exactly as it was before the feature existed.
	//
	// A recorded round_commit is NOT a third conjunct, and that correction is
	// finding 257. Suppressing the entry when nothing was recorded silenced the
	// MODAL re-round: round 1 has no previous round whose snapshot it could pass,
	// so unless the lead was told on a pre-close surface, round 2 always lands
	// here — and it got no guidance and paid the full cumulative panel, which is
	// the exact waste this feature exists to remove. The old justification ("a task
	// that never adopts the field never sees a warning it could not act on") is
	// what was wrong: the lead CAN act, because deriveScope never reads the stored
	// hash. The narrowing comes from the delta the caller PASTES, so the boundary
	// can come out of the lane's own git log and the roster narrows with nothing on
	// record at all. What a missing hash changes is only the message.
	//
	// A WARN, never a refusal. Neither field may gate anything mechanically;
	// omitting the delta yields the WIDER (cumulative) roster, which is the
	// conservative outcome a refusal would be blocking in order to make cheaper;
	// and mago never runs git, so it cannot check that a stored hash still resolves
	// — refusing on one it cannot validate would strand a lead whose only way
	// forward is a fabricated paste.
	issues := []string{}
	if sc.Round >= 2 && deltaNumstat == "" {
		issues = append(issues, deltaGuidance(sc))
	}
	// The risk-class advisory (task 146): a concurrent/destructive task whose
	// derivation just excused seats is told the escape hatch exists — and told
	// ONLY. Auto-forcing on risk_class would nullify the tier on exactly its
	// grounding case (task 139 was destructive), and a mechanical rider on the
	// class would be the gate 0028 deliberately did not arm. Guidance, never a
	// refusal — the deltaGuidance rule.
	if len(sc.OptionalRoster) > 0 && (sc.RiskClass == "concurrent" || sc.RiskClass == "destructive") {
		issues = append(issues, fmt.Sprintf("this task is risk-classed %s and %d seat(s) were tagged optional — "+
			"the tags come from pass-history and delta shape, not a safety judgment; re-run with "+
			"force_full_roster=true if this round should demand the full derived roster anyway",
			sc.RiskClass, len(sc.OptionalRoster)))
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	return reply.Emit(env)
}

// cumulativeCost is the shared opening of both guidance variants: what the caller
// just paid by declaring the cumulative diff alone. Stated once so the branches
// differ only where they actually differ — whether mago can name the boundary or
// the lead has to go find it.
const cumulativeCost = "declared no delta_numstat, so the roster was derived from the CUMULATIVE lane diff — " +
	"which only grows, so a small revise pays a full panel (task 139: cumulative diffs of 758-911 lines " +
	"for round deltas of ~30-120). "

// notARefusal closes both variants: the entry advises, the declaration landed,
// and the roster it derived stands.
const notARefusal = " Not a refusal: the cumulative roster is the conservative one, and mago never runs git, " +
	"so it neither finds nor checks a commit for you."

// deltaGuidance composes the round >= 2 delta advice. Two variants, because the
// situations differ in what the LEAD has to do, not merely in tone:
//
//   - a commit is on record — mago names it, says which close recorded it, and
//     says how far back that is;
//   - nothing is on record — mago has no boundary to hand over, so it says so and
//     sends the lead to the lane's own history for one.
//
// The attribution is the recording round CARRIED OUT of the store
// (PriorRoundCommitRound), never the current round minus one: the sticky read can
// reach back past the previous close, and inferring it is what made this sentence
// false on exactly the path the field exists to serve (finding 258). The span
// clause is the same fact stated usefully — a boundary two rounds back means the
// delta covers two rounds of work, which is what stops a lead reading the roster
// as scoped to one round.
//
// Neither variant claims the delta scopes to the round being declared. On the
// sticky path that is false — `git diff <hash>` covers every round since the hash
// — and it was finding 258's SECOND false clause, the one left standing by the
// first attempt at this fix.
func deltaGuidance(sc store.ReviewScope) string {
	if sc.PriorRoundCommit == "" {
		return fmt.Sprintf("round %d %sNo close on this task has recorded a round_commit, so mago has no "+
			"boundary to hand you — it never runs git and only ever reads what a close wrote. Find the "+
			"previous round's commit in the lane yourself (`git log --oneline` — the commit that captured "+
			"the code the last panel read) and re-run review_scope with "+
			"delta_numstat=`git diff --numstat --no-renames <that commit>` plus the matching "+
			"delta_name_status. No stored hash is needed for the narrowing: the roster derives from the "+
			"delta you paste. Then record the state the seats just reviewed at the close — "+
			"review_close(round_commit=...) — so the following panel does not have to dig for it.%s",
			sc.Round, cumulativeCost, notARefusal)
	}

	// How far back the boundary sits, disclosed only when it is more than one
	// round: on the adjacent case there is no span to warn about, and saying
	// otherwise would be the same kind of false clause in the other direction.
	span := ", the previous round's snapshot"
	if gap := sc.Round - sc.PriorRoundCommitRound; gap > 1 {
		span = fmt.Sprintf(", %d rounds back — no close since then recorded one, so the delta against it "+
			"spans every round since", gap)
	}
	return fmt.Sprintf("round %d %sround %d's close recorded round_commit %s%s. Re-run review_scope with "+
		"delta_numstat=`git diff --numstat --no-renames %s` and "+
		"delta_name_status=`git diff --name-status --no-renames %s` — you run git and paste the result; "+
		"mago is blind to it and cannot check that the hash still resolves.%s",
		sc.Round, cumulativeCost, sc.PriorRoundCommitRound, sc.PriorRoundCommit, span,
		sc.PriorRoundCommit, sc.PriorRoundCommit, notARefusal)
}
