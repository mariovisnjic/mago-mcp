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
	t.Parallel()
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
}

// TestDispatchCloseWithoutCostStillWorks: the old call — dispatch_close with
// nothing but the id — keeps working, the row reports an explicit null rather
// than a fabricated zero, and the totals count it as a row that lacked a value.
//
// The row-level null check below is a SECOND deliberate exception to the
// tests/ boundary rule (CLAUDE.md), alongside
// TestDispatchListScopedTotalsSumOnlyReportedRows: it belongs HERE, not only at
// the store layer, because a Go struct-pointer check and a JSON-wire-null check
// of "the same" field are not interchangeable.
// internal/store/dispatch_cost_test.go's TestCloseDispatchAbsentCostStaysNull
// proves d.Tokens == nil in Go — a fact read straight off the struct, before it
// ever crosses encoding/json. A `,omitempty` added to Dispatch.Tokens' /
// DurationMS' struct tags (internal/store/dispatch.go) would leave that store
// test green — the pointer is still nil in Go — while silently DROPPING the
// "tokens"/"duration_ms" keys from the wire reply instead of nulling them: a
// present-but-null key and an absent key are a different contract for any
// caller decoding the envelope, and only a test that decodes the actual JSON,
// as this one does via callEnvelope, can tell them apart. This is exactly the
// regression class round 1 of this task's review found untested once the
// equivalent check here was (wrongly) trimmed as a same-fact duplicate of the
// store test; both presence and nilness are asserted below for that reason.
func TestDispatchCloseWithoutCostStillWorks(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "investigate", nil, nil)

	list := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	rows := list["dispatches"].([]any)
	if len(rows) != 1 {
		t.Fatalf("dispatch_list rows = %v, want 1", rows)
	}
	row := rows[0].(map[string]any)
	if v, present := row["tokens"]; !present || v != nil {
		t.Errorf("row tokens = %v (present=%v), want an explicit JSON null — an unreported cost must "+
			"serialize as null, the same shape handle and ended_at already use; present=false here would "+
			"mean the key was omitted (an ,omitempty regression), not nulled", v, present)
	}
	if v, present := row["duration_ms"]; !present || v != nil {
		t.Errorf("row duration_ms = %v (present=%v), want an explicit JSON null, same as tokens above", v, present)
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
	t.Parallel()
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
	t.Parallel()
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
// the field is free.
//
// WHAT THE TWO ASSERTIONS PIN UNDER ROUND 2's CONTRACT — this comment used to say
// the warning "is ABSENT when something was reported", and round 2 reversed that:
// tokens and duration_ms are independently optional, so the second fixture here
// (tokens and no duration) is a PARTIAL close and now correctly warns, about the
// duration it will never get. The assertions are unchanged and both still hold,
// but the second one holds for a narrower reason than it was written for:
//
//	first  — a close reporting NOTHING names `tokens` among what it did not get.
//	second — that same reply's text is not reused for a close that DID report
//	         tokens. It passes because the tokens-only warning is phrased about
//	         the missing duration ("the token total", singular noun) rather than
//	         about `tokens`. That makes it a wording tripwire, not a contract
//	         check: a meaning-preserving rephrase to the plural would fail it.
//
// The intent the second assertion was written to carry — "the warning must not
// ride EVERY close, or it stops carrying information" — is now witnessed by
// TestDispatchCloseNextDoesNotWarnOnACompleteClose, which exercises the case that
// actually carries it under this contract: a close passing BOTH fields.
func TestDispatchCloseNextWarnsWhenNoTokensRecorded(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// ============================================================================
// ROUND 2 — the duration-second-class defect.
//
// Round 1 closed revise on one root cause found independently by the refuter and
// coverage: `duration_ms` is a co-equal, independently-optional field in the DATA
// and a second-class citizen in every SUMMARY. No sum is wrong — every failure is
// at the summary/presentation layer, plus four verified surviving mutants on the
// duration axis that let the column break silently.
//
// A duration-only close is VALID INPUT under this contract, not a misuse: the
// composed brief's Addendum 2 item 2 commits the implementation to the mirror
// asymmetry by name ("a scope where every row reported tokens and none reported a
// duration"), and the partial-sum note already fires on either column. A design
// cannot add a second independently-optional field, write a note for one
// asymmetry, and treat the mirror as out of contract.
// ============================================================================

// missingCostNote returns the issues entry that declares a partial sum, or "".
// Identified by the field names it must reconcile — not by prose, which round 2
// rewrites.
func missingCostNote(t *testing.T, env map[string]any) string {
	t.Helper()
	for _, is := range issuesOf(t, env) {
		if strings.Contains(is, "totals.tokens") || strings.Contains(is, "totals.duration_ms") {
			return is
		}
	}
	return ""
}

// claimNamesAxis reports whether every occurrence of `claim` in s is qualified by
// `axis` appearing within `window` bytes after it — "is this superlative told
// which quantity it ranks on?"
func claimNamesAxis(s, claim, axis string, window int) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], claim)
		if j < 0 {
			return true
		}
		j += i
		end := j + len(claim) + window
		if end > len(s) {
			end = len(s)
		}
		if !strings.Contains(strings.ToLower(s[j:end]), axis) {
			return false
		}
		i = j + len(claim)
	}
}

