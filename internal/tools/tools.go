// Package tools is the MCP adapter layer: each tool parses its typed input,
// calls the store, and returns a reply envelope. Every tool lives in its own
// file; NewServer below is the one place they are registered.
package tools

import (
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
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
// WHAT IT CANNOT REACH, which is the half this comment used to deny by promising
// "every echo site, including the ones not written yet":
//
//   - the PRE-HANDLER path. A value the SDK rejects against a declared
//     jsonschema never reaches a handler at all, and the reply is the SDK's own
//     validation error with the value inside it — measured at 71,841 B, the
//     identical figure cited above as the bug.
//   - the PASSTHROUGH class. Where a caller's bytes are already inside an
//     `error` string — a store constraint or driver message quoting the value,
//     surfaced through err.Error() — the echo happened before the refusal was
//     composed, and truncEcho has nothing to wrap.
//
// Both are real and neither is fixed by this constant. A reader who applies
// truncEcho at every direct site is not done; those two want a bound at the
// schema and at the error seam respectively.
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

// NewServer builds the MCP server with every tool registered. main and the
// tests both call this, so they exercise the exact same wiring. dash yields
// the dashboard base URL per call (nil means no dashboard) — lane tools omit
// their dashboard_url field when it is unavailable.
//
// To add a tool: create a new file with its method on *handlers, then add one
// AddTool line here.
func NewServer(st *store.Store, dash DashEnsurer) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "mago-mcp",
		Version: "0.6.0",
	}, nil)

	h := &handlers{store: st, dash: dash}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "ping",
		Description: `Health check. Returns "pong" to confirm the server is alive.`,
	}, h.ping)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_create",
		Description: "Create a new task (status 'pending'). Pass the initial ask or ticket text as 'brief' — the coverage checker reviews the implementation against it at close.",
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
		Description: "List all tasks, optionally filtered by status: a lean row per task (task_id, name, subject, status, stage). " +
			"Pass lane:true to add each OPEN lane's branch, worktree_path, watch_command and dashboard_url (~472 bytes per open lane). Lane fields ride ONLY on open lanes — in_progress with a worktree — of which there is a handful at once, not one per completed task, so even unfiltered the list stays bounded; a status filter narrows it further. " +
			"No row cap: every matching task is always returned, and any cap ever applied would be declared in `issues`.",
	}, h.taskList)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_update",
		Description: "Update a task's subject and/or status by id. Omitted fields are left unchanged. Completing a task requires stage 'green' plus a shipped review round — see task_advance and review_close.",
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
		Name:        "dispatch_close",
		Description: "Close a dispatch (by the id dispatch_open returned) on the completion wake-up, clearing its dashboard 'agent running' chip. A handle opened with the dispatch survives the close (it becomes 'parked' — resumable), so a later resume can still reach the agent. Works regardless of the task's status, so a late wake-up can clear a dangling chip. Not-found if already closed or unknown.",
	}, h.dispatchClose)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "dispatch_list",
		Description: "Read dispatches back with their agent handle and identity — the post-compaction recovery read. A lead that lost its context uses it to resume a previously spawned subagent: pass task_id for one task's dispatches (omit for every task's), state=running (still open), parked (closed but resumable — a handle was kept), or all (the default). The reply carries {id, task_id, label, handle, started_at, ended_at} per row plus count/total, and declares any cap in `issues`.",
	}, h.dispatchList)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "task_advance",
		Description: "Advance a task's stage with evidence: plan → design (the investigation: root cause, alternatives, chosen approach, class sweep) → red (failing tests written and run) → green (tests pass) → red (next cycle). Completion is gated on green plus a shipped review round.",
	}, h.taskAdvance)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "drift_check",
		Description: "Record the cheap post-green drift check (criteria coverage vs the brief, scope, test fidelity) at the current stage head. A pass unlocks review_report; a re-run at the same head supersedes.",
	}, h.driftCheck)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_scope",
		Description: "Declare the lane diff's shape (verbatim `git diff --numstat --no-renames` output; optionally the matching `git diff --name-status --no-renames` as name_status) and get back the derived checker roster for the round: docs-only → coverage; small code diff → security + validity; additions-only code diff proven by name_status → validity + coverage (leaf); else all three. Recorded at the current stage head; no declaration means the full roster.",
	}, h.reviewScope)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_report",
		Description: "Record one checker's review report (verbatim) for the task's current review round: security, validity, or coverage (vs the task's brief). Review starts once the task is green and the current code has a passing drift_check.",
	}, h.reviewReport)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_consolidate",
		Description: "Record the consolidator seat's output for the current round: after every required checker reported, a fourth agent reads the verbatim reports (task_read returns them), applies the FP screen, and proposes the closing decision (ship|revise). review_close is refused until this is the round's last word — a stage move or any later report voids it.",
	}, h.reviewConsolidate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "verify",
		Description: "Record an observed-evidence verify run at the current stage head: the artifact was exercised at a tier — delivery (ran the whole artifact as it ships) | slice (ran the changed unit against a harness) | static (build/typecheck/suite green) | na (nothing runnable) — with verbatim evidence and a residual of what was NOT observed (human QA, prod-auth flows). A passing verify is required to ship (review_close) and to complete; a re-run at the same head supersedes.",
	}, h.verify)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "review_close",
		Description: "Close the current review round with a decision once every required checker reported (the review_scope roster; all three when none was declared) and the consolidator's proposal is recorded (review_consolidate): 'ship' unlocks completion, 'revise' means another round of changes (and a fresh review round after).",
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
			"An empty resolution is refused for BOTH statuses (a DB CHECK says the same), and resolved_by_task records the task that closed it. " +
			"mago is git-blind: a commit subject is text you pass, never something the server looks up. Works regardless of the task's status — a carried note is usually closed long after its task shipped.",
	}, h.findingResolve)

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
