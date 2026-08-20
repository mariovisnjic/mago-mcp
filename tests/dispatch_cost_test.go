package tests

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests pin the tool half of task 147: dispatch_close accepts an optional
// tokens / duration_ms, dispatch_list returns them per row, and a task-scoped
// dispatch_list carries a `totals` block so a retro can answer "which seat earns
// its keep" from one read it already has open.
//
// Written before the implementation. At the red stage they compiled against
// inert stubs — the input fields existed so the SDK's additionalProperties:false
// schema would accept the arguments (otherwise every call below is refused
// pre-handler and no assertion is ever reached), while nothing was stored,
// validated or aggregated. Those stubs are gone; what follows now runs against
// the real write, the real screen and the real totals block.
//
// The acceptance criteria these cover, from the composed brief (addendum 1):
//   1. close with and without the fields both work; values round-trip
//   2. the scoped totals sum ONLY rows carrying tokens and say how many lacked them
//   4. labels differing only by a trailing round marker fold to one seat bucket
//   5. past the 20-bucket cap, by_label_other accounts for the rest and reconciles

// seat opens a dispatch on taskID with the given label and closes it, carrying
// the cost when a pointer is supplied (nil = closed without reporting). Returns
// the dispatch id.
func seat(t *testing.T, cs *mcp.ClientSession, taskID int, label string, tokens, durationMS *int64) int64 {
	t.Helper()
	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": taskID, "label": label})
	if open["ok"] != true {
		t.Fatalf("dispatch_open(%q): %v", label, open)
	}
	raw, ok := open["dispatch_id"].(float64)
	if !ok {
		t.Fatalf("dispatch_open(%q) returned no dispatch_id: %v", label, open)
	}
	id := int64(raw)

	args := map[string]any{"dispatch_id": id}
	if tokens != nil {
		args["tokens"] = *tokens
	}
	if durationMS != nil {
		args["duration_ms"] = *durationMS
	}
	closed := callEnvelope(t, cs, "dispatch_close", args)
	if closed["ok"] != true {
		t.Fatalf("dispatch_close(%d) with tokens=%v: %v", id, tokens, closed)
	}
	return id
}

// tokensPtr is an *int64 literal, so a test can say "reported 0" as distinct
// from "reported nothing" (nil).
func tokensPtr(n int64) *int64 { return &n }

// totalsOf returns the reply's totals block, or fails naming what is missing.
// This is the assertion most of these tests land on first, so its message is the
// specification.
func totalsOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	tot, ok := env["totals"].(map[string]any)
	if !ok {
		t.Fatalf("dispatch_list carries no `totals` block (totals = %v; reply keys = %v).\n"+
			"A task-scoped read must return one: {dispatches, tokens, tokens_missing, duration_ms, "+
			"duration_ms_missing, by_label[]} computed over the WHOLE scope, so a retro can rank the "+
			"seats by what they cost", env["totals"], keysOf(env))
	}
	return tot
}

// numField reads a JSON number off a decoded object.
func numField(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	f, ok := m[key].(float64)
	if !ok {
		t.Fatalf("field %q = %v (%T), want a number; object carries %v", key, m[key], m[key], keysOf(m))
	}
	return int64(f)
}

// buckets returns totals.by_label as decoded objects, in the order the reply put
// them.
func buckets(t *testing.T, tot map[string]any) []map[string]any {
	t.Helper()
	raw, ok := tot["by_label"].([]any)
	if !ok {
		t.Fatalf("totals.by_label = %v, want an array of per-seat subtotals; totals carries %v",
			tot["by_label"], keysOf(tot))
	}
	out := make([]map[string]any, 0, len(raw))
	for i, r := range raw {
		b, ok := r.(map[string]any)
		if !ok {
			t.Fatalf("totals.by_label[%d] = %v, want an object", i, r)
		}
		out = append(out, b)
	}
	return out
}

// bucketLabels is by_label's labels in reply order.
func bucketLabels(t *testing.T, tot map[string]any) []string {
	t.Helper()
	out := []string{}
	for _, b := range buckets(t, tot) {
		s, _ := b["label"].(string)
		out = append(out, s)
	}
	return out
}