// --- item 1: `next` must not deny data the reply is carrying ----------------

// TestDispatchListNextDoesNotDenyADurationOnlyScope pins required item 1. When
// every row reported a duration and none reported tokens, `next` currently reads
// "totals: no row in this scope reported tokens" — true about tokens, and the
// only thing it says, while the very same reply carries a correct
// totals.duration_ms. `next` is the field the caller routes on, so a summary that
// names only the absent column tells a reader the scope is empty of cost when it
// is not.
func TestDispatchListNextDoesNotDenyADurationOnlyScope(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "review:security", nil, tokensPtr(1000))
	seat(t, cs, 1, "review:validity", nil, tokensPtr(2000))

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	tot := totalsOf(t, env)

	// The data really is there — that is what makes the denial false.
	if got := numField(t, tot, "duration_ms"); got != 3000 {
		t.Fatalf("totals.duration_ms = %d, want 3000 — this test is about the SUMMARY, so the sum "+
			"underneath it must be right first", got)
	}
	if got := numField(t, tot, "tokens_missing"); got != 2 {
		t.Fatalf("totals.tokens_missing = %d, want 2", got)
	}

	next, _ := env["next"].(string)
	if !strings.Contains(strings.ToLower(next), "duration") {
		t.Errorf("next = %q — it names only tokens, and on a duration-only scope that is the one column "+
			"with nothing in it. The reply is carrying totals.duration_ms=3000; `next` is what the caller "+
			"routes on, so a summary that mentions only the absent axis reads as \"no cost was recorded\"", next)
	}
}

// TestDispatchListNextStillNamesTokensWhenTokensWereReported is item 1's control:
// widening `next` to cover duration must not cost it the token summary it
// already gives correctly.
func TestDispatchListNextStillNamesTokensWhenTokensWereReported(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "review:security", tokensPtr(100), tokensPtr(1000))

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	next, _ := env["next"].(string)
	if !strings.Contains(strings.ToLower(next), "token") {
		t.Errorf("next = %q, want it to still name the token total", next)
	}
	if !strings.Contains(next, "100") {
		t.Errorf("next = %q, want it to still carry the token sum 100", next)
	}
}

// --- item 2: a duration-only close must not be told it does not count -------

// TestDispatchCloseNextDoesNotDenyADurationOnlyClose pins required item 2. The
// warning branches on `in.Tokens == nil` alone, so a close reporting
// duration_ms=5000 and no tokens is told it "will not count toward the task's
// dispatch_list totals" — which is false: it counts toward totals.duration_ms and
// toward its bucket's duration. The reply is once-only (the ended_at guard makes a
// second close a not-found), so this is the last thing the lead reads about that
// dispatch, and it is wrong about what was just stored.
func TestDispatchCloseNextDoesNotDenyADurationOnlyClose(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:refuter"})
	id := int64(open["dispatch_id"].(float64))

	closed := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": id, "duration_ms": 5000})
	if closed["ok"] != true {
		t.Fatalf("duration-only close: %v", closed)
	}
	if got, want := closed["duration_ms"], float64(5000); got != want {
		t.Fatalf("close echoed duration_ms = %v, want %v — the value must be stored before its summary "+
			"can be judged", got, want)
	}
	next, _ := closed["next"].(string)

	if strings.Contains(next, "will not count") {
		t.Errorf("next = %q — this close DID record a cost (duration_ms=5000) and it DOES count toward "+
			"totals.duration_ms. Telling the lead otherwise on the one reply it gets is a false statement "+
			"about data the server just wrote", next)
	}
	if !strings.Contains(strings.ToLower(next), "duration") {
		t.Errorf("next = %q — a close that recorded a duration and no tokens should say what it did record; "+
			"the warning has to branch on BOTH fields, not on tokens alone", next)
	}
}

