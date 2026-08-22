// Package tools is the MCP adapter layer: each tool parses its typed input,
// calls the store, and returns a reply envelope. Every tool lives in its own
// file; NewServer below is the one place they are registered.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DashEnsurer is the seam through which the lane tools obtain the dashboard
// base URL at the moment they hand out a link — implemented by
// dashboard.Ensurer, which re-verifies (and if needed restarts) the dashboard
// per call, so an envelope never carries a dead link.
type DashEnsurer interface {
	Ensure() (url string, started bool, err error)
}

// handlers carries the dependencies every tool method needs.
type handlers struct {
	store *store.Store
	dash  DashEnsurer
}

// dashBase returns the live dashboard base URL, or "" when the dashboard is
// unavailable — callers then omit dashboard_url rather than hand out a dead
// link.
func (h *handlers) dashBase() string {
	if h.dash == nil {
		return ""
	}
	url, _, err := h.dash.Ensure()
	if err != nil {
		return ""
	}
	return url
}

// maxTextBytes caps free-text tool inputs (brief, evidence, report, notes) so
// one oversized blob can't bloat the store — and, because task_read returns
// full histories inline, every later read of that task.
const maxTextBytes = 64 * 1024

// tooLong reports whether a free-text input exceeds the cap.
func tooLong(s string) bool { return len(s) > maxTextBytes }

// MaxReplyBytes re-exports the reply package's ceiling under the name the
// budget's tests pin. One constant, two layers: reply.Emit spends it on the
// quality bound (a structural truncation the caller can act on) and the
// receiving middleware below (boundReplies) spends it on the enforcement bound
// — nothing over the ceiling leaves tools/call, whatever produced it. Defined
// in reply because Emit needs it and tools imports reply, not the reverse.
const MaxReplyBytes = reply.MaxReplyBytes

// MaxNextBytes is task 156's per-reply budget for STATIC `next` guidance text
// (AC1) — the wording the SERVER composes, not caller-supplied data echoed
// back (a recorded termination_rule, a finding's title, both bounded
// separately). Static guidance is read by a model routing on it every call,
// so the rationale behind a rule belongs in the tool's OWN description (paid
// once per session — an MCP client fetches tools/list once) or in
// docs/rationale.md (the incident history), never restated in full on every
// reply that has to mention it. reviewCloseReviseNextBudget
// (tests/reply_budget_test.go) is the one documented exception: review_close's
// revise `next` is the one reply the next round's reader is guaranteed to
// see, and bundles several independently-pinned instructions that cannot all
// fit this flat budget at once.
const MaxNextBytes = 400

// maxEchoBytes caps how much of a REJECTED argument a refusal repeats back. A
// refusal exists to name the legal values; the caller already holds its own copy
// of what it sent, and echoing it whole made a 70 KB `status` into a 71,841-byte
// reply — larger than the payload a real MCP client refused, reintroduced through
// an error path.
//
// WHAT IT REACHES, as a class rather than a count: refusals composed HERE, in Go,
// where the caller's value is a string this package interpolates. Which of those
// sites call it is the carried finding narrated at tests/findings_test.go:1992-2006.
//
// WHAT IT DOES NOT REACH — two classes this comment once promised away as
// "every echo site, including the ones not written yet", then owned as open.
// The reply budget (task 92) now closes both at their own layers:
//
//   - the PRE-HANDLER path. A value the SDK rejects against a declared
//     jsonschema never reaches a handler at all, and the reply is the SDK's own
//     validation error with the value inside it — measured at 71,841 B, the
//     identical figure cited above as the bug. Bounded by boundReplies in
//     NewServer, the only layer that ever sees that reply.
//   - the PASSTHROUGH class. Where a caller's bytes are already inside an
//     `error` string — a store constraint or driver message quoting the value,
//     surfaced through err.Error() — the echo happened before the refusal was
//     composed, and truncEcho has nothing to wrap. Bounded by reply.Emit's
//     budget where it rides an envelope's issues, and by boundReplies where a
//     handler returned it raw.
//
// So the division of labor is: truncEcho keeps a refusal SMALL and legible
// (the ~4 KB class, screened by tests/findings_test.go's refusal table);
// MaxReplyBytes keeps every reply BOUNDED (the 32 KiB class, screened by the
// registry walk in tests/reply_budget_test.go) — including sites not written
// yet, which is the claim this file always wanted to make and can only make at
// the reply layer.
//
// BOUNDARY (task 92, addendum 3): bytes that leave the PROCESS but never as an
// MCP reply — the stderr echoes of a hostile MAGO_DB path (store.go's %q
// refusals, surfaced once by log.Fatalf at startup) — are deliberately OUTSIDE
// this contract. They never reach a client, they are written once before exit,
// their input is the local operator's own environment, and their %q quoting
// both neutralises log injection and preserves the byte-index diagnostic the
// message exists to give. Do not re-raise them against this budget; if they are
// ever bounded, bound the input handed to %q — never replace the quoting.
const maxEchoBytes = 120