// bucketFor finds one seat's subtotal.
func bucketFor(t *testing.T, tot map[string]any, label string) map[string]any {
	t.Helper()
	for _, b := range buckets(t, tot) {
		if s, _ := b["label"].(string); s == label {
			return b
		}
	}
	t.Fatalf("totals.by_label has no bucket %q; it has %v", label, bucketLabels(t, tot))
	return nil
}

// oneTask creates a single task and returns a connected session.
func oneTask(t *testing.T) *mcp.ClientSession {
	t.Helper()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "cost accounting"})
	return cs
}

// --- acceptance criterion 1: close with and without, values round-trip -------

// TestDispatchCloseAcceptsAndEchoesCost: a close carrying both numbers succeeds,
// echoes what it recorded (so the lead can confirm the round-trip at the call it
// already makes), and the values come back on the dispatch_list row.
func TestDispatchCloseAcceptsAndEchoesCost(t *testing.T) {
	cs := oneTask(t)

	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:refuter"})
	id := int64(open["dispatch_id"].(float64))
	closed := callEnvelope(t, cs, "dispatch_close", map[string]any{
		"dispatch_id": id, "tokens": 12345, "duration_ms": 600000})

	if closed["ok"] != true {
		t.Fatalf("dispatch_close with tokens/duration_ms: %v", closed)
	}
	if got, want := closed["tokens"], float64(12345); got != want {
		t.Errorf("close reply tokens = %v, want %v — the close should echo what it recorded, so a "+
			"round-trip is confirmable without a second read", got, want)
	}
	if got, want := closed["duration_ms"], float64(600000); got != want {
		t.Errorf("close reply duration_ms = %v, want %v", got, want)
	}

	list := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	rows := list["dispatches"].([]any)
	if len(rows) != 1 {
		t.Fatalf("dispatch_list rows = %v, want 1", rows)
	}
	row := rows[0].(map[string]any)
	if got, want := row["tokens"], float64(12345); got != want {
		t.Errorf("row tokens = %v, want %v — criterion 1: values round-trip through dispatch_list", got, want)
	}
	if got, want := row["duration_ms"], float64(600000); got != want {
		t.Errorf("row duration_ms = %v, want %v", got, want)
	}
}

// TestDispatchCloseWithoutCostStillWorks: the old call — dispatch_close with
// nothing but the id — keeps working, the row reports an explicit null rather
// than a fabricated zero, and the totals count it as a row that lacked a value.
func TestDispatchCloseWithoutCostStillWorks(t *testing.T) {
	cs := oneTask(t)
	seat(t, cs, 1, "investigate", nil, nil)

	list := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	rows := list["dispatches"].([]any)
	if len(rows) != 1 {
		t.Fatalf("dispatch_list rows = %v, want 1", rows)
	}
	row := rows[0].(map[string]any)
	if v, present := row["tokens"]; !present || v != nil {
		t.Errorf("row tokens = %v (present=%v), want an explicit null — an unreported cost is reported "+
			"as null, the same shape handle and ended_at already use", v, present)
	}

	tot := totalsOf(t, list)
	if got := numField(t, tot, "tokens_missing"); got != 1 {
		t.Errorf("totals.tokens_missing = %d, want 1 — the one dispatch closed without a cost is exactly "+
			"the row criterion 2 says must be counted, not silently dropped", got)
	}
	if got := numField(t, tot, "tokens"); got != 0 {
		t.Errorf("totals.tokens = %d, want 0 — no row reported anything, so the sum is over nothing", got)
	}
}