// TestDispatchCloseNextWarnsAboutTheDurationItDidNotGet is the mirror of the
// round-1 tokens warning, and the other half of "branch on both fields": a close
// that reported tokens but no duration has lost the duration just as permanently.
func TestDispatchCloseNextWarnsAboutTheDurationItDidNotGet(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "green"})
	id := int64(open["dispatch_id"].(float64))

	closed := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": id, "tokens": 4200})
	next, _ := closed["next"].(string)
	if !strings.Contains(strings.ToLower(next), "duration") {
		t.Errorf("next = %q — tokens were recorded but duration_ms was not, and the close is once-only, "+
			"so this reply is the last moment that number can be supplied. The round-1 warning covers only "+
			"the tokens half of the same loss", next)
	}
}

// --- item 3: the costliest-first claim must name its axis --------------------

// TestDispatchListRankingClaimNamesItsTokenAxis pins required item 3. The
// comparator ranks on tokens, then dispatch count, then label — duration is not
// an input to it at all. So "ordered costliest-first" is only true of a
// token-denominated cost, and on a duration-only scope the order is decided
// entirely by the tiebreakers while the reply still calls the top buckets the
// costliest.
//
// The bar here is the MINIMUM the round requires: say which axis. Ranking that
// falls back to duration when no row reports tokens is a legitimate richer fix
// and would also satisfy this — what is not acceptable is an unqualified
// superlative. (Tokens and milliseconds are incommensurable; nothing may sum
// them into one score.)
func TestDispatchListRankingClaimNamesItsTokenAxis(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	desc := advertised(t, cs)["dispatch_list"].Description
	if !claimNamesAxis(desc, "costliest", "token", 60) {
		t.Errorf("dispatch_list's description calls the ordering \"costliest\" without naming the axis it "+
			"ranks on. The comparator reads Tokens, then Dispatches, then Label — duration never enters it, "+
			"so on a duration-only scope the \"costliest\" seats are simply the alphabetically-first ones.\n"+
			"description: %s", desc)
	}
}

// TestDispatchListFoldNoteNamesItsRankingAxis is the same claim at runtime: the
// fold declaration tells the reader the 20 kept buckets are "the costliest", and
// that sentence is what a retro acts on when 5 seats were folded away.
func TestDispatchListFoldNoteNamesItsRankingAxis(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	for i := 1; i <= 25; i++ {
		seat(t, cs, 1, fmt.Sprintf("seat%02d", i), tokensPtr(int64((26-i)*100)), nil)
	}
	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})

	var fold string
	for _, is := range issuesOf(t, env) {
		if strings.Contains(is, "by_label_other") {
			fold = is
		}
	}
	if fold == "" {
		t.Fatalf("no fold declaration in issues: %#v", issuesOf(t, env))
	}
	if !claimNamesAxis(fold, "costliest", "token", 60) {
		t.Errorf("the fold declaration calls the kept buckets \"costliest\" without naming the axis: %q\n"+
			"A reader told that 5 seats were dropped as the cheapest has no way to know that a seat which "+
			"reported hours of wall-clock and no tokens sorts as free", fold)
	}
}

// --- item 5: the note must not diagnose running rows as closed --------------

