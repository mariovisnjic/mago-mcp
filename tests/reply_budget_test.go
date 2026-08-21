// Reply-layer byte budget (task 92): no reply leaving the server exceeds the
// declared byte ceiling — whatever the row count, whatever the field contents,
// whatever the refusal path. Two layers share one constant: reply.Emit's
// structural budget (the quality layer — a truncated envelope stays a
// decodable envelope with an actionable note) and the receiving middleware in
// tools.NewServer (the enforcement layer — the only reach into pre-handler
// validation errors, raw handler errors and the unknown-tool protocol error).
package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxReplyBytes is the declared reply ceiling — the exported contract itself,
// so every size assertion below moves with it. What pins its VALUE is
// TestReplyCeilingIsPinned's literal: without that, a mutant relaxing the
// constant would relax these assertions in the same stroke and stay green.
const maxReplyBytes = tools.MaxReplyBytes

// maxNextBytes is task 156's declared per-reply budget for STATIC `next`
// guidance text (AC1) — the exported contract itself, mirroring
// maxReplyBytes's own pattern above. tools.MaxNextBytes does not exist yet
// (production is still at the `design` stage) — this reference is
// deliberately RED, the whole `tests` package failing to build, until the
// green stage adds it. See TestEveryReplyNextIsBounded below.
const maxNextBytes = tools.MaxNextBytes

// reviewCloseReviseNextBudget is task 156 AC1's ONE documented allow-list
// entry: review_close's revise-decision `next` is the sole reply the next
// round's reader is guaranteed to see (review_close.go's own long-standing
// design comment), and bundles four independently-pinned instructions (the
// pre-mortem gate, the required-findings pointer, the commit-binding
// reminder, and the severity-floor state) that existing tests
// (tests/premortem_test.go, tests/findings_test.go,
// tests/round_metadata_round2_test.go) each require independently — so it
// cannot land under the flat maxNextBytes budget without dropping one of
// them. It is measured against instructionRegion(next) — the SERVER's own
// prose, up to the first `«` fence marker — never the raw string: a
// caller-recorded termination_rule is caller DATA, already bounded
// separately at write time by maxTerminationRuleBytes (2048), and AC3
// requires it echo in full, which is irreconcilable with any small
// static-prose budget by design. See
// TestReviewCloseReviseNextStaticProseUnderBudget in next_budget_test.go.
const reviewCloseReviseNextBudget = 850

// callRaw calls a tool and returns the raw result — no envelope decoding, so
// it can measure replies that are not envelopes at all (the pre-handler
// validation error is plain text).
func callRaw(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res
}

// replySizes measures a result both ways: the marshaled CallToolResult (what
// the JSON-RPC response's `result` carries) and the summed text-content bytes
// (what a token-counting client reads). The budget is asserted against the
// marshaled form — the larger of the two, wrapper included.
func replySizes(t *testing.T, res *mcp.CallToolResult) (resultJSON, textBytes int) {
	t.Helper()
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			textBytes += len(tc.Text)
		}
	}
	return len(b), textBytes
}

// envelopeOf decodes a result's single text block as a reply envelope. Part of
// the budget's contract: a truncated envelope is still a decodable envelope,
// never chopped JSON.
func envelopeOf(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("want 1 content block, got %d", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("want *mcp.TextContent, got %T", res.Content[0])
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &env); err != nil {
		head := tc.Text
		if len(head) > 200 {
			head = head[:200]
		}
		t.Fatalf("reply is not a decodable envelope (%d bytes): %v\nhead: %q", len(tc.Text), err, head)
	}
	return env
}

// truncationNote returns the first issues entry declaring a truncation, or ""
// — the budget's contract is that a reply it shrank SAYS so in `issues`.
func truncationNote(t *testing.T, env map[string]any) string {
	t.Helper()
	for _, is := range issuesOf(t, env) {
		if strings.Contains(strings.ToLower(is), "truncat") {
			return is
		}
	}
	return ""
}

// composeWalkArgs builds arguments for one advertised tool from its own
// schema. violate=false fills every property schema-validly (first enum value
// for enums, a 70 KB string for free strings, 1 for numbers, true for
// booleans); violate=true plants the 70 KB string on the first NON-string
// property instead, so the SDK's pre-handler type validation fires. The bool
// reports whether a violating property existed.
func composeWalkArgs(schema map[string]any, huge string, violate bool) (map[string]any, bool) {
	args := map[string]any{}
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
		return args, false
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)

	planted := false
	for _, name := range names {
		p, _ := props[name].(map[string]any)
		if p == nil {
			continue
		}
		ptype, _ := p["type"].(string)
		if violate && !planted && ptype != "string" && ptype != "" && ptype != "object" && ptype != "array" {
			args[name] = huge // a 70 KB string where the schema says integer/number/boolean
			planted = true
			continue
		}
		if enum, ok := p["enum"].([]any); ok && len(enum) > 0 {
			args[name] = enum[0]
			continue
		}
		switch ptype {
		case "string":
			args[name] = huge
		case "integer", "number":
			args[name] = 1
		case "boolean":
			args[name] = true
		}
	}
	return args, planted
}