// TestDispatchCloseRefusesNegativeCostAndLeavesTheDispatchOpen: a count cannot be
// negative. The refusal must come BEFORE the write, so the dispatch is still open
// and the lead can simply re-issue — a refusal that also closed the row would
// leave the cost unrecordable forever, since the close is once-only.
func TestDispatchCloseRefusesNegativeCostAndLeavesTheDispatchOpen(t *testing.T) {
	cs := oneTask(t)
	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:security"})
	id := int64(open["dispatch_id"].(float64))

	env := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": id, "tokens": -1})
	if env["ok"] != false {
		t.Fatalf("dispatch_close with tokens=-1 was accepted: %v — a negative count is not a number the "+
			"harness can report; recording it would let it shrink the totals sum", env)
	}
	if env["reason"] != "invalid-argument" {
		t.Errorf("reason = %v, want invalid-argument", env["reason"])
	}

	running := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "state": "running"})
	if got := numField(t, running, "total"); got != 1 {
		t.Errorf("running dispatches = %d, want 1 — the refused close must NOT have stamped ended_at; "+
			"the close is once-only, so a row closed by a rejected call could never carry its cost", got)
	}

	// And the corrected call still works.
	fixed := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": id, "tokens": 5})
	if fixed["ok"] != true {
		t.Fatalf("re-issued dispatch_close after the refusal: %v", fixed)
	}
	if got, want := fixed["tokens"], float64(5); got != want {
		t.Errorf("re-issued close tokens = %v, want %v", got, want)
	}
}

// TestDispatchCloseRejectsNonIntegerCostBeforeTheHandler: tokens is an integer,
// and a float or a string is refused by the SDK's schema validation before the
// handler runs — a protocol error, not a {ok:false} envelope. This guards the
// *int64 choice: switching the field to a float type (or to a bare string) would
// silently accept 1.5 and store a fractional token count.
func TestDispatchCloseRejectsNonIntegerCostBeforeTheHandler(t *testing.T) {
	cs := oneTask(t)
	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "seat"})
	id := int64(open["dispatch_id"].(float64))

	for _, bad := range []any{1.5, "12345"} {
		res := callRaw(t, cs, "dispatch_close", map[string]any{"dispatch_id": id, "tokens": bad})
		if !res.IsError {
			t.Errorf("dispatch_close with tokens=%#v was accepted — the declared schema is integer|null, "+
				"so a non-integer must be refused before the handler", bad)
		}
	}
}

// TestDispatchCloseNextWarnsWhenNoTokensRecorded: `next` is the field the model
// routes on, so it is where a close that recorded no cost has to say so — that
// close is the ONLY chance to supply the number (the ended_at guard makes a
// second call a not-found), and a silent success teaches the lead that omitting
// the field is free. Both directions are asserted: the warning appears when
// nothing was reported and is ABSENT when something was, or it degrades into
// noise every close carries.
func TestDispatchCloseNextWarnsWhenNoTokensRecorded(t *testing.T) {
	cs := oneTask(t)

	openA := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "investigate"})
	idA := int64(openA["dispatch_id"].(float64))
	bare := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": idA})
	nextBare, _ := bare["next"].(string)
	if !strings.Contains(nextBare, "tokens") {
		t.Errorf("dispatch_close next = %q — a close that recorded NO cost must say so in `next`, the field "+
			"the caller routes on: the close is once-only, so this is the last moment the number can be "+
			"supplied and a silent success reads as \"nothing was missed\"", nextBare)
	}

	openB := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "green"})
	idB := int64(openB["dispatch_id"].(float64))
	withCost := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": idB, "tokens": 4200})
	nextCost, _ := withCost["next"].(string)
	if strings.Contains(nextCost, "tokens") {
		t.Errorf("dispatch_close next = %q after a close that DID report tokens — the warning must not ride "+
			"every close, or it stops carrying information", nextCost)
	}
}

// --- acceptance criterion 2: sum the reported, count the unreported ----------