// TestDispatchListMissingNoteDoesNotCallRunningRowsClosed pins required item 5.
// The note's else-branch says every row lacking a cost was "closed without the
// field, or closed before the field existed". At the DEFAULT state=all, a scope
// mixing finished and still-running seats is the ordinary mid-task read, and the
// running rows cannot have a cost yet — only the close writes one. Diagnosing
// them as closed-without-the-field sends the lead looking for a lost value that
// was never due.
func TestDispatchListMissingNoteDoesNotCallRunningRowsClosed(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "green", tokensPtr(500), tokensPtr(1000)) // closed, reported
	callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:security"})

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1}) // state=all, the default
	tot := totalsOf(t, env)
	if got := numField(t, tot, "tokens_missing"); got != 1 {
		t.Fatalf("totals.tokens_missing = %d, want 1 (the still-running seat)", got)
	}

	note := missingCostNote(t, env)
	if note == "" {
		t.Fatalf("no partial-sum note: %#v", issuesOf(t, env))
	}
	if !strings.Contains(strings.ToLower(note), "running") {
		t.Errorf("the partial-sum note attributes the whole gap to closes that omitted the field, but the "+
			"only row missing a cost in this scope is STILL RUNNING and cannot carry one yet: %q\n"+
			"state=all is the default, so a mixed running/closed scope is the normal mid-task read", note)
	}
}

// TestDispatchListMissingNoteDoesNotInventRunningRows is item 5's control: the
// note has to read the scope, not add a running clause to every reply. With every
// row closed, claiming a running row is the same false diagnosis pointed the
// other way.
func TestDispatchListMissingNoteDoesNotInventRunningRows(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "green", tokensPtr(500), tokensPtr(1000))
	seat(t, cs, 1, "review:security", nil, nil) // closed, reported nothing

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	note := missingCostNote(t, env)
	if note == "" {
		t.Fatalf("no partial-sum note: %#v", issuesOf(t, env))
	}
	if strings.Contains(strings.ToLower(note), "running") {
		t.Errorf("every row in this scope is CLOSED, but the note talks about running rows: %q\n"+
			"The clause has to be derived from the scope, not appended unconditionally — an always-on "+
			"running clause is the round-1 defect with the branch inverted", note)
	}
}

// --- item 6: close the four verified surviving duration mutants -------------

// TestDispatchListBucketsCarryDurationTotals kills the "delete the per-bucket
// duration accumulation" mutant. Round 1 asserted bucket tokens and
// tokens_missing and never once read a bucket's duration fields, so both lines
// could be removed with the suite still green — and the per-seat duration is
// precisely what a retro reads to compare a seat that is cheap in tokens and slow
// in wall-clock against one that is the reverse.
func TestDispatchListBucketsCarryDurationTotals(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "review:refuter", tokensPtr(10), tokensPtr(900000))
	seat(t, cs, 1, "review:refuter#2", tokensPtr(20), nil) // same seat, no duration
	seat(t, cs, 1, "review:security", tokensPtr(30), tokensPtr(120000))

	tot := totalsOf(t, callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1}))

	refuter := bucketFor(t, tot, "review:refuter")
	if got := numField(t, refuter, "duration_ms"); got != 900000 {
		t.Errorf("review:refuter bucket duration_ms = %d, want 900000 — a bucket carries its seat's "+
			"wall-clock, not just its tokens", got)
	}
	if got := numField(t, refuter, "duration_ms_missing"); got != 1 {
		t.Errorf("review:refuter bucket duration_ms_missing = %d, want 1 — one of its two rounds reported "+
			"no duration, and the bucket must say so for the same reason the top-level block does", got)
	}
	sec := bucketFor(t, tot, "review:security")
	if got := numField(t, sec, "duration_ms"); got != 120000 {
		t.Errorf("review:security bucket duration_ms = %d, want 120000", got)
	}
	if got := numField(t, sec, "duration_ms_missing"); got != 0 {
		t.Errorf("review:security bucket duration_ms_missing = %d, want 0", got)
	}
}

