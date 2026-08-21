// Task 157: task_list joins the bounded-reads discipline finding_list already
// has (task 92/93), and dispatch_list / mutation_regression get the byte trim
// finding_list's trimPageToBudget already models. See the task's design
// evidence for the full root-cause citations and measurements; the short
// version: task_list has no limit, no cursor, and no byte trim
// (internal/tools/task_list.go, internal/store/store.go ListTasks), so a
// populated store blows reply.Emit's 32,768-byte ceiling and the WHOLE `tasks`
// array is replaced by `tasks_bytes` — the failure mode task 92 already fixed
// once for finding_list. dispatch_list and mutation_regression row-cap but
// never byte-trim, so a realistic-sized page still blows the ceiling and loses
// every row. And the generic truncation note (reply.go's truncationNote)
// hardcodes finding_list's cursor and task_read's detail/sections as the ONLY
// remedies it ever names — wrong for a tool that has neither.
//
// This file is the POPULATED-STORE companion to the registry walks in
// tests/reply_budget_test.go (TestEveryReplyLeavingTheServerIsBounded,
// TestEveryReplyNextIsBounded): those each create exactly ONE task before
// walking every tool, so the multi-row over-budget path for task_list,
// dispatch_list and mutation_regression is never exercised there (AC5). The
// tests below populate each tool's store realistically instead, mirroring
// task 156's own choice to land its new coverage in a companion file
// (next_budget_test.go) beside reply_budget_test.go rather than editing it.
//
// RED STAGE: every test below is written against the desired POST-fix
// behavior (task_list gains `limit`/`after_id`, `total`, `next_cursor`;
// dispatch_list and mutation_regression byte-trim their pages; the
// truncation note is per-tool). None of that production code exists yet, so
// most of these fail today — some because the SDK's schema validation
// rejects `limit`/`after_id` as unknown properties on task_list (additive
// struct tags are absent, and jsonschema-go sets additionalProperties:false
// on every inferred object schema), which makes callEnvelope's JSON decode
// fail with a `t.Fatalf` naming the raw validation error; others because the
// reply is missing `total`/`next_cursor`, or because `tasks`/`dispatches`/
// `mutants` comes back absent (replaced by `<key>_bytes`) instead of present
// and non-empty. See this file's own test-by-test comments for which failure
// mode each one currently hits.
package tests

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// taskNextCursor reads task_list's keyset cursor: next_cursor = {after_id},
// ONE field — unlike finding_list's composite (after_task_id, after_id).
// task_list's natural order is `ORDER BY id` alone (store.go:787), already a
// total order on the primary key, so the cursor task_list needs is one axis
// simpler than finding_list's; see the task's design evidence for why. Absent
// (or nil) is the last-page signal, so `present` is returned rather than
// fataled on; a malformed cursor is a real defect and fatals.
func taskNextCursor(t *testing.T, env map[string]any) (afterID float64, present bool) {
	t.Helper()
	raw, ok := env["next_cursor"]
	if !ok || raw == nil {
		return 0, false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("next_cursor = %v (%T), want an object {after_id}", raw, raw)
	}
	ai, ok := m["after_id"].(float64)
	if !ok {
		t.Fatalf("next_cursor = %v, want a numeric after_id", m)
	}
	return ai, true
}

// manyPendingTasks creates n tasks, all left at status=pending, with subjects
// long enough to model a realistic row (~58 bytes, matching the task's design
// evidence's own measurement fixture) — short enough to be legal, long enough
// that the per-row cost is not a degenerate one-byte string.
func manyPendingTasks(t *testing.T, cs *mcp.ClientSession, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		env := callEnvelope(t, cs, "task_create", map[string]any{
			"subject": fmt.Sprintf("measured task subject number %d, ordinary length text", i),
			"brief":   "the ask.",
		})
		if env["ok"] != true {
			t.Fatalf("task_create %d: %v", i, env)
		}
	}
}

// ---------------------------------------------------------------------------
// AC1 — task_list gains limit + keyset cursor, with count/total, and a byte
// trim so a page always fits under the ceiling with rows intact
// ---------------------------------------------------------------------------

