package tools

import (
	"github.com/mariovisnjic/mago-mcp/internal/reply"
)

// This file is the shared store-error refusal table task 163's design evidence
// proposed: store.ErrTaskClosed was hand-mapped to a reply.Fail at 11 call
// sites (9 distinct texts, one — review_close.go:122 — an accidental
// divergence with no reopen instruction), store.ErrNotGreen at 7 (5 texts),
// and store.ErrNoDriftPass at 3 sentinel-mapped sites plus a 4th, non-sentinel
// equivalent (task_update.go's DriftPassCurrent bool check). Generalised from
// riskClassRefusal's shape (task_create.go) — one function, keyed by the
// calling tool's own name — from a single `if tool == ...` branch to a small
// per-tool table, because these three sentinels have far more than two
// variants each.
//
// Each map holds the FULL "next" text a tool's refusal carries, not just a
// varying word: the sites do not share one grammatical template (compare
// verify's "closed tasks aren't verified — ..." with dispatch_open's "a
// closed task has no in-flight work — ..." and task_advance's "closed tasks
// don't advance — ..."), so a single "verb slot" substituted into one
// sentence shape cannot reproduce them byte-for-byte. Storing the whole text
// keeps every migrated site's wording IDENTICAL to what it was before this
// refactor — the task's "zero envelope-visible change" criterion — with the
// sole deliberate exception below.

// taskClosedVerb maps a tool's own name to the "next" text its reply carries
// when store.ErrTaskClosed refuses the call. task_start is DELIBERATELY
// absent (pinned by TestTaskStartKeepsItsOwnLiteral): its reopen route names
// status=pending, not status=in_progress, because task_start is the first
// writer in a task's life — folding it into this table would either give it
// the wrong status or force every other entry to carry one, so it keeps
// composing its own literal reply.Fail call, exactly as it did before this
// file existed.
//
// review_close is the one entry whose text is NOT a lift of the pre-163 code:
// review_close.go:122 said only "the task is already closed", the accidental
// divergence task 163's design evidence flagged (no comment justified it, no
// test pinned it). It now shares review_report/review_scope/review_consolidate's
// "aren't reviewed" family — review_close_closed_test.go pins the fix.
var taskClosedVerb = map[string]string{
	"verify": "closed tasks aren't verified — reopen with task_update status=in_progress if this is deliberate",
	"dispatch_open": "a closed task has no in-flight work — reopen with task_update status=in_progress if " +
		"this is deliberate",
	"drift_check": "closed tasks aren't drift-checked — reopen with task_update status=in_progress if this is " +
		"deliberate",
	"premortem_record": "closed tasks aren't pre-morted — reopen with task_update status=in_progress if this " +
		"is deliberate",
	"review_report":      "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate",
	"review_scope":       "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate",
	"review_consolidate": "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate",
	"review_close":       "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate",
	"task_advance":       "closed tasks don't advance — reopen with task_update status=in_progress if this is deliberate",
	"task_amend_brief":   "closed tasks aren't amended — reopen with task_update status=in_progress if this is deliberate",
}

// taskClosedDefault is used only when a caller passes a tool name absent from
// taskClosedVerb — a safety net for a future call site that forgets to add an
// entry, so the reply still names the reopen route (and the generic
// TestTaskClosedRefusalSharedTable-style expectation) rather than silently
// falling back to something that names no route at all.
const taskClosedDefault = "the task is closed — reopen with task_update status=in_progress if this is deliberate"

// taskClosedRefusal is the shared refusal for store.ErrTaskClosed, keyed by
// the calling tool's own name.
func taskClosedRefusal(tool string, err error) reply.Envelope {
	next, ok := taskClosedVerb[tool]
	if !ok {
		next = taskClosedDefault
	}
	return reply.Fail("task-closed", next, err.Error())
}