// TestDispatchListScopedTotalsSumOnlyReportedRows is criterion 2 stated plainly:
// four seats — two that reported a positive cost, one that reported ZERO, and one
// that reported nothing — and the block must sum the three that reported and
// count only the one that did not.
//
// The zero seat is the discriminating fixture, and it belongs HERE rather than
// only at the store layer: the store test proves a reported 0 round-trips through
// the column, but the aggregation is a second place the distinction can be lost.
// An implementation that tested `d.Tokens != nil && *d.Tokens != 0` — the natural
// mistake, since 0 contributes nothing to the sum either way — is invisible in
// `tokens` and shows up ONLY in `tokens_missing`. So the assertion that carries
// this test is tokens_missing staying at 1 while a fourth row joined the scope.
func TestDispatchListScopedTotalsSumOnlyReportedRows(t *testing.T) {
	cs := oneTask(t)
	seat(t, cs, 1, "review:security", tokensPtr(100), tokensPtr(1000))
	seat(t, cs, 1, "review:validity", tokensPtr(250), tokensPtr(2000))
	seat(t, cs, 1, "review:coverage", nil, nil)                  // reported nothing
	seat(t, cs, 1, "review:refuter", tokensPtr(0), tokensPtr(0)) // reported ZERO

	tot := totalsOf(t, callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1}))

	if got := numField(t, tot, "dispatches"); got != 4 {
		t.Errorf("totals.dispatches = %d, want 4 — every row in scope counts, reported or not", got)
	}
	if got := numField(t, tot, "tokens"); got != 350 {
		t.Errorf("totals.tokens = %d, want 350 (100+250+0) — the row that reported nothing must contribute "+
			"nothing, and must not be counted as a zero", got)
	}
	if got := numField(t, tot, "tokens_missing"); got != 1 {
		t.Errorf("totals.tokens_missing = %d, want 1 — criterion 2: the block SAYS how many rows lacked a "+
			"value, so a partial sum is never mistaken for a complete one. FOUR rows are in scope and only "+
			"ONE reported nothing: the seat that reported tokens=0 MEASURED zero, so it belongs to the "+
			"summed set. A 2 here means a reported zero was treated as an absence — the one conflation "+
			"this whole task exists to prevent, and the one the `tokens` sum above cannot see", got)
	}
	if got := numField(t, tot, "duration_ms"); got != 3000 {
		t.Errorf("totals.duration_ms = %d, want 3000 (1000+2000+0)", got)
	}
	if got := numField(t, tot, "duration_ms_missing"); got != 1 {
		t.Errorf("totals.duration_ms_missing = %d, want 1 — same rule on the duration column: a reported "+
			"0 ms is a measurement, not a gap", got)
	}

	// And the same distinction has to survive into the per-seat bucket, which is
	// where a retro actually reads it: the zero seat is one dispatch that reported.
	refuter := bucketFor(t, tot, "review:refuter")
	if got := numField(t, refuter, "tokens"); got != 0 {
		t.Errorf("review:refuter bucket tokens = %d, want 0", got)
	}
	if got := numField(t, refuter, "tokens_missing"); got != 0 {
		t.Errorf("review:refuter bucket tokens_missing = %d, want 0 — the seat reported, and what it "+
			"reported was zero", got)
	}
	coverage := bucketFor(t, tot, "review:coverage")
	if got := numField(t, coverage, "tokens_missing"); got != 1 {
		t.Errorf("review:coverage bucket tokens_missing = %d, want 1 — that seat reported nothing", got)
	}
}

// TestDispatchListTotalsCoverTheWholeScopeNotThePage: the rows are capped by
// `limit`, the totals are NOT. A block that summed only the returned page would
// report a different number for the same task depending on how many rows the
// caller asked for — an undercount with no declaration, which is the thing
// criterion 2 exists to prevent.
func TestDispatchListTotalsCoverTheWholeScopeNotThePage(t *testing.T) {
	cs := oneTask(t)
	for i := 0; i < 5; i++ {
		seat(t, cs, 1, fmt.Sprintf("seat%02d", i), tokensPtr(100), nil)
	}

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "limit": 2})
	if got := numField(t, env, "count"); got != 2 {
		t.Fatalf("count = %d, want 2 (the page)", got)
	}
	if got := numField(t, env, "total"); got != 5 {
		t.Fatalf("total = %d, want 5 (the scope)", got)
	}

	tot := totalsOf(t, env)
	if got := numField(t, tot, "dispatches"); got != 5 {
		t.Errorf("totals.dispatches = %d, want 5 — the totals describe the SCOPE, not the page; they must "+
			"match `total` (5), never `count` (2)", got)
	}
	if got := numField(t, tot, "tokens"); got != 500 {
		t.Errorf("totals.tokens = %d, want 500 — summing only the 2 returned rows would give 200 and say "+
			"nothing about it", got)
	}
}