// TestTaskListManyRowsStaysUnderBudgetWithRowsIntact is AC1's core claim and
// the task's own headline defect, reproduced: the design evidence measured
// the practical ceiling for this row shape at ~136 rows before an
// findingRowsBudget-style reserve (32768-4096=28672) is exceeded — 300 tasks
// is safely past that under any reasonable reserve a tool this size would
// pick. Today the WHOLE `tasks` array is replaced by `tasks_bytes` (the
// finding_list failure mode task 92 already fixed once); this test asserts
// the fixed behavior instead: the reply stays under the ceiling AND `tasks`
// is present, non-empty, and smaller than `total` — a page, not a wipeout.
func TestTaskListManyRowsStaysUnderBudgetWithRowsIntact(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 300
	manyPendingTasks(t, cs, created)

	res := callRaw(t, cs, "task_list", map[string]any{})
	rj, tb := replySizes(t, res)
	if rj > tools.MaxReplyBytes {
		t.Fatalf("task_list() over %d tasks is %d B marshaled / %d B text — over the %d B ceiling even before "+
			"decoding; a bound has to hold at the transport layer, not just in the decoded shape", created, rj, tb, tools.MaxReplyBytes)
	}
	env := envelopeOf(t, res)
	if env["ok"] != true {
		t.Fatalf("task_list() not ok: %v", env)
	}

	tasks, ok := env["tasks"].([]any)
	if !ok || len(tasks) == 0 {
		t.Fatalf("task_list() tasks = %v (%T), want a NON-EMPTY array — today's defect replaces the whole array "+
			"with tasks_bytes when it overflows the ceiling, which is exactly the finding_list failure mode task 92 "+
			"already fixed once; a page must survive, not vanish", env["tasks"], env["tasks"])
	}

	total, ok := env["total"].(float64)
	if !ok {
		t.Fatalf("task_list() carries no numeric `total` — AC1 requires count/total like finding_list, so a "+
			"caller can tell a capped page from the whole answer")
	}
	if int(total) != created {
		t.Errorf("task_list() total = %v, want %d (every task the filter matches, unlimited by the page)", total, created)
	}
	count, ok := env["count"].(float64)
	if !ok || int(count) != len(tasks) {
		t.Fatalf("task_list() count = %v, want it to equal len(tasks) = %d — count is the rows actually delivered",
			env["count"], len(tasks))
	}
	if int(count) >= created {
		t.Fatalf("task_list() returned all %d tasks in one page — this test's whole premise is that %d lean rows "+
			"exceed a findingRowsBudget-style reserve and the page must be CAPPED; if it is not, the fixture no "+
			"longer proves what this test claims", int(count), created)
	}
	if _, present := env["limit"]; !present {
		t.Errorf("task_list() carries no `limit` field — AC1 requires it echoed back like finding_list's")
	}
	if _, present := taskNextCursor(t, env); !present {
		t.Errorf("task_list() capped a page (count=%v < total=%v) but carried no next_cursor — the tail past this "+
			"page has to be reachable through reads alone, the same property finding_list's keyset walk gives", count, total)
	}
}

// TestTaskListKeysetCursorReachesTheWholeTail mirrors finding_list's own
// TestFindingListPagesTheWholeTailWithoutAWrite: walk task_list by
// next_cursor.after_id until the cursor is absent, and the union of every
// page must be every task, with no id repeated and no id missing — the
// property that makes `limit` safe to lower without losing anything.
func TestTaskListKeysetCursorReachesTheWholeTail(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 300
	manyPendingTasks(t, cs, created)

	seen := map[int]bool{}
	pages := 0
	args := map[string]any{}
	for {
		env := callEnvelope(t, cs, "task_list", args)
		if env["ok"] != true {
			t.Fatalf("task_list(%v) not ok: %v — every page of a keyset walk is a legal read", args, env)
		}
		pages++
		if pages > created {
			t.Fatalf("the walk made %d calls without terminating — a cursor that never clears is an endless loop, "+
				"not a paged read", pages)
		}
		tasks, ok := env["tasks"].([]any)
		if !ok {
			t.Fatalf("task_list(%v) tasks = %v (%T), want an array on every page of the walk", args, env["tasks"], env["tasks"])
		}
		for _, row := range tasks {
			m, ok := row.(map[string]any)
			if !ok {
				t.Fatalf("task_list(%v) tasks row = %v, want an object", args, row)
			}
			id := int(num(t, m, "task_id"))
			if seen[id] {
				t.Fatalf("task_id %d was returned on two different pages — a keyset walk on id must never repeat a "+
					"row it already passed", id)
			}
			seen[id] = true
		}
		after, present := taskNextCursor(t, env)
		if !present {
			break
		}
		args = map[string]any{"after_id": after}
	}

	if len(seen) != created {
		t.Fatalf("the walk reached %d of %d tasks — the union of the pages must be every matching row, no gaps",
			len(seen), created)
	}
	for i := 1; i <= created; i++ {
		if !seen[i] {
			t.Errorf("task_id %d never appeared in any page", i)
		}
	}
}

