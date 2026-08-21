package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// task_list reuses trimPageToBudget VERBATIM (finding_list.go:52), which
// spends findingRowsBudget (reply.MaxReplyBytes - 4096) on the rows array —
// not a task_list-specific reserve. That shared 4 KiB is MORE than task_list
// needs: its own skeleton is smaller than finding_list's (no `detail`, no
// `repo_path`, no per-projection prose) — `ok`, `next` (a short "N of M
// task(s)" sentence plus, on a capped page, a pasteable task_list(...)
// next-page call), `issues` (at most one composed cap note, well under 1
// KiB), `count`/`total`/`limit`/`status` (a handful of scalars) and
// `next_cursor` ({after_id}, well under 64 bytes) measure comfortably under
// 2 KiB at their largest — so the shared reserve, sized for finding_list's
// heavier skeleton, leaves task_list with margin to spare rather than being
// too tight for it.

const (
	defaultTaskLimit = 200
	maxTaskLimit     = 500

	// The bare call — task_list(), no `limit` at all — must never be refused,
	// so the default has to be legal at the ceiling: 1 <= default <= max.
	// Compile-time, because it is a property of the constants, not of a run —
	// mirrors finding_list's own default-legality guard.
	_ = uint(maxTaskLimit - defaultTaskLimit)
	_ = uint(defaultTaskLimit - 1)
)

// taskListInput is the argument schema for task_list. Every field is
// optional: an empty Status means "all tasks", Lane false means the lean row,
// Limit 0 means the default page size, and AfterID 0 means "from the start".
type taskListInput struct {
	Status string `json:"status,omitempty" jsonschema:"optional filter: only tasks with this status (pending|in_progress|completed|abandoned); omit for all"`
	Lane   bool   `json:"lane,omitempty" jsonschema:"add each open lane's branch, worktree_path, watch_command and dashboard_url to its row; omit for the lean row (task_id, name, subject, status, stage)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max rows to return (default 200; ceiling 500); when more match, total says how many and issues says what is reachable and what is not"`
	// The keyset cursor. When total > count the reply hands back next_cursor =
	// {after_id} (the last returned row's id — task_list's own order, ORDER BY
	// id, is already a total order on the primary key, so ONE column is the
	// whole anchor, unlike finding_list's composite (task_id, id)). Pass it
	// back to read the next page.
	AfterID int64 `json:"after_id,omitempty" jsonschema:"keyset cursor: pass back next_cursor.after_id from a capped reply to read the next page"`
}

// taskListRemedies is task_list's own truncation remedy set (task 157, AC3):
// it has `limit` and a keyset cursor, and NEITHER `detail` nor `sections` —
// those belong to finding_list and task_read respectively. Declared on every
// reply.Emit call below so that IF the generic structural fallback in
// reply.Emit ever has to fire (a backstop; the byte trim above is meant to
// make that unreachable in practice), it names only routes this tool
// actually has.
var taskListRemedies = []string{"limit", "cursor"}