// TestDispatchListMissingTokensDeclareThemselvesInIssues is the second test that
// matters most. TWO independent declarations can fire on one call — the row cap
// (`limit` left rows unfetched) and the missing telemetry (rows carried no
// tokens) — and dispatch_list.go composes issues today with a single bare
// `env["issues"] = []string{...}` assignment. A second bare assignment DISCARDS
// whichever ran first, which is the defect finding_list.go:550-553 documents and
// the composed brief calls out by name. So this forces both at once and asserts
// both survive.
func TestDispatchListMissingTokensDeclareThemselvesInIssues(t *testing.T) {
	cs := oneTask(t)
	seat(t, cs, 1, "review:security", tokensPtr(100), nil)
	seat(t, cs, 1, "review:validity", tokensPtr(200), nil)
	seat(t, cs, 1, "review:coverage", tokensPtr(300), nil)
	seat(t, cs, 1, "review:refuter", nil, nil) // reported nothing

	// limit=2 against 4 matching rows fires the cap; the refuter row fires the
	// telemetry declaration.
	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "limit": 2})
	issues := issuesOf(t, env)

	var capNote, costNote string
	for _, is := range issues {
		switch {
		case strings.Contains(is, "capped at limit="):
			capNote = is
		case strings.Contains(strings.ToLower(is), "tokens"):
			costNote = is
		}
	}

	if len(issues) != 2 {
		t.Errorf("issues has %d entr(ies), want 2 — the row cap AND the missing telemetry both apply to this "+
			"call, and each owns its own true sentence. If only one is here, the second `env[\"issues\"] = ...` "+
			"overwrote the first instead of appending to it (finding_list.go:550-553 is the idiom to copy).\n"+
			"issues: %#v", len(issues), issues)
	}
	if capNote == "" {
		t.Errorf("no issue declares the row cap, but 2 of 4 rows were returned — a silent cap is the "+
			"property this tool already promises against.\nissues: %#v", issues)
	}
	if costNote == "" {
		t.Errorf("no issue mentions the rows that carried no tokens, but 1 of 4 did not report — criterion 2 "+
			"requires the partial sum to declare itself.\nissues: %#v", issues)
	}
	if capNote != "" && costNote != "" && capNote == costNote {
		t.Errorf("both declarations resolved to the SAME issues entry (%q) — they are separate facts about "+
			"separate subsets and must not be collapsed", capNote)
	}

	// The totals themselves still describe the whole scope.
	tot := totalsOf(t, env)
	if got := numField(t, tot, "tokens"); got != 600 {
		t.Errorf("totals.tokens = %d, want 600 (100+200+300)", got)
	}
	if got := numField(t, tot, "tokens_missing"); got != 1 {
		t.Errorf("totals.tokens_missing = %d, want 1", got)
	}
}

// TestDispatchListRunningScopeNamesTheStateNotAGap: at state=running every row
// lacks a cost BY CONSTRUCTION — only the close records one — so the reply must
// explain that rather than report it as missing data the lead should go fix.
func TestDispatchListRunningScopeNamesTheStateNotAGap(t *testing.T) {
	cs := oneTask(t)
	callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:security"})
	callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:validity"})

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "state": "running"})
	tot := totalsOf(t, env)
	if got := numField(t, tot, "dispatches"); got != 2 {
		t.Errorf("totals.dispatches = %d, want 2", got)
	}
	if got := numField(t, tot, "tokens_missing"); got != 2 {
		t.Errorf("totals.tokens_missing = %d, want 2 — a running dispatch has not closed, so it cannot "+
			"carry a cost", got)
	}

	var found bool
	for _, is := range issuesOf(t, env) {
		if strings.Contains(strings.ToLower(is), "running") {
			found = true
		}
	}
	if !found {
		t.Errorf("no issue explains that a running dispatch has not closed yet — at state=running a full "+
			"tokens_missing is the STATE, not a gap in the record, and the reply must say which it is.\n"+
			"issues: %#v", issuesOf(t, env))
	}
}