// TestEveryReplyLeavingTheServerIsBounded is the registry-walking guard
// (acceptance criterion 5): it enumerates the echo sites instead of listing
// the ones someone remembered. For EVERY advertised tool it makes two calls
// composed from the tool's own advertised schema — a schema-valid call with
// every free string at 70 KB, and a schema-VIOLATING call with 70 KB planted
// on a non-string property (the pre-handler type echo fires on any tool with
// an integer property, which is all of them but ping) — and asserts no reply
// exceeds the ceiling. A tool added next month joins this walk by being
// registered; nothing here needs to remember it.
func TestEveryReplyLeavingTheServerIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "walk", "brief": "the ask."})
	huge := strings.Repeat("s", 70*1024)

	tools := advertised(t, cs)
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		schema := toolSchema(t, tools[name])

		validArgs, _ := composeWalkArgs(schema, huge, false)
		res := callRaw(t, cs, name, validArgs)
		if rj, tb := replySizes(t, res); rj > maxReplyBytes {
			t.Errorf("%s (schema-valid, 70KB strings): reply is %d B marshaled / %d B text — over the %d B ceiling",
				name, rj, tb, maxReplyBytes)
		}

		violArgs, planted := composeWalkArgs(schema, huge, true)
		if !planted {
			continue // no non-string property to violate (ping)
		}
		res = callRaw(t, cs, name, violArgs)
		if rj, tb := replySizes(t, res); rj > maxReplyBytes {
			t.Errorf("%s (schema-violating, 70KB on a non-string property): pre-handler reply is %d B marshaled / %d B text — over the %d B ceiling; "+
				"no handler code can reach this path, only a bound around the MCP layer can",
				name, rj, tb, maxReplyBytes)
		}
	}
}

// TestPreHandlerSchemaErrorIsBounded is acceptance criterion 2's named probe:
// finding_record declares `seat` as an enum, the SDK validates it BEFORE the
// handler runs, and jsonschema-go's enum error interpolates the whole
// instance (validate.go:145) — measured 71,841 B for a 70 KB seat, the exact
// figure tools.go cites as the bug truncEcho was added to fix. The reply must
// come back under the ceiling, and the surviving head must still carry the
// diagnostic (the keyword naming WHICH constraint failed) — truncation takes
// the echoed instance, not the error's meaning.
func TestPreHandlerSchemaErrorIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "probe", "brief": "the ask."})
	huge := strings.Repeat("s", 70*1024)

	res := callRaw(t, cs, "finding_record", map[string]any{
		"task_id": 1, "seat": huge, "title": "t", "narrative": "n", "citation": "c", "class": "defect"})
	if !res.IsError {
		t.Fatalf("finding_record with a 70KB seat was accepted — the enum should have refused it before the handler ran")
	}
	rj, tb := replySizes(t, res)
	if rj > maxReplyBytes {
		t.Errorf("pre-handler enum refusal is %d B marshaled / %d B text — over the %d B ceiling", rj, tb, maxReplyBytes)
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		head := tc.Text
		if len(head) > 512 {
			head = head[:512]
		}
		if !strings.Contains(head, "enum") {
			t.Errorf("the bounded validation error lost its diagnostic: the first 512 bytes no longer name the "+
				"failed constraint (want %q somewhere in %q)", "enum", head)
		}
	}
}

