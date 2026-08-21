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

// maxTerminationRuleBytes caps the termination rule, far below the 64 KB
// free-text ceiling every other body gets. The reason is specific to this field:
// it is echoed into review_scope's AND task_read's replies on EVERY later call,
// against a 32 KiB reply ceiling — so its size is paid over and over, by callers
// that never passed it. A severity floor is a sentence or two (task 139's real
// one is ~180 bytes); maxLabelBytes sets the precedent for "this is a caption,
// not a report".
const maxTerminationRuleBytes = 2048

// ruleFenceOpen / ruleFenceClose delimit the caller-supplied termination rule
// where a reply embeds it in server prose. LOAD-BEARING, not decoration:
// everything before the first open marker is what the SERVER said, everything
// after it is data the caller wrote, and the repo's own guards scan only the
// former (tests/findings_test.go, via instructionRegion).
//
// The problem is concrete and was live: this reply appends the active rule to a
// `next` that tests/findings_test.go scans for claims the SERVER made. A rule
// containing `finding_list(...)` made that guard count two named calls and fatal;
// one containing "this round" tripped its round-scoping check. Caller data was
// breaking the repo's own guard, and any reader — human or model — had no way to
// tell the server's instruction from the task's stored text.
//
// A reader cuts at the FIRST open marker and takes to the FINAL close marker,
// never a paired match: the rule is free text, so it may contain either marker
// itself, and a paired strip would truncate at the caller's own.
const (
	ruleFenceOpen  = "«"
	ruleFenceClose = "»"
)

// maxRoundCommitBytes caps the round commit, on the dispatch handle's precedent
// (dispatch_open.go): an opaque token the server records verbatim and NEVER
// parses, bounded only so one cannot bloat the store or the replies that echo
// it. 200 bytes covers any hash form plus a long ref name.
const maxRoundCommitBytes = 200