// TestTaskListLaneTrueByteTrimAdaptsToHeavierRows pins that the byte trim
// runs AFTER lane decoration, not on the lean shape: task_list's own
// description says lane:true adds ~472 bytes per open lane, so the same row
// COUNT that fits lean will not fit once every row carries branch,
// worktree_path, watch_command and dashboard_url. The trim has to be computed
// on the ACTUAL rows built (post-enrichment), the way finding_list's
// trimPageToBudget is applied to the concrete page it fetched, not to a
// fixed row-count estimate.
func TestTaskListLaneTrueByteTrimAdaptsToHeavierRows(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 100
	manyPendingTasks(t, cs, created)
	repo := t.TempDir()
	for i := 1; i <= created; i++ {
		env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": i, "repo_path": repo})
		if env["ok"] != true {
			t.Fatalf("task_start %d: %v", i, env)
		}
	}

	lean := callEnvelope(t, cs, "task_list", map[string]any{})
	if lean["ok"] != true {
		t.Fatalf("task_list(lane=false) not ok: %v", lean)
	}
	leanRows, ok := lean["tasks"].([]any)
	if !ok || len(leanRows) == 0 {
		t.Fatalf("task_list(lane=false) tasks = %v, want a non-empty array", lean["tasks"])
	}

	resWithLane := callRaw(t, cs, "task_list", map[string]any{"lane": true})
	rj, _ := replySizes(t, resWithLane)
	if rj > tools.MaxReplyBytes {
		t.Fatalf("task_list(lane=true) over %d open lanes is %d B marshaled — over the %d B ceiling before "+
			"decoding", created, rj, tools.MaxReplyBytes)
	}
	withLane := envelopeOf(t, resWithLane)
	if withLane["ok"] != true {
		t.Fatalf("task_list(lane=true) not ok: %v", withLane)
	}
	laneRows, ok := withLane["tasks"].([]any)
	if !ok || len(laneRows) == 0 {
		t.Fatalf("task_list(lane=true) tasks = %v (%T), want a NON-EMPTY array — %d lane rows at ~472 extra "+
			"bytes each is well past the ceiling, and today's defect drops the whole array instead of trimming "+
			"it to what fits", withLane["tasks"], withLane["tasks"], created)
	}
	if len(laneRows) > len(leanRows) {
		t.Errorf("task_list(lane=true) returned %d rows, task_list(lane=false) returned %d — a HEAVIER row can "+
			"never fit MORE of them under the same byte budget", len(laneRows), len(leanRows))
	}
	first, ok := laneRows[0].(map[string]any)
	if !ok {
		t.Fatalf("task_list(lane=true) tasks[0] = %v, want an object", laneRows[0])
	}
	if _, present := first["watch_command"]; !present {
		t.Errorf("task_list(lane=true) tasks[0] carries no watch_command — the lane fields must actually ride "+
			"along on the rows that survive the trim, not just on rows the trim then drops")
	}
}

// ---------------------------------------------------------------------------
// AC2 — the empty-filtered reply distinguishes "no tasks match" from
// "no tasks yet"
// ---------------------------------------------------------------------------