// TestDispatchListTotalsReconcileOnEveryFieldIncludingDuration kills the "delete
// the by_label_other duration accumulation" mutant. Criterion 5 says the kept
// buckets and the rollup reconcile to the top-level totals; round 1 checked that
// on three of the five fields, and its fixture passed nil duration on EVERY row,
// so the duration columns were all zero and could not drift even in principle.
//
// This fixture is deliberately NON-UNIFORM on both axes and independently missing
// on each: durations vary per row, some rows report tokens and not duration,
// one reports neither — and the folded tail carries a large, non-zero duration, so
// dropping it from the rollup is visible.
func TestDispatchListTotalsReconcileOnEveryFieldIncludingDuration(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	const labels = 25

	// Independently accumulated expectations — a second opinion on the totals,
	// not just an internal consistency check between two server-computed numbers.
	var wantTokens, wantDuration int64
	var wantTokensMissing, wantDurationMissing int
	for i := 1; i <= labels; i++ {
		var tk, du *int64
		if i < labels { // the last label reports no tokens at all
			tk = tokensPtr(int64((labels + 1 - i) * 100))
		}
		if i%4 != 0 { // every fourth row reports no duration
			du = tokensPtr(int64(i) * 1000)
		}
		seat(t, cs, 1, fmt.Sprintf("seat%02d", i), tk, du)
		if tk != nil {
			wantTokens += *tk
		} else {
			wantTokensMissing++
		}
		if du != nil {
			wantDuration += *du
		} else {
			wantDurationMissing++
		}
	}

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	tot := totalsOf(t, env)

	for _, c := range []struct {
		field string
		want  int64
	}{
		{"dispatches", labels},
		{"tokens", wantTokens},
		{"tokens_missing", int64(wantTokensMissing)},
		{"duration_ms", wantDuration},
		{"duration_ms_missing", int64(wantDurationMissing)},
	} {
		if got := numField(t, tot, c.field); got != c.want {
			t.Errorf("totals.%s = %d, want %d", c.field, got, c.want)
		}
	}

	other, ok := tot["by_label_other"].(map[string]any)
	if !ok {
		t.Fatalf("totals has no by_label_other with %d labels in scope; totals carries %v", labels, keysOf(tot))
	}
	// The folded tail must actually carry duration, or the mutant this test
	// exists for is invisible here too.
	if got := numField(t, other, "duration_ms"); got == 0 {
		t.Errorf("by_label_other.duration_ms = 0 — the folded seats reported %d ms between them, and a "+
			"rollup that drops the duration column while keeping the token column is exactly the "+
			"asymmetry round 2 is closing", wantDuration)
	}

	// All FIVE fields reconcile: kept buckets + rollup == the top-level totals.
	sums := map[string]int64{}
	for _, b := range buckets(t, tot) {
		for _, f := range []string{"dispatches", "tokens", "tokens_missing", "duration_ms", "duration_ms_missing"} {
			sums[f] += numField(t, b, f)
		}
	}
	for _, f := range []string{"dispatches", "tokens", "tokens_missing", "duration_ms", "duration_ms_missing"} {
		sums[f] += numField(t, other, f)
		if got := numField(t, tot, f); sums[f] != got {
			t.Errorf("by_label + by_label_other %s = %d, but totals.%s = %d — the cap must FOLD the tail "+
				"on every field, not just the ones round 1 happened to sum", f, sums[f], f, got)
		}
	}
}

// TestDispatchListDeclaresADurationOnlyGap kills the remaining two mutants —
// narrowing the note's fire condition to `tot.TokensMissing > 0`, and deleting
// the duration clause from the note's text. Both survived round 1 because every
// existing issues fixture has tokens missing, so the `||`'s second operand was
// never the deciding one and the duration clause was never the only true part.
//
// This is the scope Addendum 2 item 2 names by hand and that no test constructed:
// EVERY row reports tokens, NONE reports a duration.
func TestDispatchListDeclaresADurationOnlyGap(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	seat(t, cs, 1, "review:security", tokensPtr(100), nil)
	seat(t, cs, 1, "review:validity", tokensPtr(200), nil)
	seat(t, cs, 1, "review:coverage", tokensPtr(300), nil)

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	tot := totalsOf(t, env)

	if got := numField(t, tot, "tokens_missing"); got != 0 {
		t.Fatalf("totals.tokens_missing = %d, want 0 — every row reported tokens in this fixture", got)
	}
	if got := numField(t, tot, "duration_ms_missing"); got != 3 {
		t.Fatalf("totals.duration_ms_missing = %d, want 3", got)
	}
	if got := numField(t, tot, "duration_ms"); got != 0 {
		t.Fatalf("totals.duration_ms = %d, want 0", got)
	}

	issues := issuesOf(t, env)
	if len(issues) != 1 {
		t.Fatalf("issues = %#v, want exactly one entry — the token sum is complete and nothing was capped, "+
			"but totals.duration_ms is a sum over ZERO of 3 rows and that has to declare itself. A reply "+
			"that says nothing here is the silent undercount criterion 2 forbids, one column over", issues)
	}
	note := issues[0]
	// Naming the column SOMEWHERE is not enough. The note's closing remedy
	// sentence says "pass tokens/duration_ms on dispatch_close" unconditionally,
	// so a bare Contains check passes even with the entire count clause deleted —
	// verified: that mutant survived this assertion in its first form. What has to
	// hold is that the sentence naming the column also carries the COUNT of rows
	// that were short, which is the whole no-silent-undercount contract.
	if !countNamedNear(note, "duration_ms", 3, 40) {
		t.Errorf("the declaration never says HOW MANY rows lacked a duration (want 3 stated alongside "+
			"duration_ms): %q\nOn this scope totals.duration_ms is a sum over ZERO of 3 rows; a note that "+
			"names the column only in a closing \"pass duration_ms next time\" remedy has not declared "+
			"the gap", note)
	}
}

