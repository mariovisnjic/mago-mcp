package tools

import (
	"context"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskCreateInput is the argument schema for task_create. The `jsonschema` tag
// text becomes the field description the model sees when deciding how to call.
type taskCreateInput struct {
	Subject   string `json:"subject" jsonschema:"one-line description of the task"`
	Brief     string `json:"brief,omitempty" jsonschema:"the initial ask or ticket text (e.g. the Jira description) — the coverage checker reviews the implementation against this at close"`
	Name      string `json:"name,omitempty" jsonschema:"optional short obvious name (slug) for the task — derived from the subject when omitted; normalized to lowercase-hyphen either way"`
	Repo      string `json:"repo,omitempty" jsonschema:"optional absolute path to the target git repository — stored so /tasks shows the task's project even while it is still pending (before a lane exists); omit for none"`
	RiskClass string `json:"risk_class,omitempty" jsonschema:"optional risk class: concurrent | destructive | pure. concurrent or destructive makes task_advance(to_stage='design') REQUIRE a state/interleaving-matrix section in the evidence, opened by a heading LINE in one of three shapes: a markdown heading whose text contains 'matrix' ('## State matrix'); a 'LABEL: content' line with 'matrix' before the first colon ('STATE MATRIX: winner x loser x latch'); or a bare ALL-CAPS label ending the line ('INTERLEAVING MATRIX (3 x 2 x 2)'). Ordinary prose does not count. pure records that the question was asked and answered; omit for unset. pure and unset gate nothing"`
}

// cleanRiskClassArg validates a caller-supplied risk class. Shared by task_create
// and task_update, the way cleanRepoArg (lane.go) is shared by the tools that
// write repo_path — one vocabulary, so the two entry points cannot disagree about
// what is storable.
//
// "" is accepted and means UNSET — omitted at create, "clear it" at update. It is
// deliberately absent from store.ValidRiskClasses (see riskclass.go): "" is the
// absence of a class, not a fourth choice, so it is handled here in the callers
// rather than listed as an option the model might pick.
func cleanRiskClassArg(raw string) (riskClass string, ok bool) {
	rc := strings.TrimSpace(raw)
	if rc == "" {
		return "", true
	}
	return rc, store.IsValidRiskClass(rc)
}

// riskClassRefusal is the shared refusal for an unknown risk class: it NAMES the
// legal values, which is the whole reason the Go mirror exists in front of the
// column CHECK (store.go's ValidStatuses comment).
//
// ENTRY-POINT-AWARE, because "omit it" means two different things and a single
// wording is wrong at one of the two tools: at task_create an omitted field
// leaves the task UNSET, while at task_update it leaves the existing class
// UNCHANGED — so a caller told to "omit it for unset" at task_update would be
// told to do the one thing that cannot unset anything. `tool` is the caller's own
// name, so the hint speaks about the call actually being made.
func riskClassRefusal(tool, raw string) reply.Envelope {
	clear := "omit it to leave this task unclassified"
	if tool == "task_update" {
		clear = "pass risk_class=\"\" to CLEAR the class — omitting the field leaves whatever is already there unchanged"
	}
	return reply.Fail(
		"invalid-argument",
		"use one of: "+strings.Join(store.ValidRiskClasses, ", ")+" — or "+clear+
			". pure and unset gate nothing; concurrent and destructive require a matrix section in the design evidence",
		"unknown risk class: "+truncEcho(strings.TrimSpace(raw)),
	)
}

// taskCreate validates the subject, inserts the task, and returns its id.
func (h *handlers) taskCreate(ctx context.Context, _ *mcp.CallToolRequest, in taskCreateInput) (*mcp.CallToolResult, any, error) {
	subject := strings.TrimSpace(in.Subject)
	if subject == "" {
		return reply.Emit(reply.Fail("invalid-argument", "call task_create again with a non-empty subject", "subject is required"))
	}
	if tooLong(subject) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the subject to one line — details belong in brief", "subject exceeds the 64KB limit"))
	}
	brief := strings.TrimSpace(in.Brief)
	if tooLong(brief) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the brief under 64KB — the ticket text, not its attachments", "brief exceeds the 64KB limit"))
	}
	name := strings.TrimSpace(in.Name)
	if tooLong(name) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the name short — it is a slug, capped to 25 chars after derivation", "name exceeds the 64KB limit"))
	}
	// repo is the task's TARGET repo, stored in repo_path so /tasks shows its
	// project while it is still pending (task 113). Validated like task_start's
	// repo_path — absolute, canonicalised with filepath.Clean — but not stat'd:
	// this records an intended target that need not exist on disk yet. Omitted
	// (blank) stores '' (no repo), exactly as before this field existed.
	repo, ok := cleanRepoArg(in.Repo)
	if !ok {
		return reply.Emit(reply.Fail("invalid-argument", "pass repo as an absolute path to the target git repo, or omit it", "repo must be an absolute path"))
	}
	// risk_class is the task's optional risk class (task 145). Validated against
	// the Go mirror of the column CHECK so the caller gets the legal values named
	// rather than a raw constraint error; blank stores '' (unset), which is what
	// every task carried before this field existed and what gates nothing.
	riskClass, ok := cleanRiskClassArg(in.RiskClass)
	if !ok {
		return reply.Emit(riskClassRefusal("task_create", in.RiskClass))
	}

	task, err := h.store.CreateTask(ctx, subject, brief, name, repo, riskClass)
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	env := reply.Envelope{
		"task_id": task.ID,
		"subject": task.Subject,
		"name":    task.DisplayName(),
		"status":  task.Status,
		"stage":   task.Stage,
	}
	if task.Brief != "" {
		env["brief"] = task.Brief
	}
	// Echo the stored repo back so the caller can confirm what landed (the
	// project /tasks will show); omitted when none was given, like task_start.
	if task.RepoPath != "" {
		env["repo_path"] = task.RepoPath
	}
	// Echo the class back so the caller can confirm what it committed to — a
	// concurrent or destructive task now owes a matrix section at its design
	// advance. Omitted when unset, so an unclassed create's reply is byte-for-byte
	// what it was before this field existed.
	if task.RiskClass != "" {
		env["risk_class"] = task.RiskClass
	}
	// The dashboard link rides along from the very first call as the
	// machine-readable fallback — its human home is the status line
	// (/statusline), so the hint must not steer it into chat. When the
	// dashboard cannot be ensured the reply says so — a silently missing
	// link is exactly the failure mode this field exists to prevent.
	next := "open a lane with task_start — the enforced first step; it returns the worktree command, and the lane link appears in the status line (dashboard_url is the fallback — don't repeat it in chat). Then task_advance to 'design' with the investigation"
	if base := h.dashBase(); base != "" {
		env["dashboard_url"] = base
	} else {
		env["issues"] = []string{"dashboard unavailable — dashboard_url omitted; check the mago server logs"}
		next = "open a lane with task_start — the enforced first step (the dashboard link is unavailable right now). Then task_advance to 'design' with the investigation"
	}
	return reply.Emit(reply.OK(next, env))
}