// TestFindingResolveSuccessEchoIsBounded is addendum-1 F2: finding_resolve's
// SUCCESS reply carries f.Title and f.Resolution raw
// (finding_resolve.go:70,:72), and the 64 KB arrived in a DIFFERENT call than
// the one being answered — the resolving caller cannot predict its reply size
// from its own arguments, so only a bound at emit time reaches it. Measured
// today: 131,423 B of text for one legal resolve.
func TestFindingResolveSuccessEchoIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "probe", "brief": "the ask."})
	kb64 := strings.Repeat("x", 64*1024)

	env := callEnvelope(t, cs, "finding_record", map[string]any{
		"task_id": 1, "seat": "author", "title": kb64, "narrative": "n", "citation": "c", "class": "latent-note"})
	fid, _ := env["finding_id"].(float64)
	if fid == 0 {
		t.Fatalf("finding_record with a 64KB title (a LEGAL field by the tool's own statement) refused: %v", env["issues"])
	}

	res := callRaw(t, cs, "finding_resolve", map[string]any{
		"finding_id": int64(fid), "status": "resolved", "resolution": kb64})
	rj, tb := replySizes(t, res)
	if rj > maxReplyBytes {
		t.Errorf("finding_resolve SUCCESS reply is %d B marshaled / %d B text — over the %d B ceiling: the 64KB "+
			"title and 64KB resolution ride back raw", rj, tb, maxReplyBytes)
	}
	renv := envelopeOf(t, res) // a truncated envelope must still decode
	if renv["ok"] != true {
		t.Fatalf("resolve not ok: %v", renv["issues"])
	}
	if truncationNote(t, renv) == "" {
		t.Errorf("the reply was (or should have been) shrunk to fit the ceiling, but issues = %v carries no "+
			"truncation declaration — the caller must be told what was cut and how to get the rest", issuesOf(t, renv))
	}
}

// TestMultiRowPayloadIsBounded is R-2 and addendum-1 F4: a row count cannot
// bound a payload whose per-row size is free text. Three findings each
// carrying a legal 64 KB title AND 64 KB citation measure ~394 KB through
// finding_list at limit=3 — over the ceiling at EVERY projection, because
// title and citation are verbatim in all of them (store/manifest.go:379-394)
// — and task_read's findings section caps ROWS (maxReadFindings=20,
// task_read.go:82), not bytes.
func TestMultiRowPayloadIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "probe", "brief": "the ask."})
	kb64t := strings.Repeat("t", 64*1024)
	kb64c := strings.Repeat("c", 64*1024)

	for i := 0; i < 3; i++ {
		env := callEnvelope(t, cs, "finding_record", map[string]any{
			"task_id": 1, "seat": "author", "title": kb64t, "narrative": "n", "citation": kb64c, "class": "latent-note"})
		if env["ok"] != true {
			t.Fatalf("finding_record row %d refused: %v", i, env["issues"])
		}
	}

	res := callRaw(t, cs, "finding_list", map[string]any{"task_id": 1, "detail": "lean", "limit": 3})
	if rj, tb := replySizes(t, res); rj > maxReplyBytes {
		t.Errorf("finding_list(detail=lean, limit=3) over three legal rows is %d B marshaled / %d B text — over "+
			"the %d B ceiling; the row cap held and the reply still outran a real client's refusal threshold",
			rj, tb, maxReplyBytes)
	}

	res = callRaw(t, cs, "task_read", map[string]any{"task_id": 1, "detail": "manifest", "sections": []string{"findings"}})
	if rj, tb := replySizes(t, res); rj > maxReplyBytes {
		t.Errorf("task_read(detail=manifest, sections=[findings]) is %d B marshaled / %d B text — over the %d B "+
			"ceiling; the manifest projection is not cheaper because title/citation/resolution are verbatim in it",
			rj, tb, maxReplyBytes)
	}
}

// TestUnknownToolErrorIsBounded: calling a tool whose name is 70 KB of junk
// answers a PROTOCOL error interpolating the whole name (go-sdk
// server.go:750, `unknown tool %q`) — 71,717 B measured at the client. This
// is neither an envelope nor a handler reply; only the middleware layer sees
// it (as a typed-nil *mcp.CallToolResult beside a non-nil error — the
// implementation must guard that or panic).
func TestUnknownToolErrorIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	huge := strings.Repeat("z", 70*1024)

	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: huge, Arguments: map[string]any{}})
	if err == nil {
		t.Fatalf("calling a 70KB-named tool unexpectedly succeeded")
	}
	if n := len(err.Error()); n > maxReplyBytes {
		head := err.Error()
		if len(head) > 120 {
			head = head[:120]
		}
		t.Errorf("unknown-tool error is %d B — over the %d B ceiling; the requested name rides back whole "+
			"(head: %q)", n, maxReplyBytes, head)
	}
}