// TestDispatchListTotalsOnAnEmptyScopeAreZeroNotAbsent: a task that has spawned
// no agents yet still gets a totals block, and by_label comes back as an empty
// ARRAY rather than null. The block's presence is keyed on task_id alone, so a
// reader never has to branch on "did this task have any dispatches" before it can
// read the shape — and `[]` vs `null` is the same absent-vs-empty distinction the
// columns themselves keep, one level up. Nothing is declared in `issues`, because
// a scope with no rows has no partial sum to warn about.
func TestDispatchListTotalsOnAnEmptyScopeAreZeroNotAbsent(t *testing.T) {
	cs := oneTask(t) // a task, and deliberately not one dispatch

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	if got := numField(t, env, "total"); got != 0 {
		t.Fatalf("total = %d, want 0 — this task has no dispatches", got)
	}

	tot := totalsOf(t, env)
	for _, key := range []string{"dispatches", "tokens", "tokens_missing", "duration_ms", "duration_ms_missing"} {
		if got := numField(t, tot, key); got != 0 {
			t.Errorf("totals.%s = %d, want 0 on an empty scope", key, got)
		}
	}
	// buckets() fails the test if by_label is null rather than an array, which is
	// the distinction being pinned here.
	if bs := buckets(t, tot); len(bs) != 0 {
		t.Errorf("totals.by_label = %v, want an EMPTY array — no dispatches means no seats, and `[]` says "+
			"that where `null` would read as \"the server did not compute it\"", bs)
	}
	if v, present := tot["by_label_other"]; present {
		t.Errorf("totals.by_label_other = %v on an empty scope — the rollup key appears only when the "+
			"bucket cap actually folded something", v)
	}
	if is := issuesOf(t, env); len(is) != 0 {
		t.Errorf("issues = %#v on an empty scope, want none — there is no partial sum to declare when no "+
			"row reported and no row exists", is)
	}
}

// TestDispatchListUnscopedHasNoTotals: without task_id the read spans every
// task, and totals mixing tasks answer no question anybody asks. The block is a
// per-task summary or it is nothing.
func TestDispatchListUnscopedHasNoTotals(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "two"})
	seat(t, cs, 1, "investigate", tokensPtr(100), nil)
	seat(t, cs, 2, "investigate", tokensPtr(200), nil)

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{})
	if v, present := env["totals"]; present {
		t.Errorf("an unscoped dispatch_list carries totals = %v — the block is scoped to one task "+
			"(dispatch_list(task_id=N)); summed across tasks it answers no question", v)
	}
}

// --- acceptance criterion 4: fold to the seat, not to the round --------------

