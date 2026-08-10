// Package tools is the MCP adapter layer: each tool parses its typed input,
// calls the store, and returns a reply envelope. Every tool lives in its own
// file; NewServer below is the one place they are registered.
package tools

import (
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
			"Pass lane:true to add each open lane's branch, worktree_path, watch_command and dashboard_url — ~650 bytes more per lane, which is what pushed the full list past the client's token ceiling; unfiltered it is back above the payload that refusal came from, so pair lane:true with a status filter (status=in_progress is under 2 KB). " +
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
		Description: "Close a dispatch (by the id dispatch_open returned) on the completion wake-up, clearing its dashboard 'agent running' chip. Works regardless of the task's status, so a late wake-up can clear a dangling chip. Not-found if already closed or unknown.",
	}, h.dispatchClose)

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