// TestTruncationInstructionIsHonoured is acceptance criterion 1's second
// clause: when the bound fires, the caller is told what was truncated and how
// to get the rest — and that instruction must be one the tool actually
// honours. 100 individually small rows (~750 B each on the wire) aggregate
// past the ceiling at limit=100; the truncated reply must declare the cut and
// name a working route (a smaller limit, the keyset cursor, or a narrower
// detail); the second half of the test then TAKES a smaller-limit read and
// shows it fits, and that the cursor is offered for the tail — so the route
// exists whether or not the wording names the same one.
func TestTruncationInstructionIsHonoured(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "probe", "brief": "the ask."})
	pad := strings.Repeat("t", 400)

	for i := 0; i < 100; i++ {
		env := callEnvelope(t, cs, "finding_record", map[string]any{
			"task_id": 1, "seat": "author", "title": fmt.Sprintf("%03d-%s", i, pad),
			"narrative": "n", "citation": "f.go:1", "class": "latent-note"})
		if env["ok"] != true {
			t.Fatalf("finding_record row %d refused: %v", i, env["issues"])
		}
	}

	// The aggregate read: over the ceiling as one reply.
	res := callRaw(t, cs, "finding_list", map[string]any{"task_id": 1, "detail": "lean", "limit": 100})
	rj, tb := replySizes(t, res)
	if rj > maxReplyBytes {
		t.Errorf("finding_list(limit=100) over 100 small rows is %d B marshaled / %d B text — over the %d B ceiling",
			rj, tb, maxReplyBytes)
	}
	env := envelopeOf(t, res)
	note := truncationNote(t, env)
	if note == "" {
		t.Errorf("an over-ceiling aggregate came back with no truncation declaration in issues = %v — the bound "+
			"must say it fired", issuesOf(t, env))
	} else if !strings.Contains(note, "limit") && !strings.Contains(note, "cursor") && !strings.Contains(note, "detail") {
		t.Errorf("the truncation note names no route this tool honours (want `limit`, `cursor` or `detail` in %q)", note)
	}

	// The honoured route, taken: a smaller limit fits under the ceiling whole,
	// and the keyset cursor (task 91) is offered for the tail.
	res = callRaw(t, cs, "finding_list", map[string]any{"task_id": 1, "detail": "lean", "limit": 20})
	rj, _ = replySizes(t, res)
	if rj > maxReplyBytes {
		t.Errorf("the narrower follow-up read (limit=20) is %d B — over the ceiling; the instruction the note "+
			"gives must actually work", rj)
	}
	fenv := envelopeOf(t, res)
	if fenv["ok"] != true {
		t.Fatalf("follow-up finding_list(limit=20) not ok: %v", fenv["issues"])
	}
	if count, _ := fenv["count"].(float64); count != 20 {
		t.Errorf("follow-up count = %v, want 20 — the paged read must return full rows, not another truncation", fenv["count"])
	}
	if _, ok := fenv["next_cursor"]; !ok {
		t.Errorf("follow-up reply carries no next_cursor — the tail past the smaller limit must stay reachable")
	}
}

// TestReplyCeilingIsPinned pins the ceiling itself, so a mutant that relaxes
// the constant (ceiling ×10 passes a 71 KB reply untouched) goes red here even
// though every other test still sees "a" bound: those assert against the
// constant and would relax WITH it. Two halves, both load-bearing — the
// literal pin catches the constant moving; the observed probe catches an
// enforcement layer that stopped consulting it.
func TestReplyCeilingIsPinned(t *testing.T) {
	t.Parallel()
	if tools.MaxReplyBytes != 32*1024 {
		t.Errorf("tools.MaxReplyBytes = %d, want the declared 32768 — changing the ceiling is a contract "+
			"change: re-derive the headroom (client token limit, escape expansion) before moving this pin",
			tools.MaxReplyBytes)
	}

	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "pin", "brief": "the ask."})
	huge := strings.Repeat("s", 70*1024)

	res := callRaw(t, cs, "finding_record", map[string]any{
		"task_id": 1, "seat": huge, "title": "t", "narrative": "n", "citation": "c", "class": "defect"})
	if rj, tb := replySizes(t, res); rj > 32768 {
		t.Errorf("the 70KB probe reply is %d B marshaled / %d B text — the enforced ceiling is not 32,768 B", rj, tb)
	}
}