// TestTaskListFilteredEmptyDistinguishesFromNoTasksYet is AC2, reproduced and
// pinned in the three shapes the design evidence's chosen approach names:
// (a) a truly empty store — no filter — keeps today's "no tasks yet" text
// unchanged (no test asserts this literal string today, but the fix must not
// disturb the one case it was always correct for); (b) a truly empty store
// WITH a status filter — also "no tasks yet", not an odd "no abandoned tasks
// (0 tasks total)"; (c) a POPULATED store where the filter matches nothing —
// the actual bug: 10 pending tasks exist and task_list(status=abandoned)
// today says "no tasks yet — create one with task_create", which is false.
// (a) and (b) already pass today (the fix must not change them); (c) is the
// one that is red today — bundled as subtests of one function so a single
// `go test` run reports the whole concern at once, per this file's own
// "which subtests are red and why" note in the final report.
func TestTaskListFilteredEmptyDistinguishesFromNoTasksYet(t *testing.T) {
	t.Parallel()

	t.Run("empty store, no filter, unchanged", func(t *testing.T) {
		t.Parallel()
		cs := newTestClient(t)
		env := callEnvelope(t, cs, "task_list", map[string]any{})
		if got, want := env["next"], "no tasks yet — create one with task_create"; got != want {
			t.Errorf("next = %q, want %q unchanged — a genuinely empty store must keep saying so", got, want)
		}
	})

	t.Run("empty store, with filter, still no tasks yet", func(t *testing.T) {
		t.Parallel()
		cs := newTestClient(t)
		env := callEnvelope(t, cs, "task_list", map[string]any{"status": "abandoned"})
		if got, want := env["next"], "no tasks yet — create one with task_create"; got != want {
			t.Errorf("next = %q, want %q — the store has ZERO tasks of any status, so \"no tasks yet\" is still "+
				"the true statement, not a manufactured \"no abandoned tasks (0 tasks total)\"", got, want)
		}
	})

	t.Run("populated store, filtered empty, names the total", func(t *testing.T) {
		t.Parallel()
		cs := newTestClient(t)
		const created = 10
		manyPendingTasks(t, cs, created)

		env := callEnvelope(t, cs, "task_list", map[string]any{"status": "abandoned"})
		if env["ok"] != true {
			t.Fatalf("task_list(status=abandoned) not ok: %v", env)
		}
		if c := num(t, env, "count"); c != 0 {
			t.Fatalf("count = %v, want 0 — every one of the %d tasks is pending, none abandoned", c, created)
		}
		next, _ := env["next"].(string)
		if next == "no tasks yet — create one with task_create" {
			t.Errorf("next = %q — %d tasks exist (all pending), so \"no tasks yet\" is FALSE; it must distinguish "+
				"an empty store from a filter that matched nothing", next, created)
		}
		if !strings.Contains(next, "abandoned") {
			t.Errorf("next = %q, want it to name the status that was filtered on (abandoned)", next)
		}
		if !strings.Contains(next, fmt.Sprintf("%d", created)) {
			t.Errorf("next = %q, want it to name the total task count (%d) so the caller can tell \"nothing "+
				"matches\" from \"nothing exists\"", next, created)
		}
	})
}

// ---------------------------------------------------------------------------
// AC2 round 2 — the "no <status> tasks (N total)" / "no tasks yet" claims
// must not fire just because a keyset cursor was walked past the end of a
// non-empty matching set. Round 1's validity AND refuter seats both
// independently found and reproduced this (consolidator-endorsed,
// review_close'd as revise): task_list.go:184-197's `total == 0` branch
// always calls the unfiltered CountTasks(ctx) and emits the false-claim text
// whenever ListTasksFiltered's CURSOR-SCOPED total is zero — but store.go's
// TaskFilter.where() ANDs `id > ?` into the SAME COUNT(*) query as the
// status filter (store.go:826-841), so "the filter genuinely matches
// nothing" and "the cursor walked past a non-empty matching set" are
// indistinguishable from that one number alone. Reproduced verbatim: 3
// pending tasks, task_list(status=pending, after_id=3) (the highest existing
// id — a fully legal argument, nothing restricts after_id to a
// server-returned value) answers "no pending tasks (3 tasks total)" while
// every task in the store IS pending.
// ---------------------------------------------------------------------------

// TestTaskListCursorExhaustedDoesNotClaimNoMatchingTasks reproduces the
// confirmed defect exactly as both round-1 seats did: FAILS today because
// task_list.go's total==0 branch emits precisely the false
// "no pending tasks (3 tasks total)" claim this asserts against.
func TestTaskListCursorExhaustedDoesNotClaimNoMatchingTasks(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 3
	manyPendingTasks(t, cs, created)

	env := callEnvelope(t, cs, "task_list", map[string]any{"status": "pending", "after_id": created})
	if env["ok"] != true {
		t.Fatalf("task_list(status=pending, after_id=%d) not ok: %v", created, env)
	}
	if c := num(t, env, "count"); c != 0 {
		t.Fatalf("count = %v, want 0 — after_id=%d is the highest existing id, so no row is left past it", c, created)
	}
	next, _ := env["next"].(string)
	falseClaim := fmt.Sprintf("no pending tasks (%d tasks total)", created)
	if next == falseClaim {
		t.Errorf("next = %q — every one of the %d tasks in the store IS pending; after_id=%d only exhausted the "+
			"cursor, it does not mean the pending filter matched nothing. This is task 157's round-1 confirmed "+
			"defect (task_list.go:184-197), reproduced verbatim.", next, created, created)
	}
}

