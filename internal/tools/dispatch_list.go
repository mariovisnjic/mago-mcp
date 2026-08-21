package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dispatch_list's row cap, modeled on finding_list. A dispatch row is small
// (label ≤ 200 bytes, handle ≤ 512), so the whole matching set is read and
// capped in Go rather than at the SQL level — but the cap still ANNOUNCES
// itself (total beside count, issues naming the gap) so no row is ever dropped
// silently. A task spawns ~7-9 agents, so the default clears any single task
// and the ceiling clears a healthy cross-task read.
const (
	defaultDispatchLimit = 50
	maxDispatchLimit     = 200

	// maxDispatchLabelGroups bounds the per-seat breakdown. A real task produces
	// 6-9 buckets (task 139's 26 dispatches fold to 6), so this never trips
	// legitimate work — it is a runaway backstop of the same shape as
	// maxOpenDispatches, and for a measured reason: the label is free text up to
	// 200 bytes and a task's dispatch count is unbounded, so 500 distinct labels
	// marshal to ~206 KB, 6.3x the 32 KiB reply ceiling. Past that, reply.Emit
	// would replace the WHOLE totals block with totals_bytes and the reader would
	// get nothing at all. Capped, the folded tail is still accounted for in
	// by_label_other, so the cap is a fold rather than a truncation.
	maxDispatchLabelGroups = 20
)

// unlabeledDispatchGroup is the bucket for a label that folds to nothing.
// dispatch_open refuses an empty label, and 0017_dispatch.sql puts no CHECK on
// the column, so this is reachable only by a row written around the tool or a
// label that is nothing but a round marker ("#2"). Named rather than empty, so
// it cannot be mistaken for a missing field.
const unlabeledDispatchGroup = "(unlabeled)"

// dispatchGroupKey folds a dispatch label to its SEAT, which is what the
// per-label totals have to be keyed on for the question they answer — "which
// seat earns its keep" is per-seat (does the refuter pay for itself? does
// security find anything solo?), so the bucket key is the WHOLE label and not
// the text before the first ':'. That colon-prefix rule was the original brief's
// suggestion and it is withdrawn: on the store's real vocabulary it collapses
// review:security, review:validity, review:coverage and review:refuter into one
// `review` bucket, erasing the only distinction the task exists to make.
//
// Only a TRAILING round marker is stripped, in the two dialects the store
// actually holds (read off 119 live labels across tasks 92/93/114/116/135-139):
//
//	"review:security#3"   -> "review:security"   (task 139, dispatches 691-710)
//	"review:coverage-r2"  -> "review:coverage"   (task 92,  dispatches 431-440)
//
// Both clauses apply the SAME two conditions, and they have to: the marker must
// sit at the TAIL, and what follows it must be all DIGITS. That is what keeps
// "tdd-red" whole (no digits) and "revise-r3-tests" its own bucket (not the
// tail), and an under-fold shows up as one extra row, never as a wrong sum — so
// the rule fails in the direction that cannot mislead.
//
// Round 2 made the '#' clause obey them too. It used to cut at the FIRST '#'
// unconditionally, which contradicted this comment and collapsed
// "review#security" and "review#validity" into one `review` bucket — verbatim
// the seat-erasing failure the colon-prefix rule was withdrawn for. Live data
// never exercised it (every '#' label on all 744 rows is a pure trailing
// "#<digits>"), but the rule is judged on its operative contract, not on
// prevalence. Tail-anchored means the LAST marker is the one stripped, so
// "a#1#2" folds to "a#1", exactly as LastIndex already did for '-r'.
func dispatchGroupKey(label string) string {
	s := strings.TrimSpace(label)
	if i := strings.LastIndexByte(s, '#'); i >= 0 && allDigits(s[i+1:]) {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "-r"); i >= 0 && allDigits(s[i+2:]) {
		s = s[:i]
	}
	if s = strings.TrimSpace(s); s == "" {
		return unlabeledDispatchGroup
	}
	return s
}

// allDigits reports whether s is one or more ASCII digits. Empty is false — a
// bare "-r" suffix is not a round marker.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// dispatchLabelTotals is one seat's subtotal. Each sum is paired with the count
// of rows that carried NO value for it, so a bucket can never present a partial
// sum as a complete one — the same contract the top-level block keeps.
type dispatchLabelTotals struct {
	Label             string `json:"label"`
	Dispatches        int    `json:"dispatches"`
	Tokens            int64  `json:"tokens"`
	TokensMissing     int    `json:"tokens_missing"`
	DurationMS        int64  `json:"duration_ms"`
	DurationMSMissing int    `json:"duration_ms_missing"`
}