// TestDispatchListTotalsGroupBySeatNotByRound pins the grouping rule the brief's
// addendum adopted, against the real label vocabulary the store holds. Both
// round-marker dialects fold (`#N` from task 139, `-rN` from task 92), the four
// review seats stay four distinct buckets, `tdd-red` is NOT eaten by the `-r`
// clause, and a marker that is not in trailing position is left alone.
func TestDispatchListTotalsGroupBySeatNotByRound(t *testing.T) {
	cs := oneTask(t)
	// One seat across three rounds, in both dialects.
	seat(t, cs, 1, "review:security", tokensPtr(10), nil)
	seat(t, cs, 1, "review:security#2", tokensPtr(20), nil)
	seat(t, cs, 1, "review:security-r3", tokensPtr(30), nil)
	// The other three seats, which must stay separate.
	seat(t, cs, 1, "review:validity", tokensPtr(40), nil)
	seat(t, cs, 1, "review:coverage", tokensPtr(50), nil)
	seat(t, cs, 1, "review:refuter", tokensPtr(60), nil)
	// A hyphenated label the `-r<digits>` clause must not truncate.
	seat(t, cs, 1, "tdd-red", tokensPtr(70), nil)
	// A non-colon label with a round marker.
	seat(t, cs, 1, "consolidator#4", tokensPtr(80), nil)
	// A marker that is not the tail: left whole.
	seat(t, cs, 1, "revise-r3-tests", tokensPtr(90), nil)

	tot := totalsOf(t, callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1}))

	got := append([]string{}, bucketLabels(t, tot)...)
	sort.Strings(got)
	want := []string{
		"consolidator", "review:coverage", "review:refuter", "review:security",
		"review:validity", "revise-r3-tests", "tdd-red",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("by_label buckets = %v,\nwant %v.\n"+
			"The rule: strip only a TRAILING round marker (#N or -r<digits>) and group on the whole "+
			"remaining label. `review` as a bucket means the withdrawn colon-prefix rule is in use and "+
			"the four seats have been collapsed — which is the one distinction this task exists to make; "+
			"`tdd` means the -r clause ate a hyphenated name; separate review:security#2 / -r3 buckets "+
			"mean no folding happened at all", got, want)
	}

	sec := bucketFor(t, tot, "review:security")
	if n := numField(t, sec, "dispatches"); n != 3 {
		t.Errorf("review:security bucket has %d dispatch(es), want 3 — its three rounds fold into it", n)
	}
	if n := numField(t, sec, "tokens"); n != 60 {
		t.Errorf("review:security bucket tokens = %d, want 60 (10+20+30)", n)
	}
	if n := numField(t, bucketFor(t, tot, "tdd-red"), "tokens"); n != 70 {
		t.Errorf("tdd-red bucket tokens = %d, want 70", n)
	}
}

// TestDispatchListTotalsByLabelOrderIsDeterministic: cost-ranked, so the seat a
// retro is looking for is at the top — tokens desc, then dispatch count desc,
// then label ascending, which leaves no pair of buckets whose order depends on
// map iteration.
func TestDispatchListTotalsByLabelOrderIsDeterministic(t *testing.T) {
	cs := oneTask(t)
	seat(t, cs, 1, "ccc", tokensPtr(500), nil) // most tokens
	seat(t, cs, 1, "ddd", tokensPtr(200), nil) // 300 across TWO dispatches
	seat(t, cs, 1, "ddd", tokensPtr(100), nil)
	seat(t, cs, 1, "aaa", tokensPtr(300), nil) // ties ddd on tokens, one dispatch
	seat(t, cs, 1, "bbb", tokensPtr(300), nil) // ties aaa on both -> label breaks it

	tot := totalsOf(t, callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1}))
	got := bucketLabels(t, tot)
	want := []string{"ccc", "ddd", "aaa", "bbb"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("by_label order = %v, want %v — sort by tokens desc (ccc first), then by dispatch count "+
			"desc (ddd's 2 rows outrank aaa/bbb's 1 at the same 300 tokens), then by label asc (aaa "+
			"before bbb). Any pair left to map order makes this reply differ between identical calls",
			got, want)
	}
}

// --- acceptance criterion 5: the bucket cap ---------------------------------