// TestByteTrimDeadEndNamesTheBlockerAndTheTailIsReachable is round 1's MED-1
// (finding 67, required): a 30-64 KiB title or citation is ACCEPTED input —
// tooLong refuses only >64 KiB — and when such a row is NEXT in keyset order,
// trimPageToBudget drops it, count lands at 0, the cursor is withheld, and
// every row BEHIND the blocker is unreachable through advertised routes. The
// count==0 note today offers "its sizes are readable at detail=lean
// (narrative_bytes)", which is FALSE for a title/citation blocker (lean drops
// only the narrative — the re-read loops), and it names no row, so the caller
// can neither finding_resolve the blocker nor hand a cursor past it. Concrete
// stakes: finding_list(task_id=N, required=true) — the revise-round
// required-items read — dead-ends before later required findings.
//
// The pinned contract: the dead-end reply must (a) NAME the blocking row —
// its coordinates as the advertised cursor pair (after_task_id=…, after_id=…)
// plus its per-field sizes (title_bytes/citation_bytes/narrative_bytes) — and
// (b) offer a remedy true for EVERY trigger field: finding_resolve the named
// row, or pass the advertised pair to page past it — an EXPLICIT,
// caller-elected skip, so no structured next_cursor rides the reply (a silent
// skip is the invariant the trim exists to protect). (b) is proven by taking
// the route, not by reading it.
func TestByteTrimDeadEndNamesTheBlockerAndTheTailIsReachable(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	big := strings.Repeat("b", 40*1024) // accepted (≤64 KiB), alone over the rows budget

	for _, c := range []struct {
		name     string
		field    string         // the oversized field on the blocking row
		blocker  map[string]any // finding_record args for the blocker, task_id/seat/class added below
		tail     map[string]any // the small row recorded behind it
		list     map[string]any // the read that dead-ends, task_id added below
		fieldLen int
	}{
		{"oversized title", "title",
			map[string]any{"title": big, "narrative": "n", "citation": "f.go:1"},
			map[string]any{"title": "small row behind the blocker", "narrative": "n", "citation": "f.go:2"},
			map[string]any{"detail": "lean", "limit": 1}, len(big)},
		{"oversized citation", "citation",
			map[string]any{"title": "blocker by citation", "narrative": "n", "citation": big},
			map[string]any{"title": "small row behind the blocker", "narrative": "n", "citation": "f.go:2"},
			map[string]any{"detail": "lean", "limit": 1}, len(big)},
		{"oversized required row ahead of a required row", "title",
			map[string]any{"title": big, "narrative": "n", "citation": "f.go:1", "required": true, "round": 1},
			map[string]any{"title": "later required item", "narrative": "n", "citation": "f.go:2", "required": true, "round": 1},
			map[string]any{"detail": "lean", "required": true}, len(big)},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "blocked tail", "brief": "the ask."})
			taskID := int64(env["task_id"].(float64))

			rec := func(args map[string]any) int64 {
				t.Helper()
				a := map[string]any{"task_id": taskID, "seat": "author", "class": "latent-note"}
				for k, v := range args {
					a[k] = v
				}
				r := callEnvelope(t, cs, "finding_record", a)
				if r["ok"] != true {
					t.Fatalf("finding_record(%v) refused: %v — every field here is under the 64 KiB cap, so this "+
						"is ACCEPTED input by the tool's own statement", args, r["issues"])
				}
				return int64(r["finding_id"].(float64))
			}
			blockerID := rec(c.blocker)
			tailID := rec(c.tail)

			list := map[string]any{"task_id": taskID}
			for k, v := range c.list {
				list[k] = v
			}
			env = callEnvelope(t, cs, "finding_list", list)
			if env["ok"] != true {
				t.Fatalf("finding_list(%v) not ok: %v — a dead-ended read is still a LEGAL read", list, env)
			}
			// Non-vacuity: the dead end under test must actually occur — the blocker
			// alone busts the rows budget, so count is 0 with a tail outstanding.
			if count, total := int(num(t, env, "count")), int(num(t, env, "total")); count != 0 || total < 2 {
				t.Fatalf("count=%d total=%d, want the 0-of-≥2 dead end this fixture builds — without it the "+
					"assertions below prove nothing", count, total)
			}
			if _, _, present := nextCursor(t, env); present {
				t.Errorf("the dead-end reply carries a structured next_cursor — skipping an undelivered row must " +
					"stay a caller-ELECTED act (the pair belongs in the note), or the no-silent-skip invariant is gone")
			}

			note := strings.Join(issuesOf(t, env), " | ")
			if note == "" {
				t.Fatalf("the dead-end reply declares nothing in issues — a silent 0-of-%v", env["total"])
			}
			// (a) the blocking row is NAMED: its coordinates as the advertised cursor
			// pair, so the remedy is pasteable, and its per-field sizes, so the caller
			// can see WHICH field blocks without a re-read that would loop.
			for _, want := range []string{
				fmt.Sprintf("after_task_id=%d", taskID),
				fmt.Sprintf("after_id=%d", blockerID),
				fmt.Sprintf("%s_bytes=%d", c.field, c.fieldLen),
				"title_bytes=", "citation_bytes=", "narrative_bytes=",
			} {
				if !strings.Contains(note, want) {
					t.Errorf("the dead-end note does not carry %q — without the blocker's coordinates and per-field "+
						"sizes the caller can neither finding_resolve it nor elect to skip it: %q", want, note)
				}
			}
			// The remedy must hold for EVERY trigger field: "readable at detail=lean"
			// is true only when the heavy field is the narrative, and for a title or
			// citation blocker it sends the caller in a circle.
			if strings.Contains(note, "readable at detail=lean") {
				t.Errorf("the note still offers the lean re-read as the remedy — for a %s blocker that read returns "+
					"this same dead end: %q", c.field, note)
			}

			// (b) the advertised route, TAKEN: the caller elects to skip the named row
			// by passing exactly the pair the note advertises, and the tail behind the
			// blocker comes back.
			skip := map[string]any{"after_task_id": taskID, "after_id": blockerID}
			for k, v := range list {
				skip[k] = v
			}
			page2 := callEnvelope(t, cs, "finding_list", skip)
			if page2["ok"] != true {
				t.Fatalf("the elected skip (after the named blocker) is REFUSED: %v", page2)
			}
			rows := rowsOf(t, page2, "findings")
			if len(rows) == 0 {
				t.Fatalf("the elected skip returned no rows — the tail behind the blocker exists (total=%v) and "+
					"must be reachable through the advertised route", env["total"])
			}
			if got := int64(num(t, rows[0], "id")); got != tailID {
				t.Errorf("the skip's first row is id %d, want the tail row %d recorded behind the blocker — the "+
					"pair must land exactly past the named row, no further", got, tailID)
			}
		})
	}
}