// truncEcho is a rejected value as a refusal may repeat it: enough to recognise
// what was sent, then how much of it there was.
func truncEcho(s string) string {
	if len(s) <= maxEchoBytes {
		return s
	}
	// The cut is by BYTES and the result reaches JSON, so drop whatever partial
	// rune it left rather than serializing a lone continuation byte.
	return strings.ToValidUTF8(s[:maxEchoBytes], "") + fmt.Sprintf("… (%d bytes)", len(s))
}

// dbFail is the refusal for a store error, split by what the error actually is.
// Every tool routes its `err != nil` fall-through here rather than composing the
// reply itself, so the split is decided once instead of at 28 sites.
//
// A LOCK CONFLICT is not a server failure. Another session held the write lock
// for as long as this call was willing to wait (store.go's busy_timeout), and the
// remedy is simply to call again — so the refusal names retry FIRST and gets its
// own reason, because a caller routing on `db-error` cannot tell the two apart.
// The old text, "check server logs, then retry", was untrue twice over: nothing
// is wrong with the server and there is nothing in the logs to find, and the one
// remedy that works was offered second, behind that dead end.
//
// finding_resolve draws the same "not a db-error" distinction for its
// already-closed refusal, with the OPPOSITE polarity — there, retrying is what
// will not help. Here it is the fix.
//
// Everything else — corruption, a full disk, a constraint bug — is a genuine
// database failure, and keeps the db-error reply exactly as it was.
func dbFail(err error) reply.Envelope {
	if store.IsContended(err) {
		return reply.Fail("contended",
			"retry the call — another session held the database's write lock for as long as this call waited. "+
				"This is a lock conflict, not a server fault: nothing is wrong with the server and there is "+
				"nothing in the logs to find.",
			err.Error())
	}
	return reply.Fail("db-error", "check server logs, then retry", err.Error())
}

// replyTruncSuffix marks a reply the middleware cut. Emit's budget never needs
// it (a truncated envelope is rebuilt, not chopped); this suffix appears only
// on the non-envelope replies — the SDK's validation error, a raw handler
// error — where the head is the diagnostic and the tail is the echoed payload.
const replyTruncSuffix = "… [truncated: the reply exceeded mago's 32768-byte ceiling]"

// errTextBytes bounds a rewritten protocol error's message. Far below the
// ceiling on purpose: an error message is refusal-class text, and the only
// thing past ~2 KB of one is the echoed payload.
const errTextBytes = 2048