// TestDispatchListTotalsBucketsAreCapped: by_label holds at most 20 buckets and
// the remainder is accounted for in a separate by_label_other key, which must
// reconcile with the top-level totals. Uncapped, a task with many distinct
// labels marshals past the 32 KiB reply ceiling and reply.Emit replaces the
// whole block with totals_bytes — the reader then gets nothing at all.
func TestDispatchListTotalsBucketsAreCapped(t *testing.T) {
	cs := oneTask(t)
	const labels = 25
	// Descending tokens so the order is unambiguous; the last label reports
	// nothing, so tokens_missing has to reconcile through the rollup too.
	for i := 1; i <= labels; i++ {
		label := fmt.Sprintf("seat%02d", i)
		if i == labels {
			seat(t, cs, 1, label, nil, nil)
			continue
		}
		seat(t, cs, 1, label, tokensPtr(int64((labels+1-i)*100)), nil)
	}

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	tot := totalsOf(t, env)

	bs := buckets(t, tot)
	if len(bs) != 20 {
		t.Fatalf("by_label has %d buckets, want 20 — %d distinct labels are in scope and the cap is 20",
			len(bs), labels)
	}

	other, ok := tot["by_label_other"].(map[string]any)
	if !ok {
		t.Fatalf("totals has no `by_label_other` (totals carries %v) — past the cap the folded labels must "+
			"still be accounted for, in a SEPARATE key rather than a synthetic \"(other)\" bucket that "+
			"could collide with a real label", keysOf(tot))
	}
	if got := numField(t, other, "labels"); got != labels-20 {
		t.Errorf("by_label_other.labels = %d, want %d", got, labels-20)
	}

	// The two must reconcile with the top-level totals — that is what makes the
	// cap a fold rather than a truncation.
	var sumTokens, sumDispatches, sumMissing int64
	for _, b := range bs {
		sumTokens += numField(t, b, "tokens")
		sumDispatches += numField(t, b, "dispatches")
		sumMissing += numField(t, b, "tokens_missing")
	}
	sumTokens += numField(t, other, "tokens")
	sumDispatches += numField(t, other, "dispatches")
	sumMissing += numField(t, other, "tokens_missing")

	if got := numField(t, tot, "tokens"); sumTokens != got {
		t.Errorf("by_label + by_label_other tokens = %d, but totals.tokens = %d — the cap must FOLD the "+
			"tail into the rollup, not drop it", sumTokens, got)
	}
	if got := numField(t, tot, "dispatches"); sumDispatches != got {
		t.Errorf("by_label + by_label_other dispatches = %d, but totals.dispatches = %d", sumDispatches, got)
	}
	if got := numField(t, tot, "tokens_missing"); sumMissing != got {
		t.Errorf("by_label + by_label_other tokens_missing = %d, but totals.tokens_missing = %d — the row "+
			"that reported nothing is in the folded tail, so the rollup has to carry it", sumMissing, got)
	}

	// The fold DECLARES itself, the same way the row cap does. A reader scanning
	// by_label sees 20 seats and has no way to know 5 more exist unless the reply
	// says so — the rollup key alone is easy to miss, and "no silent narrowing" is
	// a property this surface already promises everywhere else.
	var foldNote string
	for _, is := range issuesOf(t, env) {
		if strings.Contains(is, "by_label_other") {
			foldNote = is
		}
	}
	if foldNote == "" {
		t.Errorf("no issue declares the bucket fold, but %d of %d labels were folded into by_label_other — "+
			"a cap that does not announce itself is exactly what `issues` exists to prevent.\nissues: %#v",
			labels-20, labels, issuesOf(t, env))
	} else if !strings.Contains(foldNote, fmt.Sprintf("%d", labels-20)) {
		t.Errorf("the fold declaration does not say HOW MANY labels were folded (want %d): %q",
			labels-20, foldNote)
	}
}

// TestDispatchCostToolDescriptionsNameTheNewFields: the advertised descriptions
// are how the lead learns the fields exist at all. A stored value nobody is told
// to pass is never passed, and the retro data never accumulates.
func TestDispatchCostToolDescriptionsNameTheNewFields(t *testing.T) {
	cs := newTestClient(t)
	tools := advertised(t, cs)

	closeDesc := tools["dispatch_close"].Description
	if !strings.Contains(closeDesc, "tokens") {
		t.Errorf("dispatch_close's description never mentions `tokens` — the lead has the number at the "+
			"completion wake-up and nothing tells it to pass one.\ndescription: %s", closeDesc)
	}
	listDesc := tools["dispatch_list"].Description
	for _, want := range []string{"tokens", "totals"} {
		if !strings.Contains(listDesc, want) {
			t.Errorf("dispatch_list's description never mentions %q — it enumerates the row fields and the "+
				"reply's shape, so it has to name the ones this task adds.\ndescription: %s", want, listDesc)
		}
	}
}