// TestByteTrimDeadEndOnTheResolvedSetCountsTheResolution is round 2's finding
// 71 (validity, required): the dead-end note names title_bytes, citation_bytes
// and narrative_bytes — and omits `resolution`, the FOURTH free-text column,
// verbatim in BOTH projections, legal to 64 KiB, and non-empty exactly and
// only on CLOSED findings. So on a status=resolved read, a blocker whose
// weight IS its resolution produces a note that declares a 32,768-byte
// overflow while naming ~36 bytes of sizes — self-contradictory, and the one
// reader it misleads is the one auditing closed rows. The pinned contract:
// all FOUR size keys, the blocking field's exact count among them; and — the
// branch round 2 left untested — the resolved-set read offers the SKIP ONLY,
// never finding_resolve (the blocker already left open; re-resolving is
// refused by the tool itself).
func TestByteTrimDeadEndOnTheResolvedSetCountsTheResolution(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	bigRes := strings.Repeat("r", 40*1024) // accepted by finding_resolve (≤64 KiB), alone over the rows budget

	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "resolved blocker", "brief": "the ask."})
	taskID := int64(env["task_id"].(float64))

	rec := func(title string) int64 {
		t.Helper()
		r := callEnvelope(t, cs, "finding_record", map[string]any{
			"task_id": taskID, "seat": "author", "class": "latent-note",
			"title": title, "narrative": "n", "citation": "f.go:1"})
		if r["ok"] != true {
			t.Fatalf("finding_record refused: %v", r["issues"])
		}
		return int64(r["finding_id"].(float64))
	}
	resolve := func(id int64, resolution string) {
		t.Helper()
		r := resolveFinding(t, cs, map[string]any{"finding_id": id, "status": "resolved", "resolution": resolution})
		if r["ok"] != true {
			t.Fatalf("finding_resolve(%d) refused: %v — a %d-byte resolution is ACCEPTED input by the tool's "+
				"own statement", id, r["issues"], len(resolution))
		}
	}
	blockerID := rec("blocker, closed with an oversized resolution")
	resolve(blockerID, bigRes)
	tailID := rec("tail row, closed small")
	resolve(tailID, "closed by task 92 round 3")

	list := map[string]any{"task_id": taskID, "status": "resolved", "detail": "lean", "limit": 1}
	env = callEnvelope(t, cs, "finding_list", list)
	if env["ok"] != true {
		t.Fatalf("finding_list(%v) not ok: %v", list, env)
	}
	// Non-vacuity: the resolved-set dead end must actually occur — the blocker's
	// resolution alone busts the rows budget at lean, where resolution is verbatim.
	if count, total := int(num(t, env, "count")), int(num(t, env, "total")); count != 0 || total < 2 {
		t.Fatalf("count=%d total=%d, want the 0-of-≥2 dead end — the 40 KiB resolution must sink the row at "+
			"every projection, or finding 71's premise is wrong", count, total)
	}
	if _, _, present := nextCursor(t, env); present {
		t.Errorf("the dead-end reply carries a structured next_cursor — the skip must stay caller-elected on " +
			"the resolved set too")
	}

	note := strings.Join(issuesOf(t, env), " | ")
	if note == "" {
		t.Fatalf("the dead-end reply declares nothing in issues — a silent 0-of-%v", env["total"])
	}
	// (1) all FOUR sizes, the blocking one exact: a note that omits the column
	// carrying the weight declares an overflow its own numbers cannot explain.
	for _, want := range []string{
		fmt.Sprintf("resolution_bytes=%d", len(bigRes)),
		"title_bytes=", "citation_bytes=", "narrative_bytes=", "resolution_bytes=",
		fmt.Sprintf("after_task_id=%d", taskID),
		fmt.Sprintf("after_id=%d", blockerID),
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the resolved-set dead-end note does not carry %q: %q", want, note)
		}
	}
	// (2) the skip-only branch: on a resolved-set read the blocker already left
	// open, so offering finding_resolve is the round-5 false-remedy class — the
	// tool itself refuses a second close (already-closed).
	if strings.Contains(note, "finding_resolve") {
		t.Errorf("the resolved-set dead-end note offers finding_resolve — the named row is already closed, so "+
			"the route is refused by this same tool: %q", note)
	}

	// (3) the advertised pair, taken, lands exactly on the tail row.
	skip := map[string]any{"after_task_id": taskID, "after_id": blockerID}
	for k, v := range list {
		skip[k] = v
	}
	page2 := callEnvelope(t, cs, "finding_list", skip)
	if page2["ok"] != true {
		t.Fatalf("the elected skip is REFUSED: %v", page2)
	}
	rows := rowsOf(t, page2, "findings")
	if len(rows) == 0 {
		t.Fatalf("the elected skip returned no rows — the resolved tail behind the blocker exists (total=%v)", env["total"])
	}
	if got := int64(num(t, rows[0], "id")); got != tailID {
		t.Errorf("the skip's first row is id %d, want the tail row %d — the pair must land exactly past the "+
			"named row, no further", got, tailID)
	}
}