// TestTaskListCursorExhaustedGenuineNoMatchStillNamesTotal exercises the
// adjacent sub-case named in the task's round-2 brief: after_id is non-zero
// AND the status filter genuinely never matched anything, from the start —
// not a cursor walked past a non-empty matching set, but a filter with zero
// matches at ANY id. The eventual fix must produce the same message shape
// here as the already-passing after_id==0 case in
// TestTaskListFilteredEmptyDistinguishesFromNoTasksYet's "populated store,
// filtered empty, names the total" subtest, without needing to distinguish
// the two sub-cases. This one is not red today: with zero abandoned tasks at
// any id, the cursor-scoped total and the unfiltered CountTasks answer agree
// by coincidence, so today's code already produces the right shape here —
// this pins that the true-bug fix above must not regress it.
func TestTaskListCursorExhaustedGenuineNoMatchStillNamesTotal(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 5
	manyPendingTasks(t, cs, created) // none abandoned, at any id

	env := callEnvelope(t, cs, "task_list", map[string]any{"status": "abandoned", "after_id": created})
	if env["ok"] != true {
		t.Fatalf("task_list(status=abandoned, after_id=%d) not ok: %v", created, env)
	}
	if c := num(t, env, "count"); c != 0 {
		t.Fatalf("count = %v, want 0 — no task in the store is ever abandoned", c)
	}
	next, _ := env["next"].(string)
	if next == "no tasks yet — create one with task_create" {
		t.Errorf("next = %q — %d tasks exist (all pending), so \"no tasks yet\" is false", next, created)
	}
	if !strings.Contains(next, "abandoned") {
		t.Errorf("next = %q, want it to name the status that was filtered on (abandoned)", next)
	}
	if !strings.Contains(next, fmt.Sprintf("%d", created)) {
		t.Errorf("next = %q, want it to name the total task count (%d)", next, created)
	}
}

// TestTaskListNoFilterCursorExhaustedDoesNotClaimNoTasksYet is the adjacent
// flaw the round-1 checkers didn't explicitly name, but the design evidence
// says should be fixed symmetrically: task_list.go's
// `total == 0 && status == ""` branch emits the hardcoded "no tasks yet —
// create one with task_create" whenever the unfiltered cursor-scoped total
// is zero — true only for a genuinely empty store, but a cursor walked past
// the end of a non-empty, unfiltered store hits the exact same branch and
// says the exact same false thing. FAILS today for the same reason as the
// filtered case above.
func TestTaskListNoFilterCursorExhaustedDoesNotClaimNoTasksYet(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const created = 3
	manyPendingTasks(t, cs, created)

	env := callEnvelope(t, cs, "task_list", map[string]any{"after_id": created})
	if env["ok"] != true {
		t.Fatalf("task_list(after_id=%d) not ok: %v", created, env)
	}
	if c := num(t, env, "count"); c != 0 {
		t.Fatalf("count = %v, want 0 — after_id=%d is the highest existing id, so no row is left past it", c, created)
	}
	next, _ := env["next"].(string)
	if next == "no tasks yet — create one with task_create" {
		t.Errorf("next = %q — the store holds %d tasks; after_id=%d only exhausted the cursor, it does not mean "+
			"the store is empty. Symmetric to the filtered false claim above (task_list.go:182-183).",
			next, created, created)
	}
}

// ---------------------------------------------------------------------------
// AC3 — the generic truncation note names ONLY remedies the emitting tool
// actually has
// ---------------------------------------------------------------------------

// TestTaskListTruncationNoteNamesOnlyLimitAndCursorRemedies is AC3 over the
// many-rows path: task_list has `limit` and a keyset cursor but no `detail`
// and no `sections` — those belong to finding_list and task_read
// respectively. Today the ONLY truncation text task_list can ever emit is
// reply.go's hardcoded generic blob (truncationNote, reply.go:148-157),
// which names all four regardless of which tool is replying — this asserts
// task_list's own declaration stays honest about what IT has.
func TestTaskListTruncationNoteNamesOnlyLimitAndCursorRemedies(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	manyPendingTasks(t, cs, 300)

	env := callEnvelope(t, cs, "task_list", map[string]any{})
	if env["ok"] != true {
		t.Fatalf("task_list() not ok: %v", env)
	}
	issues := issuesOf(t, env)
	if len(issues) == 0 {
		t.Fatalf("task_list() over 300 tasks declared no issues at all — a capped page must say so")
	}
	note := strings.Join(issues, " | ")
	for _, foreign := range []string{"`detail`", "`sections`", "finding_list", "task_read"} {
		if strings.Contains(note, foreign) {
			t.Errorf("task_list's own declaration mentions %q, a remedy it does not have: %q — the generic "+
				"reply.go blob hardcodes finding_list's and task_read's own parameters for every tool alike; "+
				"task_list needs its own remedy set", foreign, note)
		}
	}
	if !strings.Contains(note, "limit") {
		t.Errorf("task_list's declaration names no `limit` remedy at all: %q", note)
	}
}