// dispatchOtherTotals is the folded tail past maxDispatchLabelGroups. It is a
// SEPARATE key rather than a synthetic "(other)" row inside by_label, because a
// synthetic label could collide with a real one and a reader summing the array
// would then double-count it.
type dispatchOtherTotals struct {
	Labels            int   `json:"labels"`
	Dispatches        int   `json:"dispatches"`
	Tokens            int64 `json:"tokens"`
	TokensMissing     int   `json:"tokens_missing"`
	DurationMS        int64 `json:"duration_ms"`
	DurationMSMissing int   `json:"duration_ms_missing"`
}

// dispatchTotals is the per-task cost summary — the retro read. Every sum is
// accompanied by the number of rows that had nothing to contribute, which is the
// whole no-silent-undercount contract: `tokens` is the sum over
// (dispatches - tokens_missing) rows, and both numbers are on the page.
type dispatchTotals struct {
	Dispatches        int                   `json:"dispatches"`
	Tokens            int64                 `json:"tokens"`
	TokensMissing     int                   `json:"tokens_missing"`
	DurationMS        int64                 `json:"duration_ms"`
	DurationMSMissing int                   `json:"duration_ms_missing"`
	ByLabel           []dispatchLabelTotals `json:"by_label"`
	ByLabelOther      *dispatchOtherTotals  `json:"by_label_other,omitempty"`
}

// dispatchTotalsOf aggregates the WHOLE matching set — deliberately not the
// returned page. dispatch_list already reads every matching row before capping
// in Go, so the totals cost no extra query, and computing them over `rows`
// instead would make the same task report different numbers depending on the
// caller's `limit`: an undercount with nothing declaring it, which is exactly
// what acceptance criterion 2 forbids. (mutation_regression's changedCount is
// computed over its page; this deliberately diverges, because there the scalar
// rides beside count/total as a property of what came back, and here the block
// claims to describe the task.)
//
// The aggregate is derived HERE rather than left to the reader for the reason
// mutation_regression states about its own diff: a design that stores rows and
// leaves the arithmetic to the caller has not delivered the feature. Grouping in
// Go rather than SQL keeps the fold rule (a string operation) in one place and
// guarantees the totals describe precisely the rows the filter selected.
func dispatchTotalsOf(rows []store.Dispatch) dispatchTotals {
	tot := dispatchTotals{Dispatches: len(rows)}
	groups := map[string]*dispatchLabelTotals{}
	for _, d := range rows {
		key := dispatchGroupKey(d.Label)
		g := groups[key]
		if g == nil {
			g = &dispatchLabelTotals{Label: key}
			groups[key] = g
		}
		g.Dispatches++
		// nil is NOT zero: a reported value joins the sum, an absence joins the
		// count. SQL's SUM() would skip the NULLs and report only the first half.
		if d.Tokens != nil {
			g.Tokens += *d.Tokens
			tot.Tokens += *d.Tokens
		} else {
			g.TokensMissing++
			tot.TokensMissing++
		}
		if d.DurationMS != nil {
			g.DurationMS += *d.DurationMS
			tot.DurationMS += *d.DurationMS
		} else {
			g.DurationMSMissing++
			tot.DurationMSMissing++
		}
	}

	buckets := make([]dispatchLabelTotals, 0, len(groups))
	for _, g := range groups {
		buckets = append(buckets, *g)
	}
	// TOKEN-ranked, then by row count, then by label. The axis is named here and
	// everywhere the order is advertised, because "costliest" on its own is a
	// claim this comparator does not make: duration is not an input to it, so on
	// a scope where seats reported only wall-clock the "costliest" bucket is
	// simply the alphabetically-first one. Ranking on tokens is the right default
	// — it is the axis the retro question was posed in — but the reply must not
	// promise more than it sorts on.
	//
	// Tokens and milliseconds are incommensurable and nothing here may add them
	// into one score; a duration fallback would have to be a separate ordering,
	// not a blended one.
	//
	// The third key is what makes the order TOTAL — map iteration is randomised,
	// so any pair left tied would reorder between two identical calls.
	sort.Slice(buckets, func(i, j int) bool {
		a, b := buckets[i], buckets[j]
		if a.Tokens != b.Tokens {
			return a.Tokens > b.Tokens
		}
		if a.Dispatches != b.Dispatches {
			return a.Dispatches > b.Dispatches
		}
		return a.Label < b.Label
	})

	if len(buckets) > maxDispatchLabelGroups {
		other := dispatchOtherTotals{}
		for _, b := range buckets[maxDispatchLabelGroups:] {
			other.Labels++
			other.Dispatches += b.Dispatches
			other.Tokens += b.Tokens
			other.TokensMissing += b.TokensMissing
			other.DurationMS += b.DurationMS
			other.DurationMSMissing += b.DurationMSMissing
		}
		buckets = buckets[:maxDispatchLabelGroups]
		tot.ByLabelOther = &other
	}
	tot.ByLabel = buckets
	return tot
}