// countNamedNear reports whether SOME occurrence of `axis` in s has the decimal
// `count` within `window` bytes on either side — "does the sentence that names
// this column also say how many rows were short?". Deliberately position-based
// rather than phrase-based: round 2 rewrites this note's prose for items 1 and 5,
// so an assertion quoting its wording would break on a correct fix, while one
// quoting nothing at all (a bare Contains) passes on a broken one.
//
// WHAT IT DOES NOT GUARANTEE, and the obligation that puts on the caller: the
// window is a proximity heuristic, so a digit belonging to a NEIGHBOURING clause
// can satisfy it. In this note the token clause sits immediately before the
// duration one, so on a fixture where duration_ms_missing equals the token
// clause's row count, deleting the duration count entirely still matches — the
// helper finds the neighbour's digit. It catches the coarser mutation (the whole
// clause removed) either way, but the finer one only when the caller picks a
// fixture whose count is UNIQUE among every number the note prints:
// task_id, dispatches, rows returned, tokens_missing, dispatches-tokens_missing,
// duration_ms_missing, dispatches-duration_ms_missing.
// TestDispatchListDeclaresADurationOnlyGapWithADistinctCount is the fixture
// chosen to satisfy that, and the reason it exists beside the simpler one.
func countNamedNear(s, axis string, count, window int) bool {
	needle := fmt.Sprintf("%d", count)
	for i := 0; ; {
		j := strings.Index(s[i:], axis)
		if j < 0 {
			return false
		}
		j += i
		lo, hi := j-window, j+len(axis)+window
		if lo < 0 {
			lo = 0
		}
		if hi > len(s) {
			hi = len(s)
		}
		if strings.Contains(s[lo:hi], needle) {
			return true
		}
		i = j + len(axis)
	}
}