// TestTaskListSingleOversizedRowDeadEndNamesNoForeignRemedy is AC3's other
// trigger: `subject` is capped only at the shared 64 KiB maxTextBytes
// (task_create.go's tooLong check, same cap finding_record's title has), so a
// SINGLE legally-oversized task can alone exceed any per-tool row reserve —
// exactly the finding_list title/citation dead end (finding_list.go:608-641),
// reachable here too. Whatever note task_list emits for this case, it must
// not send the caller toward a `detail` or `sections` parameter it does not
// have, or toward finding_list/task_read for ITS OWN dead end.
func TestTaskListSingleOversizedRowDeadEndNamesNoForeignRemedy(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	big := strings.Repeat("s", 60*1024) // legal (<= 64 KiB), alone over any reasonable per-tool row reserve
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": big, "brief": "the ask."})
	if env["ok"] != true {
		t.Fatalf("task_create with a 60KB subject refused: %v — subject is accepted up to 64KB by the tool's own "+
			"statement (task_create.go's tooLong check)", env["issues"])
	}

	list := callEnvelope(t, cs, "task_list", map[string]any{})
	if list["ok"] != true {
		t.Fatalf("task_list() over the one oversized task not ok: %v — a dead-ended read is still a LEGAL read, "+
			"the finding_list precedent for this same shape", list)
	}
	if got := int(num(t, list, "total")); got != 1 {
		t.Fatalf("total = %d, want 1 — the fixture records exactly one task", got)
	}
	if got := int(num(t, list, "count")); got != 0 {
		t.Fatalf("count = %d, want 0 — a 60KB subject alone must exceed any per-tool row reserve well under the "+
			"32,768-byte ceiling, or this test's dead-end premise does not hold", got)
	}
	note := strings.Join(issuesOf(t, list), " | ")
	if note == "" {
		t.Fatalf("the dead-end reply declares nothing in issues — a silent 0-of-1")
	}
	for _, foreign := range []string{"`detail`", "`sections`", "finding_list", "task_read"} {
		if strings.Contains(note, foreign) {
			t.Errorf("task_list's own dead-end note mentions %q: %q — task_list has neither `detail` nor "+
				"`sections`, and this is ITS OWN dead end, not finding_list's or task_read's", foreign, note)
		}
	}
}

// ---------------------------------------------------------------------------
// AC4 — dispatch_list and mutation_regression get the byte trim
// ---------------------------------------------------------------------------

// TestDispatchListManyMaxSizeRowsStaysUnderBudgetWithRowsIntact is AC4 for
// dispatch_list, at the design evidence's own measured worst case: 220
// dispatches at label=200B (the maxLabelBytes ceiling) and handle=512B (the
// maxHandleBytes ceiling) measure ~190KB as an escaped/indented array — 6.6x
// the reply ceiling — and dispatch_list row-caps at limit=200 but never
// byte-trims (dispatch_list.go's `rows = all[:limit]` has no budget check
// after it), so today the ENTIRE `dispatches` array is replaced by
// `dispatches_bytes` even though the row cap is doing real, useful work.
func TestDispatchListManyMaxSizeRowsStaysUnderBudgetWithRowsIntact(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "dispatch host", "brief": "the ask."})

	label := strings.Repeat("l", 200)  // maxLabelBytes
	handle := strings.Repeat("h", 512) // maxHandleBytes
	const created = 220
	for i := 0; i < created; i++ {
		open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": label, "handle": handle})
		if open["ok"] != true {
			t.Fatalf("dispatch_open %d: %v", i, open)
		}
		closed := callEnvelope(t, cs, "dispatch_close", map[string]any{
			"dispatch_id": open["dispatch_id"], "tokens": 12345, "duration_ms": 67890})
		if closed["ok"] != true {
			t.Fatalf("dispatch_close %d: %v", i, closed)
		}
	}

	res := callRaw(t, cs, "dispatch_list", map[string]any{"limit": 200})
	rj, _ := replySizes(t, res)
	if rj > tools.MaxReplyBytes {
		t.Fatalf("dispatch_list(limit=200) over %d max-size dispatches is %d B marshaled — over the %d B "+
			"ceiling before decoding", created, rj, tools.MaxReplyBytes)
	}
	env := envelopeOf(t, res)
	if env["ok"] != true {
		t.Fatalf("dispatch_list(limit=200) not ok: %v", env)
	}
	rows, ok := env["dispatches"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatalf("dispatch_list(limit=200) dispatches = %v (%T), want a NON-EMPTY array — 200 max-size rows "+
			"(label=200B, handle=512B) measure ~190KB, 6.6x the ceiling; today's defect drops the whole array "+
			"instead of trimming it, even though the row cap (limit=200) already did useful, correct work",
			env["dispatches"], env["dispatches"])
	}
	if len(rows) >= 200 {
		t.Fatalf("dispatch_list(limit=200) returned %d rows — this test's premise is that 200 max-size rows "+
			"cannot fit under the reply ceiling and the BYTE trim must cut further than the row cap already did; "+
			"if it returned all 200, the fixture no longer proves that", len(rows))
	}
	if got := int(num(t, env, "total")); got != created {
		t.Errorf("total = %d, want %d — total describes the whole matching set regardless of the page", got, created)
	}
}