// taskList returns tasks matching the filter, bounded by `limit` and a
// keyset cursor on id, with the page trimmed to the reply byte budget AFTER
// lane decoration — a lane:true row is far heavier than a lean one, so the
// trim has to see the rows as actually built, not a fixed row-count
// estimate.
func (h *handlers) taskList(ctx context.Context, _ *mcp.CallToolRequest, in taskListInput) (*mcp.CallToolResult, any, error) {
	status := strings.TrimSpace(in.Status)
	if status != "" && !store.IsValidStatus(status) {
		return reply.Emit(reply.Fail(
			"invalid-argument",
			"use one of: "+strings.Join(store.ValidStatuses, ", ")+" (or omit for all)",
			"unknown status: "+truncEcho(status),
		))
	}

	if in.AfterID < 0 {
		return reply.Emit(reply.Fail("invalid-argument",
			"after_id is the keyset cursor a capped reply hands back — pass it as a non-negative id, or omit it",
			fmt.Sprintf("cursor id must be non-negative: after_id=%d", in.AfterID)))
	}

	limit := in.Limit
	if limit == 0 {
		limit = defaultTaskLimit
	}
	if limit < 0 || limit > maxTaskLimit {
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("pass a limit between 1 and %d, or omit it for %d", maxTaskLimit, defaultTaskLimit),
			fmt.Sprintf("limit out of range: %d", limit)))
	}

	filter := store.TaskFilter{Status: status, AfterID: in.AfterID, Limit: limit}
	tasks, total, err := h.store.ListTasksFiltered(ctx, filter)
	if err != nil {
		return reply.Emit(dbFail(err))
	}
	fetched := len(tasks)

	// Project each task to a lean summary row. The lane fields ride along only
	// when asked for: watch_command alone is a ~250-byte shell one-liner that is
	// a pure function of worktree_path (lane.go), so shipping the four of them
	// per row is what pushed the full list past the client's token ceiling.
	dashBase := ""
	if in.Lane {
		dashBase = h.dashBase()
	}
	items := make([]reply.Envelope, 0, fetched)
	for _, t := range tasks {
		item := reply.Envelope{
			"task_id": t.ID,
			"subject": t.Subject,
			"name":    t.DisplayName(),
			"status":  t.Status,
			"stage":   t.Stage,
		}
		// The risk class rides the LEAN row: it is one short word, and which tasks
		// are concurrent or destructive is exactly what a lead scanning the list
		// wants to see. Not behind `lane` — a class is independent of whether a lane
		// was ever opened — and omitted when unset, so an unclassed task's row costs
		// precisely what it cost before this field existed.
		if t.RiskClass != "" {
			item["risk_class"] = t.RiskClass
		}
		if in.Lane && t.LaneOpen() {
			item["branch"] = t.Branch
			item["worktree_path"] = t.WorktreePath
			item["watch_command"] = watchCommand(t.WorktreePath)
			if u := laneURL(dashBase, t.ID); u != "" {
				item["dashboard_url"] = u
			}
		}
		items = append(items, item)
	}

	// The byte trim, run AFTER lane decoration (task 92's finding_list
	// precedent — findingRowsBudget's own comment says why: only the handler
	// knows the anchor, and it has to move WITH the cut). trimPageToBudget is
	// finding_list's own helper, reused verbatim (finding_list.go).
	kept := trimPageToBudget(items)
	count := len(kept)

	issues := []string{}
	switch {
	case count < fetched && count > 0:
		note := fmt.Sprintf(
			"tasks truncated to the first %d of the %d rows `limit` allowed — the full page would exceed "+
				"the %d-byte reply ceiling. Nothing is unreachable: the keyset cursor anchors on the last row "+
				"RETURNED, so page the tail with the next-page call in `next`, or lower `limit`",
			count, fetched, reply.MaxReplyBytes)
		if total > fetched {
			note += fmt.Sprintf("; beyond this page, %d more rows match the filter (total %d)", total-fetched, total)
		}
		issues = append(issues, note)
	case count < fetched:
		// count == 0: the FIRST fetched row alone exceeds the budget — a legal
		// 64 KB subject does it (task_create.go's tooLong check is the only
		// bound on it). Names the blocking row and offers the caller-elected
		// skip, the same shape finding_list's own dead end takes
		// (finding_list.go:608-641) — no next_cursor here: paging past an
		// undelivered row is the caller's explicit choice, never silent.
		block := tasks[0]
		note := fmt.Sprintf(
			"no rows returned: the first matching task alone would exceed the %d-byte reply ceiling. The "+
				"blocking row is task %d (subject_bytes=%d), stored intact. Past it: ELECT to skip it — "+
				"re-issue this read with after_id=%d. No next_cursor rides this reply: the skip is the "+
				"caller's explicit choice, never a silent page-past.",
			reply.MaxReplyBytes, block.ID, len(block.Subject), block.ID)
		issues = append(issues, note)
	case total > count:
		// The plain `limit` cap: every fetched row survived the byte trim, but
		// `limit` left further matching rows unfetched.
		issues = append(issues, fmt.Sprintf(
			"%d of %d matching tasks returned — capped at limit=%d, and the %d left out are the TAIL of the "+
				"stated order (by id), not a random sample. Raise `limit` (max %d), or page the tail with the "+
				"next-page call in `next`.",
			count, total, limit, total-count, maxTaskLimit))
	}

	var next string
	switch {
	case total == 0 && in.AfterID != 0:
		// A cursor was supplied: ListTasksFiltered's total is scoped to `id >
		// after_id` (store.go's TaskFilter.where ANDs the cursor into the same
		// COUNT(*) as the status filter), so total==0 here cannot distinguish
		// "the filter matched nothing at all" from "the cursor walked past a
		// non-empty matching set" without another query (task 157, AC2 round
		// 2 — round-1's validity and refuter seats both confirmed this
		// verbatim: task_list(status=pending, after_id=3) answered "no
		// pending tasks (3 tasks total)" while every task in the store WAS
		// pending). So this branch claims no grand total at all — only what
		// is verifiably true right now: zero rows match past this cursor.
		// Applies symmetrically to the filtered and unfiltered case alike,
		// since the same flaw affects both (task_list.go's old `total == 0 &&
		// status == ""` branch hit the identical false-claim shape for a
		// cursor exhausted on an unfiltered, non-empty store).
		if status == "" {
			next = fmt.Sprintf("no more tasks after id %d", in.AfterID)
		} else {
			next = fmt.Sprintf("no more %s tasks after id %d", status, in.AfterID)
		}
	case total == 0 && status == "":
		next = "no tasks yet — create one with task_create"
	case total == 0:
		// A status filter matched nothing — but that is not the same claim as
		// "the store has no tasks at all" (task 157, AC2). Asked ONLY here,
		// when there is nothing else to report, mirroring TasksInRepo's own
		// "asked only when needed" pattern (findings.go).
		allCount, err := h.store.CountTasks(ctx)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if allCount == 0 {
			next = "no tasks yet — create one with task_create"
		} else {
			next = fmt.Sprintf("no %s tasks (%d tasks total)", status, allCount)
		}
	default:
		next = fmt.Sprintf("%d of %d task(s)", count, total)
		next += " — read one with task_read (detail=manifest first on a long task), or change one with task_update"
	}
	// `count > 0` guards the byte-trimmed-to-nothing dead end: with no row
	// delivered there is no last row to anchor a cursor on. The anchor is the
	// LAST KEPT row's id — captured after the trim, so it moves WITH the cut
	// the same way finding_list's does (findingRowsBudget's own comment).
	var lastID int64
	if count > 0 {
		lastID = kept[count-1]["task_id"].(int64)
	}
	more := total > count && count > 0
	if more {
		next += " — next page: " + nextTaskPageCall(status, in.Lane, limit, lastID)
	}

	env := reply.OK(next, reply.Envelope{
		"tasks": kept,
		"count": count,
		"total": total,
		"limit": limit,
	})
	if status != "" {
		env["status"] = status
	}
	if more {
		env["next_cursor"] = map[string]any{"after_id": lastID}
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	env["_remedies"] = taskListRemedies
	return reply.Emit(env)
}

// nextTaskPageCall renders the pasteable task_list(...) that advances the
// keyset: the same filters this call carried plus after_id anchored on the
// last returned row — mirroring finding_list's nextPageCall.
func nextTaskPageCall(status string, lane bool, limit int, afterID int64) string {
	parts := []string{}
	if status != "" {
		parts = append(parts, "status="+status)
	}
	if lane {
		parts = append(parts, "lane=true")
	}
	parts = append(parts, fmt.Sprintf("limit=%d", limit), fmt.Sprintf("after_id=%d", afterID))
	return "task_list(" + strings.Join(parts, ", ") + ")"
}