// TestDispatchCloseNextDoesNotWarnOnACompleteClose restores an intent that round
// 2 left uncovered.
//
// Round 1's TestDispatchCloseNextWarnsWhenNoTokensRecorded was written to hold
// two things: a close missing tokens warns, and — its second assertion — "the
// warning must not ride every close, or it stops carrying information". It
// expressed the second half with a close passing `tokens` and nothing else,
// because under round 1's contract that WAS a complete close.
//
// Round 2 changed what complete means. Both fields are independently optional, so
// a tokens-only close is now a PARTIAL close and correctly warns — about the
// duration it will never get. That round-1 assertion still passes, and still
// correctly pins the tokens-missing half, but it no longer witnesses the
// "not every close" half: its fixture moved to the other side of the line. No
// test exercised the case that carries that intent now — a close passing BOTH
// fields — which is a gap in meaning hiding behind a green tick.
//
// This is that case. Nothing was lost on a complete close, so there is nothing to
// warn about: no field reported absent, and above all no permanence clause. That
// clause ("the close is once-only") is the warning's whole point — it says a
// number can never be supplied again — and attaching it to a close that supplied
// both is the same class of false statement round 2 removed from the duration-only
// reply.
func TestDispatchCloseNextDoesNotWarnOnACompleteClose(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)

	// A partial close first, to have this run's own warning in hand rather than a
	// remembered one — the comparison below is against what the server actually
	// says today, not against a string this test hard-codes.
	openPartial := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "investigate"})
	partial := callEnvelope(t, cs, "dispatch_close", map[string]any{
		"dispatch_id": int64(openPartial["dispatch_id"].(float64)), "tokens": 4200})
	partialNext, _ := partial["next"].(string)

	openFull := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "review:refuter"})
	complete := callEnvelope(t, cs, "dispatch_close", map[string]any{
		"dispatch_id": int64(openFull["dispatch_id"].(float64)), "tokens": 4200, "duration_ms": 60000})
	if complete["ok"] != true {
		t.Fatalf("complete close: %v", complete)
	}
	// Grounding: this really is a complete close — both values were recorded.
	if got, want := complete["tokens"], float64(4200); got != want {
		t.Fatalf("complete close echoed tokens = %v, want %v", got, want)
	}
	if got, want := complete["duration_ms"], float64(60000); got != want {
		t.Fatalf("complete close echoed duration_ms = %v, want %v", got, want)
	}
	next, _ := complete["next"].(string)

	// The permanence clause is the warning's signature: every partial close ends
	// with it, and it means "this number is gone for good". Nothing is gone here.
	if strings.Contains(strings.ToLower(next), "once-only") {
		t.Errorf("next = %q — this close passed BOTH tokens and duration_ms, so nothing was lost and the "+
			"once-only permanence clause has nothing to warn about. A warning on every close is a warning "+
			"that carries no information, which is the intent round 1 wrote down and round 2 left "+
			"unwitnessed once a tokens-only close became a partial one", next)
	}
	// And neither field may be reported absent, because neither is.
	for _, absent := range []string{"no `tokens`", "no `duration_ms`", "no cost recorded"} {
		if strings.Contains(next, absent) {
			t.Errorf("next = %q — it reports %q on a close that supplied both fields", next, absent)
		}
	}
	// Structural: a complete close and a partial one must not land on the same
	// sentence, or the switch is not branching on what it claims to.
	if next == partialNext {
		t.Errorf("a complete close and a tokens-only close both got next = %q — the reply does not "+
			"distinguish the case where nothing is missing from the case where a number was lost forever", next)
	}
}

// TestDispatchListDeclaresADurationOnlyGapWithADistinctCount is the strengthened
// twin of TestDispatchListDeclaresADurationOnlyGap, and it exists because that
// test's fixture cannot express what this one needs.
//
// There, every row reports tokens and none reports a duration — the scope
// Addendum 2 item 2 names — which forces duration_ms_missing to EQUAL the
// dispatch count, the returned-row count and the tokens-summed count. Four
// identical numbers in one sentence, so countNamedNear's window is satisfied by
// the token clause's digit next door: delete the duration count and the guard
// still matches. That test stays exactly as it is (it is the named scope, and it
// kills the fire-condition mutant); this one changes the ONE variable it cannot —
// it lets some rows report a duration, so duration_ms_missing becomes a number
// that appears nowhere else in the note.
//
// 9 dispatches, all reporting tokens, 2 reporting no duration. The note then
// prints task_id=1, dispatches=9, returned=9, tokens_missing=0, tokens_summed=9,
// duration_ms_missing=2, duration_summed=7 — and 2 is unique among them, so a
// match can only come from the duration clause's own count.
func TestDispatchListDeclaresADurationOnlyGapWithADistinctCount(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)
	const seats, noDuration = 9, 2
	for i := 1; i <= seats; i++ {
		var dur *int64
		if i > noDuration {
			dur = tokensPtr(int64(i) * 1000)
		}
		seat(t, cs, 1, fmt.Sprintf("seat%02d", i), tokensPtr(int64(i)*10), dur)
	}

	env := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1})
	tot := totalsOf(t, env)

	if got := numField(t, tot, "tokens_missing"); got != 0 {
		t.Fatalf("totals.tokens_missing = %d, want 0 — every row reports tokens, so the note can only be "+
			"firing on the duration axis", got)
	}
	if got := numField(t, tot, "duration_ms_missing"); got != noDuration {
		t.Fatalf("totals.duration_ms_missing = %d, want %d", got, noDuration)
	}
	if got := numField(t, tot, "dispatches"); got != seats {
		t.Fatalf("totals.dispatches = %d, want %d", got, seats)
	}

	issues := issuesOf(t, env)
	if len(issues) != 1 {
		t.Fatalf("issues = %#v, want exactly one entry — nothing was capped and no bucket was folded, but "+
			"2 of 9 rows reported no duration, so totals.duration_ms is a partial sum and must declare itself",
			issues)
	}
	note := issues[0]

	// The count that identifies the duration gap must live in the sentence that
	// names the duration column. With duration_ms_missing unique in this note,
	// nothing else can supply the digit.
	if !countNamedNear(note, "duration_ms", noDuration, 40) {
		t.Errorf("the note names duration_ms but never states its gap of %d beside it: %q\n"+
			"Every other number the note prints here is 0, 1, 7 or 9, so a match on %d can only come from "+
			"the duration clause's own count — which is exactly what the no-silent-undercount contract "+
			"requires the reader to be told", noDuration, note, noDuration)
	}
	// Sanity on the fixture's own premise: if a later edit made 2 ambiguous, this
	// test would quietly weaken back into the one it was written to strengthen.
	for _, collision := range []int{seats, seats - noDuration, 0} {
		if collision == noDuration {
			t.Fatalf("fixture no longer isolates the duration count: %d collides with another number the "+
				"note prints, so countNamedNear could match a neighbouring clause's digit", noDuration)
		}
	}
}