// notGreenVerb is store.ErrNotGreen's twin of taskClosedVerb: the 7 call
// sites' 5 distinct texts, preserved verbatim per tool.
var notGreenVerb = map[string]string{
	"verify": "finish the TDD cycle first — verify runs on passing code, once task_advance reaches 'green'",
	"drift_check": "finish the TDD cycle first — the drift check runs on passing code, once task_advance " +
		"reaches 'green'",
	"premortem_record": "a pre-mortem attacks the fix a CLOSED round asked for — finish the TDD cycle and run " +
		"the round first",
	"review_report":      "finish the TDD cycle first — review starts once task_advance reaches 'green'",
	"review_scope":       "finish the TDD cycle first — scope the review once task_advance reaches 'green'",
	"review_consolidate": "finish the TDD cycle first — review starts once task_advance reaches 'green'",
	"review_close":       "finish the TDD cycle first — review starts once task_advance reaches 'green'",
}

// notGreenDefault mirrors taskClosedDefault for a tool absent from notGreenVerb.
const notGreenDefault = "finish the TDD cycle first — this runs on passing code, once task_advance reaches 'green'"

// notGreenRefusal is the shared refusal for store.ErrNotGreen.
func notGreenRefusal(tool string, err error) reply.Envelope {
	next, ok := notGreenVerb[tool]
	if !ok {
		next = notGreenDefault
	}
	return reply.Fail("not-green", next, err.Error())
}

// noDriftPassVerb is store.ErrNoDriftPass's twin: its 3 sentinel-mapped call
// sites (review_close, review_report, review_consolidate) plus the 4th,
// non-sentinel equivalent task_update.go's DriftPassCurrent bool check owns —
// same reason string ("no-drift-pass"), same wording family, no err to map
// from a sentinel. task_update reads noDriftPassNext directly (see below)
// rather than calling noDriftPassRefusal, because its issue text is a
// task-id/stage detail it composes itself, not err.Error().
var noDriftPassVerb = map[string]string{
	"review_close": "the newest drift check on the current code is not a pass — fix the drift (a fresh " +
		"red→green cycle if code changes) or re-run drift_check, then close",
	"review_report": "run drift_check first — review starts once the current code has a passing drift check " +
		"(criteria coverage vs the brief, scope, test fidelity)",
	"review_consolidate": "the newest drift check on the current code is not a pass — fix the drift (a fresh " +
		"red→green cycle if code changes) or re-run drift_check, then re-run the seat",
	"task_update": "the newest drift check on the current code is not a pass — re-run drift_check (fix the " +
		"drift first if the code changed), then complete",
}

// noDriftPassDefault mirrors the other two defaults.
const noDriftPassDefault = "the newest drift check on the current code is not a pass — run drift_check, then retry"

// noDriftPassNext returns the shared "next" text alone, for a caller that
// needs to compose its own reply.Fail with a non-err issue string —
// task_update.go's bool-check site, which has no store.ErrNoDriftPass to
// call .Error() on.
func noDriftPassNext(tool string) string {
	if next, ok := noDriftPassVerb[tool]; ok {
		return next
	}
	return noDriftPassDefault
}

// noDriftPassRefusal is the shared refusal for store.ErrNoDriftPass's
// sentinel-mapped call sites.
func noDriftPassRefusal(tool string, err error) reply.Envelope {
	return reply.Fail("no-drift-pass", noDriftPassNext(tool), err.Error())
}

// noVerifyPassVerb is the same shape one reason over: store.ErrNoVerifyPass's
// sentinel site (review_close) and task_update.go's non-sentinel
// VerifyPassCurrent bool check — "same shape, same fix" as the drift pair
// above. Only two sites exist today, but the table (not a shared constant)
// is what the two need: their texts differ (review_close's is the shipping
// instruction, task_update's is the completion one).
var noVerifyPassVerb = map[string]string{
	"review_close": "run the artifact and record the observation with verify (a passing run on the current " +
		"code) before shipping",
	"task_update": "the newest verify run on the current code is not a pass — re-run the artifact and record " +
		"it with verify, then complete",
}

// noVerifyPassDefault mirrors the other three defaults.
const noVerifyPassDefault = "the newest verify run on the current code is not a pass — run verify, then retry"

// noVerifyPassNext is noDriftPassNext's twin for store.ErrNoVerifyPass /
// VerifyPassCurrent — both of its two call sites compose their own
// reply.Fail (one from a sentinel err, one from a bool check), so only the
// text lookup is shared.
func noVerifyPassNext(tool string) string {
	if next, ok := noVerifyPassVerb[tool]; ok {
		return next
	}
	return noVerifyPassDefault
}