// boundReplies is the ENFORCEMENT layer of the reply budget: receiving
// middleware over tools/call that guarantees no reply leaves the server above
// reply.MaxReplyBytes, whatever produced it. reply.Emit already bounds every
// envelope structurally (the quality layer, with the actionable truncation
// note), so anything this middleware actually cuts is a reply that never came
// from an envelope:
//
//   - the SDK's PRE-HANDLER validation error — jsonschema-go interpolates the
//     whole offending instance into enum/type/pattern/length errors
//     (validate.go:130-203), and no handler code ever runs;
//   - a handler's raw `error` return, converted by the SDK into an in-band
//     IsError result carrying err.Error() verbatim;
//   - the unknown-tool PROTOCOL error, which echoes the requested tool name
//     whole (go-sdk server.go:750). On that path the SDK returns a TYPED-NIL
//     *mcp.CallToolResult beside the error, so the interface res is non-nil
//     while ctr is nil — deref it and the session goroutine panics; both the
//     err-first return and the ctr guard below are load-bearing.
//
// The cut is head-keeping: for every reply this layer bounds, the diagnostic
// ("validating \"arguments\": … enum:", "unknown tool") is the prefix and the
// echoed payload is the tail. Sizes are checked on the MARSHALED result — the
// bytes the transport carries, escaping included — so the shrink loop
// re-measures after each cut instead of modelling the escape expansion.
// Non-text content is left alone: mago emits none, and if a future tool does,
// the registry walk in tests/reply_budget_test.go goes red rather than this
// code guessing at how to truncate an image.
func boundReplies(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if method != "tools/call" {
			return res, err
		}
		if err != nil {
			return res, boundError(err)
		}
		ctr, ok := res.(*mcp.CallToolResult)
		if !ok || ctr == nil {
			// Defensive twin of the err-first return above: never deref a
			// typed-nil result, and never touch a shape this SDK version does
			// not produce.
			return res, err
		}
		boundResult(ctr)
		return ctr, err
	}
}

// boundError bounds a protocol error's message, preserving its jsonrpc code —
// the client routes on the code, and rewriting `unknown tool` into a different
// error class would trade an oversized reply for a wrong one.
func boundError(err error) error {
	msg := err.Error()
	if len(msg) <= errTextBytes {
		return err
	}
	bounded := strings.ToValidUTF8(msg[:errTextBytes], "") + replyTruncSuffix
	var je *jsonrpc.Error
	if errors.As(err, &je) {
		return &jsonrpc.Error{Code: je.Code, Message: bounded}
	}
	return errors.New(bounded)
}

// boundResult shrinks a result's text content until the marshaled result fits
// the ceiling. Envelope replies arrive here already under it (Emit's budget),
// so this loop is the backstop for the non-envelope shapes. Each pass cuts the
// largest block by the measured overage; the next pass re-measures, so escape
// expansion (a payload full of quotes doubles inside the JSON string) converges
// instead of being estimated. The iteration cap is belt only — the cut length
// strictly decreases while the result is over.
func boundResult(ctr *mcp.CallToolResult) {
	var texts []*mcp.TextContent
	for _, c := range ctr.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc)
		}
	}
	if len(texts) == 0 {
		return
	}
	orig := make([]string, len(texts))
	for i, tc := range texts {
		orig[i] = tc.Text
	}
	for range [32]struct{}{} {
		b, err := json.Marshal(ctr)
		if err != nil || len(b) <= reply.MaxReplyBytes {
			return
		}
		over := len(b) - reply.MaxReplyBytes
		big := 0
		for i := range texts {
			if len(texts[i].Text) > len(texts[big].Text) {
				big = i
			}
		}
		keep := len(texts[big].Text) - over - len(replyTruncSuffix)
		if keep < 0 {
			keep = 0
		}
		if keep > len(orig[big]) {
			keep = len(orig[big])
		}
		texts[big].Text = strings.ToValidUTF8(orig[big][:keep], "") + replyTruncSuffix
	}
}