// TestDispatchCloseNextOnABareCloseIsItsOwnCase closes the last unguarded branch
// of the four-way switch. Deleting the both-nil arm is invisible to every other
// test: a close reporting NEITHER field then falls through to the tokens-missing
// arm and is told it "is summed into the duration total but not the token one" —
// false, because it reported no duration either, so it is summed into nothing.
// The round-1 assertion cannot see it, since that text contains "tokens" too and
// a bare Contains is all it checks.
//
// So the guard is structural, in the shape that already worked for the complete
// close: all three partial replies are captured live in one run and must be
// mutually distinct. A bare close reading identically to a duration-only close is
// the fallthrough, stated as a property rather than as a quoted sentence.
func TestDispatchCloseNextOnABareCloseIsItsOwnCase(t *testing.T) {
	t.Parallel()
	cs := oneTask(t)

	closeWith := func(label string, args map[string]any) string {
		t.Helper()
		open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": label})
		args["dispatch_id"] = int64(open["dispatch_id"].(float64))
		env := callEnvelope(t, cs, "dispatch_close", args)
		if env["ok"] != true {
			t.Fatalf("close %s: %v", label, env)
		}
		s, _ := env["next"].(string)
		return s
	}

	bare := closeWith("investigate", map[string]any{})
	tokensOnly := closeWith("green", map[string]any{"tokens": 4200})
	durationOnly := closeWith("review:refuter", map[string]any{"duration_ms": 60000})

	// A close that reported nothing joins NEITHER total, so it must not be handed
	// either partial sentence — both of those say the seat was summed somewhere.
	if bare == durationOnly {
		t.Errorf("a bare close and a duration-only close both got next = %q — the bare close reported no "+
			"duration, so telling it that it was \"summed into the duration total\" is false about the row "+
			"just written. This is what deleting the both-nil arm of the switch looks like from outside", bare)
	}
	if bare == tokensOnly {
		t.Errorf("a bare close and a tokens-only close both got next = %q — the bare close reported no "+
			"tokens either", bare)
	}
	// And it must name BOTH fields, because both are what the lead failed to pass
	// and the close is once-only. The tokens-missing sentence names only one.
	for _, field := range []string{"tokens", "duration_ms"} {
		if !strings.Contains(bare, field) {
			t.Errorf("a bare close's next never mentions %q: %q\nNothing was recorded, so both fields are "+
				"lost for good and both have to be named — a message that lists one reads as though the "+
				"other landed", field, bare)
		}
	}
	// Guard the guard: the three partial cases must stay three.
	if tokensOnly == durationOnly {
		t.Errorf("a tokens-only and a duration-only close got the same next = %q", tokensOnly)
	}
}