// TestByteTrimDeadEndCountsTheCorrections is finding 71's class one column
// over, closed at birth instead of in a round (task 93): the corrections trail
// is the FIFTH free-text weight on a finding row — verbatim in BOTH projections
// like `resolution`, non-empty only on CLOSED rows like `resolution`, and
// APPEND-ONLY on a terminal row, so unlike every other trigger field it can
// neither be resolved away nor shed. A blocker whose weight is its trail would
// otherwise produce a note whose four scalar sizes total a few dozen bytes
// while declaring a 32,768-byte overflow — self-contradictory, the exact shape
// round 3 shipped a whole round to fix for `resolution`. The pinned contract:
// the note carries corrections_bytes with the EXACT summed text bytes and the
// row count, beside the four scalar sizes; and since the set is resolved and a
// trail cannot be shrunk, the elected skip is the remedy that must work.
func TestByteTrimDeadEndCountsTheCorrections(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	bigCor := strings.Repeat("k", 40*1024) // one LEGAL correction (≤64 KiB), alone over the rows budget

	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "correction blocker", "brief": "the ask."})
	taskID := int64(env["task_id"].(float64))

	rec := func(title string) int64 {
		t.Helper()
		r := callEnvelope(t, cs, "finding_record", map[string]any{
			"task_id": taskID, "seat": "author", "class": "latent-note",
			"title": title, "narrative": "n", "citation": "f.go:1"})
		if r["ok"] != true {
			t.Fatalf("finding_record refused: %v", r["issues"])
		}
		return int64(r["finding_id"].(float64))
	}
	resolve := func(id int64) {
		t.Helper()
		r := resolveFinding(t, cs, map[string]any{"finding_id": id, "status": "resolved", "resolution": "closed small"})
		if r["ok"] != true {
			t.Fatalf("finding_resolve(%d) refused: %v", id, r["issues"])
		}
	}
	// The blocker: every SCALAR field tiny, the whole weight in one legal
	// correction — so the four scalar sizes cannot explain the overflow and
	// only the corrections figure can.
	blockerID := rec("blocker, closed small, corrected big")
	resolve(blockerID)
	if r := callEnvelope(t, cs, "finding_correct", map[string]any{
		"finding_id": blockerID, "author": "drift", "text": bigCor}); r["ok"] != true {
		t.Fatalf("finding_correct with a %d-byte text refused: %v — a ≤64 KiB correction is ACCEPTED input by "+
			"the tool's own statement", len(bigCor), r["issues"])
	}
	tailID := rec("tail row, closed small")
	resolve(tailID)

	list := map[string]any{"task_id": taskID, "status": "resolved", "detail": "lean", "limit": 1}
	env = callEnvelope(t, cs, "finding_list", list)
	if env["ok"] != true {
		t.Fatalf("finding_list(%v) not ok: %v", list, env)
	}
	// Non-vacuity: the trail-heavy dead end must actually occur — the 40 KiB
	// correction rides verbatim at lean, so the row alone busts the rows budget.
	if count, total := int(num(t, env, "count")), int(num(t, env, "total")); count != 0 || total < 2 {
		t.Fatalf("count=%d total=%d, want the 0-of-≥2 dead end — the correction must sink the row at every "+
			"projection (it is verbatim in both), or this test's premise is wrong", count, total)
	}
	if _, _, present := nextCursor(t, env); present {
		t.Errorf("the dead-end reply carries a structured next_cursor — the skip must stay caller-elected for a " +
			"trail-heavy blocker too")
	}

	note := strings.Join(issuesOf(t, env), " | ")
	if note == "" {
		t.Fatalf("the dead-end reply declares nothing in issues — a silent 0-of-%v", env["total"])
	}
	// All FIVE sizes, the blocking one exact: a note that omits the trail
	// carrying the weight declares an overflow its own numbers cannot explain.
	for _, want := range []string{
		fmt.Sprintf("corrections_bytes=%d", len(bigCor)),
		"title_bytes=", "citation_bytes=", "narrative_bytes=", "resolution_bytes=", "corrections_bytes=",
		fmt.Sprintf("after_task_id=%d", taskID),
		fmt.Sprintf("after_id=%d", blockerID),
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the trail-heavy dead-end note does not carry %q: %q", want, note)
		}
	}
	// Resolved set: the skip-only branch (the blocker already left open, and a
	// trail cannot be shrunk — there is nothing to offer but the skip).
	if strings.Contains(note, "finding_resolve") {
		t.Errorf("the resolved-set dead-end note offers finding_resolve — the named row is already closed: %q", note)
	}

	// The advertised pair, taken, lands exactly on the tail row.
	skip := map[string]any{"after_task_id": taskID, "after_id": blockerID}
	for k, v := range list {
		skip[k] = v
	}
	page2 := callEnvelope(t, cs, "finding_list", skip)
	if page2["ok"] != true {
		t.Fatalf("the elected skip is REFUSED: %v", page2)
	}
	rows := rowsOf(t, page2, "findings")
	if len(rows) == 0 {
		t.Fatalf("the elected skip returned no rows — the resolved tail behind the blocker exists (total=%v)", env["total"])
	}
	if got := int64(num(t, rows[0], "id")); got != tailID {
		t.Errorf("the skip's first row is id %d, want the tail row %d — the pair must land exactly past the "+
			"named row, no further", got, tailID)
	}
}