// NewServer builds the MCP server with every tool registered. main and the
// tests both call this, so they exercise the exact same wiring. dash yields
// the dashboard base URL per call (nil means no dashboard) — lane tools omit
// their dashboard_url field when it is unavailable.
//
// To add a tool:
//
//  1. Create a new file with its method on *handlers (one file per tool — see
//     the package doc comment above), and register it with one mcp.AddTool
//     call here.
//  2. If it writes the store: add the store method, and — if it can be
//     refused for a reason another tool already refuses (store.ErrTaskClosed,
//     store.ErrNotGreen, store.ErrNoDriftPass, store.ErrNoVerifyPass) — map
//     the sentinel through refusals.go's shared table (taskClosedRefusal /
//     notGreenRefusal / noDriftPassRefusal, or the *Next accessors for a
//     non-sentinel bool-check site) instead of hand-writing a new reply.Fail;
//     add your tool's text to that sentinel's map only if none of the
//     existing texts fit.
//  3. If it changes the schema: add a migration under store/migrations, and
//     a store reader/writer for the new column(s).
//  4. If task_read should surface it: add a struct field (and its manifest
//     twin, if the body is heavy) plus one sectionRegistry entry in
//     task_read.go — that one entry is the whole cost; readSections,
//     askedForByName, the schema's item enum and the description all derive
//     from it.
//  5. If it introduces a new PROJECT convention (not just a new tool): add a
//     paragraph to CLAUDE.md so a later task inherits the rule instead of
//     re-deriving it.
//  6. Always: a black-box test under tests/ that calls the tool through the
//     MCP client, the same way a real caller would.
//
// Steps 2-5 are conditional on what the tool actually does — a read-only tool
// with no new column and no new convention only needs 1 and 6.
func NewServer(st *store.Store, dash DashEnsurer) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "mago-mcp",
		Version: "0.6.0",
	}, nil)

	// The reply budget's enforcement layer — attached HERE so main and every
	// test wire it identically; see boundReplies.
	server.AddReceivingMiddleware(boundReplies)

	h := &handlers{store: st, dash: dash}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "ping",
		Description: `Health check. Returns "pong" to confirm the server is alive.`,
	}, h.ping)

	mcp.AddTool(server, &mcp.Tool{
		Name: "task_create",
		Description: "Create a new task (status 'pending'). Pass the initial ask or ticket text as 'brief' — the coverage checker reviews the implementation against it at close. " +
			"Optional risk_class: concurrent | destructive | pure (omit for unset). concurrent or destructive makes task_advance(to_stage='design') REQUIRE " + matrixRecognizerSpec + " pure and unset gate nothing; pure is worth setting anyway, because it records that the question was asked and answered.",
	}, h.taskCreate)

	// The one tool whose description and InputSchema are both composed in its own
	// file (taskReadDescription, taskReadSchema) instead of written out here:
	// `detail` and `sections` are enums, which a jsonschema tag cannot express,
	// and the section names the description lists are readSections joined, so
	// prose and enum cannot drift apart.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_read",
		Description: taskReadDescription(),
		InputSchema: taskReadSchema(),
	}, h.taskRead)

	mcp.AddTool(server, &mcp.Tool{
		Name: "task_list",
		Description: "List tasks, optionally filtered by status: a lean row per task (task_id, name, subject, status, stage). " +
			"Pass lane:true to add each OPEN lane's branch, worktree_path, watch_command and dashboard_url (~472 bytes per open lane). Lane fields ride ONLY on open lanes — in_progress with a worktree — of which there is a handful at once, not one per completed task, so even unfiltered the list stays bounded; a status filter narrows it further. " +
			"BOUNDED: `limit` defaults to 200 (ceiling 500), and the reply carries TWO numbers — `count` = rows returned, `total` = rows matching the filter. When total > count the cap declares itself in `issues`, and the reply hands back a keyset cursor — next_cursor = {after_id}, the last returned row's id — plus a pasteable next-page task_list(...) call in `next`. Pass the cursor back (after_id) to read the next page; the whole tail is reachable through reads alone. Ordered by id, so `limit` means the same thing across calls.",
	}, h.taskList)

	mcp.AddTool(server, &mcp.Tool{
		Name: "task_update",
		Description: "Update a task's subject, status, target repo and/or risk_class by id. Omitted fields are left unchanged. Completing a task requires stage 'green' plus a shipped review round — see task_advance and review_close. " +
			"risk_class is concurrent | destructive | pure, and it is also the BACKFILL path for tasks created before they were classified: concurrent or destructive makes task_advance(to_stage='design') require a matrix section — see task_create's description for the exact shapes it accepts. Pass risk_class=\"\" to CLEAR a wrong classification — omitting the field leaves it unchanged, so \"\" is the only way to unset it; a class-only update is a real update, not \"nothing to update\".",
	}, h.taskUpdate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_amend_brief",
		Description: "Append an addendum to a task's brief — the original stays verbatim; the brief grows additively (e.g. AoC part 2, or acceptance criteria added mid-task). The reply confirms the append (task_id, seq, brief_bytes); task_read returns the composed brief itself.",
	}, h.taskAmendBrief)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "dispatch_open",
		Description: "Record a running build subagent for a task and return its id — the lead calls it when it spawns a background subagent. While the row is open the dashboard shows an 'agent running' chip, so stage-less work (investigate, the review seats) is visible. Refuses a missing or closed task.",
	}, h.dispatchOpen)

	mcp.AddTool(server, &mcp.Tool{
		Name: "dispatch_close",
		Description: "Close a dispatch (by the id dispatch_open returned) on the completion wake-up, clearing its dashboard 'agent running' chip. A handle opened with the dispatch survives the close (it becomes 'parked' — resumable), so a later resume can still reach the agent. Works regardless of the task's status, so a late wake-up can clear a dangling chip. Not-found if already closed or unknown. " +
			"ALSO RECORDS THE SEAT'S COST: pass the optional `tokens` and `duration_ms` the harness reports on that same wake-up, and dispatch_list(task_id=…) can then answer which seat earns its keep. Both are non-negative and stored verbatim; OMITTING one means NOT REPORTED, which is not the same as 0 (a reported 0 is summed, an omission is counted). The close is once-only, so a value not passed here can never be added later.",
	}, h.dispatchClose)

	mcp.AddTool(server, &mcp.Tool{
		Name: "dispatch_list",
		Description: "Read dispatches back with their agent handle and identity — the post-compaction recovery read. A lead that lost its context uses it to resume a previously spawned subagent: pass task_id for one task's dispatches (omit for every task's), state=running (still open), parked (closed but resumable — a handle was kept), or all (the default). The reply carries {id, task_id, label, handle, started_at, ended_at, tokens, duration_ms} per row plus count/total, and declares any cap in `issues`. A cost that was never reported comes back as null, never as 0. " +
			"With task_id set it is ALSO the retro read: the reply adds a `totals` block — {dispatches, tokens, tokens_missing, duration_ms, duration_ms_missing, by_label[]} — computed over the WHOLE scope, not just the returned page, so `limit` never changes it. by_label groups by SEAT (a round marker at the TAIL, #N or -rN, is folded in, so review:security#3 and review:security-r2 join review:security; a '#' anywhere else is part of the name) and is ordered costliest-first BY TOKENS — the ranking never reads duration_ms, so a seat that reported only wall-clock sorts as free. Past 20 seats the tail folds into by_label_other, which reconciles with the kept buckets on every field. Every sum is paired with the count of rows that reported nothing, and a partial sum says so in `issues`.",
	}, h.dispatchList)

	mcp.AddTool(server, &mcp.Tool{
		Name: "task_advance",
		Description: "Advance a task's stage with evidence: plan → design (the investigation: root cause, alternatives, chosen approach, class sweep) → red (failing tests written and run) → green (tests pass) → red (next cycle). Completion is gated on green plus a shipped review round. The green → red loop-back that follows a review_close(revise) is additionally gated on a pre-mortem for THAT round (premortem_record) — the fix the review asked for gets attacked as a sketch before it is implemented. One pre-mortem per revise: a second revise opens a new round and owes its own, even though no stage move separates them. " +
			"A task classed concurrent or destructive (risk_class, set at task_create/task_update) additionally owes " + matrixRecognizerSpec + " Only the design advance is gated: red/green evidence is test output and owes no matrix (see docs/rationale.md for the incident this requirement is based on).",
	}, h.taskAdvance)

	mcp.AddTool(server, &mcp.Tool{
		Name: "premortem_record",
		Description: "Record the one pre-mortem a revise round owes: an adversarial pass over the PROPOSED fix, written as a sketch, BEFORE it is implemented. " +
			"Valid only between a review_close(revise) and the task_advance back to 'red' that implements the fix — and that advance is refused until this lands. " +
			"`sketch` is the proposed fix as pseudocode (ten lines is enough; ordering, guards and early returns are what gets attacked), `report` is the attack on it. " +
			"A 'fail' verdict blocks nothing — it is what you change before writing code; the record is the point. " +
			"Deliberately cheap: one report, no roster, no consolidation. NOT a review_report checker — the roster seats review code inside an open round, this reviews a sketch between rounds. " +
			"It counts for the round it was recorded in and no other: two consecutive revises share a stage head, so the earlier round's pre-mortem does NOT carry over to the later one. Re-recording in the same round is allowed and appends — the record grows, nothing is superseded. " +
			"Known limit: a revise whose fix needs no code change never advances to 'red', so it is never asked for one.",
	}, h.premortemRecord)

	mcp.AddTool(server, &mcp.Tool{
		Name: "drift_check",
		Description: "Record the cheap post-green drift check (criteria coverage vs the brief, scope, test fidelity) at the current stage head. A pass unlocks review_report; a re-run at the same head supersedes. " +
			"On a task classed concurrent or destructive the checklist gains one question, and the reply's `next` repeats it: does any TEST PIN a behaviour that CONTRADICTS the brief's safety clauses? A test asserting today's wrong answer reads as coverage and sails through a check that only counts criteria (see docs/rationale.md for the incident behind this question).",
	}, h.driftCheck)

	mcp.AddTool(server, &mcp.Tool{
		Name: "review_scope",
		Description: "Declare the lane diff's shape (verbatim `git diff --numstat --no-renames` output; optionally the matching `git diff --name-status --no-renames` as name_status) and get back the derived checker roster for the round: docs-only → coverage; small code diff → security + validity + refuter; additions-only code diff proven by name_status → validity + coverage + refuter (leaf); else all four. The refuter — the adversarial red-team seat — joins every roster containing a code seat; a docs-only round has no code to refute. Recorded at the current stage head; no declaration means the full roster. " +
			"The reply also carries termination_rule — the severity floor the round's consolidator judges new findings against: a previously recorded review_close(termination_rule=...) comes back verbatim; when none was ever recorded, the reply carries a short pointer back to THIS paragraph instead of repeating the default on every call — the default floor in full is: " + store.DefaultTerminationRule + " " +
			"On round >= 2, when a prior close recorded a round_commit and no delta_numstat was passed, the reply also carries an `issues` entry naming that hash and the git command that produces the round delta (guidance, not a refusal); see delta_numstat's and delta_name_status's own parameter descriptions for what to paste.",
	}, h.reviewScope)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_report",
		Description: "Record one checker's review report (verbatim) for the task's current review round: security, validity, coverage (vs the task's brief), or refuter (the adversarial seat, spawned with 'this code has a bug; find it' — a fail means it narrated a concrete failure, a pass means it tried and could not). Review starts once the task is green and the current code has a passing drift_check.",
	}, h.reviewReport)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_consolidate",
		Description: "Record the consolidator seat's output for the current round: after every required checker reported, an independent reader reads the verbatim reports (task_read returns them), applies the FP screen, and proposes the closing decision (ship|revise). review_close is refused until this is the round's last word — a stage move or any later report voids it.",
	}, h.reviewConsolidate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "verify",
		Description: "Record an observed-evidence verify run at the current stage head: the artifact was exercised at a tier — delivery (ran the whole artifact as it ships) | slice (ran the changed unit against a harness) | static (build/typecheck/suite green) | na (nothing runnable) — with verbatim evidence and a residual of what was NOT observed (human QA, prod-auth flows). A passing verify is required to ship (review_close) and to complete; a re-run at the same head supersedes.",
	}, h.verify)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_close",
		Description: "Close the current review round with a decision once every required checker reported (the review_scope roster; all four when none was declared) and the consolidator's proposal is recorded (review_consolidate): 'ship' unlocks completion, 'revise' means another round of changes (and a fresh review round after). Two optional fields record the round's CONTEXT for the rounds after it, and neither gates anything: termination_rule sets the severity floor every later review_scope and task_read echoes (sticky — omitting it keeps the rule already on record), and round_commit records the lane commit you made for this round so the next round's review_scope can steer you to declare the delta instead of the cumulative diff. mago never runs git and never verifies the hash.",
	}, h.reviewClose)

	// The findings surface. finding_record's description and InputSchema are both
	// composed in its own file (findingRecordDescription, findingRecordSchema) for
	// the same reason task_read's are: `seat` and `class` are enums, which a
	// jsonschema tag cannot express, and a guessed class would hollow out the
	// triage vocabulary the description exists to teach.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "finding_record",
		Description: findingRecordDescription(),
		InputSchema: findingRecordSchema(),
	}, h.findingRecord)

	mcp.AddTool(server, &mcp.Tool{
		Name: "finding_resolve",
		Description: "Close one finding with the EVIDENCE that closed it, never a bare status flip: status resolved (the failure is gone) or withdrawn (it was not a real failure after all), plus a `resolution` naming what closed it — a task id, a commit subject, or the stated reason for withdrawal. " +
			"An empty resolution is refused for BOTH statuses (a DB CHECK says the same), and resolved_by_task records the task that closed it. The close is WRITE-ONCE: a second resolve is refused, and a later better account of the close is appended with finding_correct, never written over it. " +
			"mago is git-blind: a commit subject is text you pass, never something the server looks up. Works regardless of the task's status — a carried note is usually closed long after its task shipped.",
	}, h.findingResolve)

	// finding_correct's description AND InputSchema are composed in its own file
	// (findingCorrectDescription, findingCorrectSchema): both name the seat
	// vocabulary, which has to be the shared list joined rather than a
	// hand-copied one — the field-level copy going stale was round 1's
	// finding 74.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "finding_correct",
		Description: findingCorrectDescription(),
		InputSchema: findingCorrectSchema(),
	}, h.findingCorrect)

	// finding_list's description is composed in its own file too, for a third
	// reason: it ADVERTISES the `limit` ceilings, and an advertised ceiling has to
	// be readable by the assertion that pins it to the constants that enforce it.
	// A literal here is readable by nothing, which is how it said "max 200" for a
	// whole round after the ceilings changed.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "finding_list",
		Description: findingListDescription(),
	}, h.findingList)

	// The mutation-runs surface. mutation_record's description and InputSchema teach
	// the verdict vocabulary and that mago runs nothing, so it is composed in its own
	// file (mutationRecordDescription) for the same reason task_read's and
	// finding_record's are: the schema is the only documentation most agents read.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "mutation_record",
		Description: mutationRecordDescription(),
	}, h.mutationRecord)

	mcp.AddTool(server, &mcp.Tool{
		Name: "mutation_regression",
		Description: "The regression diff for one task's mutation runs: which mutants CHANGED verdict between rounds — the single most valuable question a review round can ask, because a mutant that stops being caught is a guard that silently stopped guarding. " +
			"Returns a row per mutant with its {round, verdict} sequence, `changed` (true on any verdict variance), and `direction` naming the first→last transition — caught→survived (the dangerous signal) kept distinct from survived→caught or survived→equivalent (a survivor retired by proof). The newest run per (round, mutant) is taken, so a re-run supersedes. " +
			"BOUNDED: `limit` defaults to 50 (max 200) mutant rows; `detail` defaults to lean (the verdict sequences) and full adds each run's location/edit/evidence. The reply carries `count` (rows returned) and `total` (mutants matching); when they differ the cap is declared in `issues`. " +
			"Ordered by mutant, then round — deterministic across calls, so `limit` means the same thing each time. Task-scoped; mago runs nothing, it diffs the verdicts you recorded.",
	}, h.mutationRegression)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_start",
		Description: "Open a lane for a task: compose a branch + worktree path, flip it to in_progress, and return the git 'worktree add' command plus a clickable dashboard link for its live diff. The server never runs git.",
	}, h.taskStart)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "lane_watch",
		Description: "Return the worktree, branch, dashboard link, and paste-able watch command for a task that already has an open lane.",
	}, h.laneWatch)

	return server
}