// reviewCloseInput is the argument schema for review_close.
//
// TerminationRule and RoundCommit are the round's CONTEXT (task 148). Plain
// strings rather than dispatch_close's *int64 pair: there, absent-vs-zero is a
// real distinction because a seat that cost 0 tokens is a measurement. Here ""
// and absent are one statement — there is no meaningful empty rule — which is
// the same reason both columns are NOT NULL with an empty default (0029).
type reviewCloseInput struct {
	TaskID          int64  `json:"task_id" jsonschema:"id of the task whose review round to close"`
	Decision        string `json:"decision" jsonschema:"the closing decision: 'ship' (unlocks completion) or 'revise' (another round of changes is needed)"`
	Notes           string `json:"notes,omitempty" jsonschema:"why — especially for revise: what must change before the next round"`
	TerminationRule string `json:"termination_rule,omitempty" jsonschema:"OPTIONAL severity floor for the rest of this task's review chain — free text, deliberately not an enum. Once recorded, every later review_scope and task_read echoes it, so each round's consolidator judges new findings against it instead of re-deriving ship/revise philosophy from scratch. STICKY: omitting it on a later close KEEPS the rule already on record; passing a new one replaces it. Gates nothing."`
	RoundCommit     string `json:"round_commit,omitempty" jsonschema:"OPTIONAL lane commit hash capturing this round's code state — run 'git add -A' and commit the round's work BEFORE closing, then pass the resulting hash. mago never runs git and never verifies it; it is recorded verbatim so the NEXT round's review_scope can name it back and you can declare the round delta instead of the ever-growing cumulative diff. Must be ref-safe: it is echoed inside a git command you will paste. Gates nothing."`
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

	// The round-metadata screens run BEFORE the write, and that ordering is the
	// point: a refusal that had already recorded the decision would leave a round
	// closed with metadata it can never carry, since the close is once-per-round.
	terminationRule := strings.TrimSpace(in.TerminationRule)
	if len(terminationRule) > maxTerminationRuleBytes {
		// Deliberately no echo, not even a truncEcho: the caller already holds
		// its own copy, the refusal's job is to name the bound, and repeating an
		// oversized value back is how a 70 KB argument became a 71,841-byte reply.
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("keep termination_rule under %d bytes — it is a severity FLOOR (a sentence or two), "+
				"and every later review_scope and task_read echoes it, so its size is paid on every "+
				"subsequent read. Put the reasoning in notes, which takes 64KB.", maxTerminationRuleBytes),
			fmt.Sprintf("termination_rule is %d bytes, over the %d-byte limit", len(terminationRule), maxTerminationRuleBytes)))
	}

	roundCommit := strings.TrimSpace(in.RoundCommit)
	if len(roundCommit) > maxRoundCommitBytes {
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("keep round_commit under %d bytes — it is a commit hash or ref, not a message", maxRoundCommitBytes),
			fmt.Sprintf("round_commit is %d bytes, over the %d-byte limit", len(roundCommit), maxRoundCommitBytes)))
	}
	// The ref-safe screen. mago never RUNS git — but it echoes this value back
	// inside a `git diff --numstat --no-renames <commit>` line that a HUMAN pastes
	// into a shell, so the value has to be safe at that command's ref position.
	// A leading '-' reads as a git FLAG there (`--force`, `--output=`), which is
	// argv-level and survives quoting, and a shell metacharacter is injection into
	// the lead's terminal. safeRef is reused verbatim rather than restated:
	// store.safeBranch guards worktree_add_command's unquoted branch for exactly
	// this reason, and a second alphabet would be a second thing to keep in sync.
	if roundCommit != "" && !safeRef.MatchString(roundCommit) {
		return reply.Emit(reply.Fail("invalid-argument",
			"round_commit must be a ref-safe hash or ref name (letters, digits, then any of . _ / -) — the "+
				"server echoes it back inside a git command you paste into a shell, so a leading '-' would "+
				"read as a git flag at the ref position and a shell metacharacter would run",
			"unsafe round_commit: "+truncEcho(roundCommit)))
	}

	round, missing, proposal, activeRule, err := h.store.CloseReview(ctx, in.TaskID, decision, notes,
		store.RoundMeta{TerminationRule: terminationRule, RoundCommit: roundCommit})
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

		// Two more things the next round's reader needs, and this is the reply it
		// is guaranteed to see (same reason as the pointer above).
		//
		// The commit clause is bound to STATE, not to a DEADLINE, and that is
		// finding 257's correction. The round-1 wording — "pass that hash when you
		// close the NEXT review round" — has a second reading in which the lead
		// commits whatever exists later and hands it to a round that never reviewed
		// it, and a lead following it left round 2 with no boundary at all. What
		// makes a hash worth recording is that it captures the code the SEATS READ;
		// one captured after the fix lands would make the following delta silently
		// omit work. review_consolidate carries the actionable form of this (it runs
		// before the decision row exists, so a lead can still act); here it is the
		// standing rule.
		//
		// It no longer claims review_scope derives the delta. It does not: mago is
		// git-blind, so the LEAD runs git and pastes the result, and review_scope
		// only ever reads what it is handed.
		//
		// The FLOOR is the one CloseReview resolved after the write, not the value
		// this call passed: a close that omitted the rule inherits the one already
		// on record, and stating what this call sent would report an empty floor on
		// exactly the close that is relying on the sticky one.
		//
		// The wording names no round NUMBER and avoids "this/that round":
		// tests/findings_test.go's TestReviseCloseDescribesTheQueryItActuallyNames
		// scans this reply for a round-scoping claim, because the finding_list
		// pointer above is NOT round-scoped and must never read as if it were.
		// Prose appended to a shared `next` inherits its guards — which is what
		// caught the first draft of this sentence.
		next += ". The commit that captures the code these seats just reviewed is the boundary the " +
			"following panel diffs against — make it before you close a round and record it with " +
			"review_close(round_commit=...) on that same call, because the close is once per round and a " +
			"hash made afterwards has no row left to land on. You run git and paste the delta; mago is " +
			"blind to it. The severity floor now in force: " +
			ruleFenceOpen + activeRule + ruleFenceClose
	}
	env := reply.OK(next, reply.Envelope{
		"task_id":  in.TaskID,
		"round":    round,
		"decision": decision,
		"proposal": proposal,
	})
	// Echo only what was actually RECORDED, so a present key is a declaration and
	// an absent key an omission — dispatch_close's rule, and the reason it matters
	// here is the sticky read: a close that omitted the rule did not clear it, and
	// echoing "" would say it had.
	if terminationRule != "" {
		env["termination_rule"] = terminationRule
	}
	if roundCommit != "" {
		env["round_commit"] = roundCommit
	}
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