// TestEveryReplyNextIsBounded is task 156's registry-walking guard (AC1),
// mirroring TestEveryReplyLeavingTheServerIsBounded's shape and reusing its
// helpers (composeWalkArgs, advertised, toolSchema, envelopeOf) rather than
// reinventing them: for EVERY advertised tool it makes one schema-valid
// HAPPY-PATH call (every free string a short, legal filler — not the 70 KB
// stress value the sibling test uses, since that test's job is the OVERALL
// 32 KB reply ceiling, a different concern from this one) and asserts the
// decoded envelope's `next` field does not exceed maxNextBytes. A tool with
// no declared properties (ping) is skipped — it answers plain "pong" text,
// not a decodable envelope, so there is no `next` to bound.
//
// This is deliberately the GENERIC half only: composeWalkArgs's schema-valid
// but business-precondition-blind args cannot reach the conditional big
// sites (no-matrix needs a classed task with missing evidence; no-premortem
// and the revise `next` need a full review round; deltaGuidance needs round
// >= 2 with no delta declared) — those each get their OWN targeted test:
// no-premortem, the revise `next`, and deltaGuidance in next_budget_test.go,
// no-matrix in internal/tools/matrixspec_test.go
// (TestNoMatrixRefusalPointsAtTheSharedMatrixSpec) — exactly the two-shape
// pattern this file already uses for the overall reply ceiling (one generic
// walk plus several targeted scenario tests).
func TestEveryReplyNextIsBounded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "next-budget walk", "brief": "the ask."})
	small := "x"

	toolsMap := advertised(t, cs)
	names := make([]string, 0, len(toolsMap))
	for name := range toolsMap {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		schema := toolSchema(t, toolsMap[name])
		props, _ := schema["properties"].(map[string]any)
		if len(props) == 0 {
			continue // e.g. ping — no envelope, no `next` to bound
		}

		args, _ := composeWalkArgs(schema, small, false)
		res := callRaw(t, cs, name, args)
		if res.IsError {
			continue // a pre-handler refusal here is TestEveryReplyLeavingTheServerIsBounded's concern, not this one
		}
		env := envelopeOf(t, res)
		next, _ := env["next"].(string)
		if n := len(next); n > maxNextBytes {
			t.Errorf("%s: happy-path next is %d bytes, over the %d-byte budget (task 156, AC1): %q",
				name, n, maxNextBytes, next)
		}
	}
}