// TestMutationRegressionDefaultLimitRealisticEvidenceStaysUnderBudget is AC4
// for mutation_regression, at the design evidence's most severe finding: the
// tool's own DOCUMENTED DEFAULT (limit=50, no caller action needed to reach
// it) already blows 3.4x over the ceiling at REALISTIC evidence sizes
// (~2KB/mutant, not a crafted attack) — measured 111,345 bytes for 60
// mutants' worth of rows at detail=full. mutation_regression row-caps but
// never byte-trims (mutation_regression.go's `rows = rows[:limit]` has no
// budget check after it).
func TestMutationRegressionDefaultLimitRealisticEvidenceStaysUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "mutation host", "brief": "the ask."})

	evidence := strings.Repeat("v", 2*1024) // realistic-sized evidence, not a crafted 64KB attack
	const recorded = 60                     // past the tool's own default limit of 50
	for i := 0; i < recorded; i++ {
		env := callEnvelope(t, cs, "mutation_record", map[string]any{
			"task_id": 1, "round": 1, "mutant": fmt.Sprintf("M%d", i),
			"location": "internal/foo.go:42", "edit": "flipped a comparison operator",
			"verdict": "survived", "evidence": evidence,
		})
		if env["ok"] != true {
			t.Fatalf("mutation_record %d: %v", i, env)
		}
	}

	// No `limit` passed: the tool's own documented default (50) is exactly the
	// scenario the design evidence measured as already unsafe.
	res := callRaw(t, cs, "mutation_regression", map[string]any{"task_id": 1, "detail": "full"})
	rj, _ := replySizes(t, res)
	if rj > tools.MaxReplyBytes {
		t.Fatalf("mutation_regression(detail=full) at the DEFAULT limit over %d realistic-evidence mutants is "+
			"%d B marshaled — over the %d B ceiling before decoding", recorded, rj, tools.MaxReplyBytes)
	}
	env := envelopeOf(t, res)
	if env["ok"] != true {
		t.Fatalf("mutation_regression(detail=full) not ok: %v", env)
	}
	mutants, ok := env["mutants"].([]any)
	if !ok || len(mutants) == 0 {
		t.Fatalf("mutation_regression(detail=full) mutants = %v (%T), want a NON-EMPTY array — 50 rows at ~2KB "+
			"realistic evidence measure ~111KB, 3.4x the ceiling, at the tool's own DEFAULT limit with no caller "+
			"action; today's defect drops the whole array", env["mutants"], env["mutants"])
	}
	if len(mutants) >= 50 {
		t.Fatalf("mutation_regression(detail=full) returned %d rows at the default limit — this test's premise "+
			"is that 50 rows of realistic evidence cannot fit under the ceiling and the byte trim must cut "+
			"further; if it returned all 50, the fixture no longer proves that", len(mutants))
	}
	if got := int(num(t, env, "total")); got != recorded {
		t.Errorf("total = %d, want %d", got, recorded)
	}
}