// dispatchListInput is the argument schema for dispatch_list. Every field is
// optional: no task_id reads every task's dispatches (task 87 item 1's
// cross-task "which of my agents survived?" query), bounded by the limit.
type dispatchListInput struct {
	TaskID int64  `json:"task_id,omitempty" jsonschema:"scope to one task's dispatches; omit for every task's — the cross-task which-agents-survived query. Passing it also adds the totals cost block for that task."`
	State  string `json:"state,omitempty" jsonschema:"running (still open) | parked (closed but a handle was kept — resumable) | all (the default — every dispatch)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max rows to return (default 50, ceiling 200); when more match, total says how many and issues names the cap. It bounds the ROWS only — the totals block always covers the whole scope."`
}

// dispatchList reads dispatches back with their handle and identity — the
// post-compaction recovery read. A cold lead calls it to see which agents it
// spawned (state=running) and which are still resumable (state=parked); the
// handle plus task/label/started_at is enough to wake the right one.
//
// Scoped to one task it is also the RETRO read: the totals block turns the rows
// into per-seat cost, which is the question ("which seat earns its keep") that
// was previously answerable only by re-reading a session transcript.
func (h *handlers) dispatchList(ctx context.Context, _ *mcp.CallToolRequest, in dispatchListInput) (*mcp.CallToolResult, any, error) {
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = store.DispatchAll
	}
	if state != store.DispatchRunning && state != store.DispatchParked && state != store.DispatchAll {
		return reply.Emit(reply.Fail("invalid-argument",
			"use state running, parked, or all (the default)",
			"unknown state: "+truncEcho(state)))
	}

	limit := in.Limit
	if limit == 0 {
		limit = defaultDispatchLimit
	}
	if limit < 0 || limit > maxDispatchLimit {
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("pass a limit between 1 and %d, or omit it for %d", maxDispatchLimit, defaultDispatchLimit),
			fmt.Sprintf("limit out of range: %d", limit)))
	}

	all, err := h.store.ListDispatches(ctx, store.DispatchFilter{TaskID: in.TaskID, State: state})
	if err != nil {
		return reply.Emit(dbFail(err))
	}
	total := len(all)
	rows := all
	if total > limit {
		rows = all[:limit]
	}
	// The byte trim (task 157, AC4): every field on a dispatch row is already
	// bounded (label <= maxLabelBytes, handle <= maxHandleBytes), but the ROW
	// COUNT is not, so a realistic page still blows the reply ceiling — 200
	// max-size rows measure ~190 KB, 6.6x over. trimPageToBudget is
	// finding_list's own helper (finding_list.go:52), reused verbatim; no dead-
	// end note is needed here the way finding_list's and task_list's own do,
	// because no single dispatch row can alone exceed the budget.
	rows = trimPageToBudget(rows)
	count := len(rows)

	// The block is per-TASK or it is nothing: summed across tasks it answers no
	// question anybody asks, and the label variety of an unscoped read is
	// unbounded. Computed over `all`, never `rows`.
	scoped := in.TaskID != 0
	var tot dispatchTotals
	if scoped {
		tot = dispatchTotalsOf(all)
	}

	next := fmt.Sprintf("%d of %d %s dispatch(es)", count, total, state)
	if total == 0 {
		next = "no " + state + " dispatches in this scope"
	}
	// `next` is what the caller routes on, so it summarises BOTH cost axes — one
	// clause per axis that has anything to report. Summarising only tokens made
	// the reply deny data it was carrying: on a duration-only scope it said "no
	// row in this scope reported tokens", which is true of tokens and the only
	// thing it said, while totals.duration_ms sat correct in the same envelope.
	// An axis nobody reported contributes no clause rather than a denial; when
	// neither did, that is stated once.
	if scoped && tot.Dispatches > 0 {
		clauses := []string{}
		if n := tot.Dispatches - tot.TokensMissing; n > 0 {
			clauses = append(clauses, fmt.Sprintf("%d tokens over %d of %d row(s)", tot.Tokens, n, tot.Dispatches))
		}
		if n := tot.Dispatches - tot.DurationMSMissing; n > 0 {
			clauses = append(clauses, fmt.Sprintf("%d ms duration over %d of %d row(s)", tot.DurationMS, n, tot.Dispatches))
		}
		if len(clauses) == 0 {
			next += " — totals: no row in this scope reported a cost on either axis"
		} else {
			next += " — totals: " + strings.Join(clauses, "; ")
		}
	}

	env := reply.OK(next, reply.Envelope{
		"dispatches": rows,
		"count":      count,
		"total":      total,
		"state":      state,
		"limit":      limit,
	})
	if scoped {
		env["totals"] = tot
	}

	// TWO declarations can fire on one call and each owns its own true sentence,
	// so the slice is built once and APPENDED to. A second `env["issues"] = ...`
	// would discard whichever ran first — the defect finding_list.go:550-553
	// documents and this task's brief called out by name before either was
	// written.
	issues := []string{}
	// The cap declares itself: the caller can always tell what it did NOT get and
	// what to do about it. Ordered by id, so the dropped rows are the newest tail.
	if total > count {
		issues = append(issues, fmt.Sprintf(
			"%d of %d dispatches returned — capped at limit=%d, and the %d left out are the TAIL of the id order. "+
				"Raise `limit` (max %d), or scope by task_id/state to narrow the set.",
			count, total, limit, total-count, maxDispatchLimit))
	}
	// And so does a partial sum. Fired on EITHER column being short, because
	// either one alone makes its own total a subset — a scope where every row
	// reported tokens but none reported a duration would otherwise ship a silent
	// undercount in duration_ms.
	if scoped && (tot.TokensMissing > 0 || tot.DurationMSMissing > 0) {
		note := fmt.Sprintf(
			"totals cover the WHOLE scope of this read (task %d, state=%s: %d dispatch(es)), not just the %d row(s) "+
				"returned — but not every row reported a cost: %d carry no `tokens` (so `totals.tokens` sums %d row(s)) "+
				"and %d carry no `duration_ms` (so `totals.duration_ms` sums %d). ",
			in.TaskID, state, tot.Dispatches, count,
			tot.TokensMissing, tot.Dispatches-tot.TokensMissing,
			tot.DurationMSMissing, tot.Dispatches-tot.DurationMSMissing)
		// WHICH sentence is true depends on what is actually in the scope, so it is
		// derived from the rows rather than from the `state` argument alone. A
		// still-running dispatch cannot carry a cost — only the close records one —
		// so diagnosing it as "closed without the field" sends the lead hunting for
		// a value that was never due. state=all is the DEFAULT, which makes a mixed
		// running/closed scope the ordinary mid-task read, not an edge case.
		running := 0
		for _, d := range all {
			if d.EndedAt == nil {
				running++
			}
		}
		switch {
		case running == tot.Dispatches:
			note += "Every row here is still RUNNING, and only dispatch_close records a cost — so a full " +
				"missing-count is the STATE, not a gap in the record. Read state=parked or state=all for closed rows."
		case running > 0:
			note += fmt.Sprintf("%d of these are still RUNNING and cannot carry a cost yet — only dispatch_close "+
				"records one, so that part of the gap is the state rather than a lost value. For the closed rows, a "+
				"close that omitted the field (or predates it) reports NONE — which is not a zero, and is counted "+
				"rather than summed.", running)
		default:
			note += "Every row here is CLOSED, so each gap is a close that omitted the field, or one predating it: " +
				"it reports NONE — which is not a zero, and is counted rather than summed. Pass tokens/duration_ms " +
				"on dispatch_close to close the gap."
		}
		issues = append(issues, note)
	}
	// And the bucket fold, which is a third independent fact about this reply.
	if tot.ByLabelOther != nil {
		issues = append(issues, fmt.Sprintf(
			"totals.by_label holds the %d costliest seats BY TOKENS (the ranking does not read duration_ms, so a "+
				"seat that reported only wall-clock sorts as free); the remaining %d label(s) are FOLDED into "+
				"totals.by_label_other, not dropped — the two reconcile to the top-level totals on every field. "+
				"Scope by state, or read the rows themselves, to break the tail out.",
			maxDispatchLabelGroups, tot.ByLabelOther.Labels))
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	// dispatch_list's own truncation remedy set (task 157, AC3): `limit` only
	// — no `detail`, no `sections`, no keyset cursor. Declared so that IF
	// reply.Emit's generic structural fallback ever has to fire (a backstop;
	// the byte trim above is meant to make that unreachable in practice), it
	// names only a route this tool actually has.
	env["_remedies"] = []string{"limit"}
	return reply.Emit(env)
}