// TestMutationRegressionSingleOversizedRowDeadEndRecommendsDetailLean is AC4's
// single-row dead end: `evidence` (like `location` and `edit`) is capped only
// at the shared 64 KiB maxTextBytes, so ONE legally-oversized mutant can alone
// exceed any per-tool row reserve — the design evidence measured 5 such rows
// at 328,571 bytes, 10x the ceiling. Unlike finding_list's dead end (where
// detail=lean only drops the narrative and a title/citation blocker
// persists), detail=lean here drops location, edit AND evidence — every
// size-bearing field on the row — so "re-read at detail=lean" is an
// ALWAYS-TRUE remedy for mutation_regression specifically; this is proven by
// TAKING the route, not by reading the note.
func TestMutationRegressionSingleOversizedRowDeadEndRecommendsDetailLean(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "oversized mutant", "brief": "the ask."})

	bigEvidence := strings.Repeat("e", 60*1024) // legal (<= 64 KiB), alone over any reasonable per-tool reserve
	rec := callEnvelope(t, cs, "mutation_record", map[string]any{
		"task_id": 1, "round": 1, "mutant": "M0",
		"location": "internal/foo.go:42", "edit": "flipped a comparison operator",
		"verdict": "survived", "evidence": bigEvidence,
	})
	if rec["ok"] != true {
		t.Fatalf("mutation_record with a 60KB evidence field refused: %v — evidence is accepted up to 64KB by "+
			"the tool's own statement (mutation_record.go's tooLong check)", rec["issues"])
	}

	full := callEnvelope(t, cs, "mutation_regression", map[string]any{"task_id": 1, "detail": "full"})
	if full["ok"] != true {
		t.Fatalf("mutation_regression(detail=full) over the one oversized mutant not ok: %v — a dead-ended "+
			"read is still a LEGAL read", full)
	}
	if got := int(num(t, full, "total")); got != 1 {
		t.Fatalf("total = %d, want 1 — the fixture records exactly one mutant", got)
	}
	if got := int(num(t, full, "count")); got != 0 {
		t.Fatalf("count = %d, want 0 — a 60KB evidence field alone must exceed any per-tool row reserve well "+
			"under the ceiling, or this test's dead-end premise does not hold", got)
	}
	note := strings.Join(issuesOf(t, full), " | ")
	if note == "" {
		t.Fatalf("the dead-end reply declares nothing in issues — a silent 0-of-1")
	}
	if !strings.Contains(note, "lean") {
		t.Errorf("the dead-end note %q does not mention detail=lean — unlike finding_list's dead end, lean here "+
			"drops EVERY size-bearing field (location, edit, evidence), so it is an always-true remedy for this "+
			"tool specifically and the note must say so", note)
	}

	// The route, TAKEN: detail=lean must actually return the row, proving the
	// remedy works rather than merely being mentioned.
	lean := callEnvelope(t, cs, "mutation_regression", map[string]any{"task_id": 1, "detail": "lean"})
	if lean["ok"] != true {
		t.Fatalf("mutation_regression(detail=lean) not ok: %v", lean)
	}
	if got := int(num(t, lean, "count")); got != 1 {
		t.Errorf("mutation_regression(detail=lean) count = %d, want 1 — the advertised remedy must actually "+
			"reach the row the full-detail dead end blocked on", got)
	}
}

// ---------------------------------------------------------------------------
// AC6 — task_list's tool description no longer claims "no row cap"
// ---------------------------------------------------------------------------

// TestTaskListDescriptionNoLongerClaimsNoRowCap is AC6: tools.go:319-324
// advertises "No row cap: every matching task is always returned, and any
// cap ever applied would be declared in `issues`." — true today, false once
// AC1 lands a real cap. The description is the only documentation most
// callers ever read (finding_list's own description-composition comment
// makes the same point), so it has to describe the bounded behavior, not
// just stop claiming the old one.
func TestTaskListDescriptionNoLongerClaimsNoRowCap(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	tool, ok := advertised(t, cs)["task_list"]
	if !ok {
		t.Fatalf("the server advertises no task_list tool")
	}
	desc := tool.Description
	for _, stale := range []string{"No row cap", "Nothing is capped"} {
		if strings.Contains(desc, stale) {
			t.Errorf("task_list's description still says %q: %q — AC1 gives it a real limit/cursor, so this "+
				"claim is now false", stale, desc)
		}
	}
	if !strings.Contains(desc, "limit") {
		t.Errorf("task_list's description does not mention `limit` at all: %q — AC6 requires the description "+
			"to describe the NEW bounded behavior, not just stop claiming the old unbounded one", desc)
	}
}
