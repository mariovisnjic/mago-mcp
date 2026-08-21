// Package reply defines the {ok, next, issues} envelope that EVERY tool returns,
// and the seam (Emit) that turns an envelope into an MCP tool result. The `next`
// field tells the caller what to do after this call — the model routes on it,
// not on remembered protocol.
package reply

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MaxReplyBytes is the ceiling on any reply leaving the server, measured on the
// MARSHALED CallToolResult — the JSON the transport actually carries, wrapper
// and string-escaping included, because that is what a client counts.
//
// A DECLARED ceiling, not a spec: the MCP protocol and the go-sdk impose no
// reply-size limit, and the real client limit is token-denominated (Claude
// Code refuses tool output over MAX_MCP_OUTPUT_TOKENS, default 25,000 tokens;
// the folklore figure of 56,771 B is that limit refracted through one
// payload's ~2.27 bytes/token ratio). 32 KiB stays under 25,000 tokens for
// any content at ≥ 1.31 bytes/token — every payload measured on this surface
// was ≥ 2.27 — and ordinary JSON-of-prose (~3.5-4 B/token) lands near 8-9 K
// tokens, under even the client's 10 K warning. Do not raise it toward the
// folklore number: the headroom IS the contract.
const MaxReplyBytes = 32 * 1024

// resultWrapperBytes is what the CallToolResult adds around the envelope text:
// the content array, the type tag, the field names. Computed from the real
// struct rather than written as a literal so an SDK field rename cannot
// silently falsify the budget arithmetic.
var resultWrapperBytes = func() int {
	b, err := json.Marshal(&mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: ""}}})
	if err != nil {
		// Marshaling a zero result cannot fail; if it ever does, overestimate.
		return 128
	}
	return len(b)
}()

// Envelope is the shape every tool returns.
type Envelope map[string]any

// OK builds a success envelope. `data` carries the tool-specific fields.
func OK(next string, data Envelope) Envelope {
	e := Envelope{"ok": true, "next": next, "issues": []string{}}
	for k, v := range data {
		e[k] = v
	}
	return e
}

// Fail builds a refusal envelope. `reason` is a short machine-readable code,
// `next` is the recovery hint, `issue` is the human-readable detail.
func Fail(reason, next, issue string) Envelope {
	return Envelope{"ok": false, "reason": reason, "next": next, "issues": []string{issue}}
}

// NotFound is the single response for "no such task" — deliberately identical
// whether the id never existed or belongs to someone else, so it can't be used
// to probe for the existence of rows.
func NotFound(taskID int64) Envelope {
	return Fail(
		"not-found",
		"verify the task id with task_list",
		fmt.Sprintf("no task with id %d", taskID),
	)
}

// Emit serializes an envelope to pretty JSON and wraps it as the tool result the
// model reads. This is the single seam where an Envelope becomes an MCP reply —
// and therefore the single seam where the reply BUDGET can hold for every
// envelope at once: a task's whole history, one 64 KB field that arrived in a
// different call than the one being answered, or a hundred rows that are each
// small and together are not. When the marshaled envelope would push the result
// past MaxReplyBytes, Emit rebuilds it structurally (see truncateEnvelope)
// instead of shipping it — no envelope is worth more than the channel.
//
// What Emit CANNOT reach — a reply that never came from an envelope: the SDK's
// pre-handler schema validation error, a handler's raw `error` return, and the
// unknown-tool protocol error. Those are bounded by the receiving middleware in
// tools.NewServer, which backstops this same ceiling at the MCP layer.
func Emit(env Envelope) (*mcp.CallToolResult, any, error) {
	// The reserved key a tool uses to declare the truncation remedies IT
	// ACTUALLY HAS (task 157): read and stripped here so it never reaches the
	// wire. Absent — every tool that never sets it — the generic four-remedy
	// blob below stays the default, unchanged.
	remedies, _ := env["_remedies"].([]string)
	delete(env, "_remedies")

	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	if !fitsBudget(b) {
		b, err = truncateEnvelope(env, remedies)
		if err != nil {
			return nil, nil, err
		}
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil, nil
}

// fitsBudget reports whether an envelope's bytes, embedded as the result's text
// and escaped by that embedding, stay under MaxReplyBytes. The escaping matters:
// every quote and newline in the envelope doubles inside the JSON string, so a
// raw len(b) check would pass envelopes whose marshaled result is over — the
// exact escaped length is one Marshal of the string away, so compute it rather
// than model it.
func fitsBudget(b []byte) bool {
	q, err := json.Marshal(string(b))
	if err != nil {
		return false
	}
	return len(q)+resultWrapperBytes <= MaxReplyBytes
}

// truncatable reports whether a top-level key may be replaced by its byte
// count. ok/reason/next/issues are the envelope's skeleton — the caller routes
// on them, so they are cut only by the pathological fallback; a key already
// named `<something>_bytes` is a size, not a body.
func truncatable(k string) bool {
	switch k {
	case "ok", "reason", "next", "issues":
		return false
	}
	return !strings.HasSuffix(k, "_bytes")
}

// valueBytes is the size a value is reported at when truncated away: a
// string's own length (the convention FindingManifest's narrative_bytes set),
// anything else its marshaled length.
func valueBytes(v any) int {
	if s, ok := v.(string); ok {
		return len(s)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// remedyText maps a remedy name a tool may declare in env["_remedies"] to the
// caller-facing action truncationNote names for it. Covers every remedy any
// current caller of the mechanism declares — finding_list and task_read stay
// on the generic default below (they never set the key), so this list only
// has to stay honest for the tools that opt in.
var remedyText = map[string]string{
	"limit":    "lower `limit`",
	"cursor":   "page the keyset cursor",
	"detail":   "pick a leaner `detail`",
	"sections": "name only the `sections` you need",
}

// truncationNote is the issues entry a truncated reply carries: what was cut,
// at what size, and the routes to the rest. Emit has no tool identity — it is
// the seam every tool shares — so by DEFAULT the routes name every narrowing
// this surface honours rather than dispatching per tool (`limit`, the keyset
// cursor and `detail` on finding_list; `detail` and `sections` on task_read).
// A tool that declares its own remedies (env["_remedies"], task 157) gets ITS
// list instead — the generic blob is wrong for a tool that lacks, say,
// `detail` or `sections` entirely (task_list, dispatch_list,
// mutation_regression), and naming a parameter the emitting tool does not
// have sends the caller nowhere.
func truncationNote(cut []string, remedies []string) string {
	what := "the reply body"
	if len(cut) > 0 {
		what = strings.Join(cut, ", ")
	}
	routes := "lower `limit` or page the keyset cursor (finding_list), pick a leaner `detail` or name only the " +
		"`sections` you need (task_read)"
	if len(remedies) > 0 {
		parts := make([]string, 0, len(remedies))
		for _, r := range remedies {
			if txt, ok := remedyText[r]; ok {
				parts = append(parts, txt)
			}
		}
		if len(parts) > 0 {
			routes = strings.Join(parts, " or ")
		}
	}
	return fmt.Sprintf("reply truncated to fit the %d-byte ceiling: %s replaced by its byte size. "+
		"The stored bytes are intact — re-read narrower: %s. "+
		"A single value larger than the ceiling never fits in one reply.", MaxReplyBytes, what, routes)
}

// withIssues returns a copy of the envelope with `note` appended to its issues,
// tolerating the two shapes issues takes after composition ([]string from
// OK/Fail, []any after a decode-recompose) and its absence.
func withIssues(env Envelope, note string) Envelope {
	out := Envelope{}
	for k, v := range env {
		out[k] = v
	}
	var issues []string
	switch is := env["issues"].(type) {
	case []string:
		issues = append(issues, is...)
	case []any:
		for _, i := range is {
			if s, ok := i.(string); ok {
				issues = append(issues, s)
			}
		}
	}
	out["issues"] = append(issues, note)
	return out
}

// cutTail keeps a string's head, byte-bounded and UTF-8 clean, naming what was
// dropped — the same shape tools.truncEcho gives a rejected argument, local
// here because tools imports reply and not the reverse.
func cutTail(s string, keep int) string {
	if len(s) <= keep {
		return s
	}
	return strings.ToValidUTF8(s[:keep], "") + fmt.Sprintf("… (%d bytes)", len(s))
}

// truncateEnvelope rebuilds an over-budget envelope structurally: the largest
// truncatable value is replaced by `<key>_bytes` — its size, the manifest
// convention — until the envelope fits, and the issues carry a note naming
// every cut and the routes to the rest. Largest-first because one oversized
// value is the common case (a 64 KB field, a rows array), and replacing it
// usually ends the loop at one pass; ties break lexicographically so the
// result is deterministic. If nothing truncatable remains and the envelope
// still does not fit, the skeleton itself is oversized (an `issues` carrying a
// pathological error passthrough, a composed `next` gone wrong) and the
// fallback truncates THAT: a minimal envelope that keeps `ok` and `reason`,
// bounds `next`, and states what happened — chopped JSON is never an option,
// because a truncated reply the caller cannot decode tells them nothing.
//
// A reply that PAGES must not rely on this fallback: a keyset cursor is
// anchored on the last row of the page as composed, and a cut that drops rows
// while the anchor stands still makes the next page silently skip them — so a
// paged tool sizes its page to the budget at the handler, where the anchor
// can move with the cut (finding_list does; see findingRowsBudget). If a
// cursor still reaches this fallback — a future paged tool that forgot — the
// cursor is withheld rather than preserved: a caller re-reads narrower and
// loses nothing, where a stale anchor would lose a page.
func truncateEnvelope(env Envelope, remedies []string) ([]byte, error) {
	out := Envelope{}
	for k, v := range env {
		out[k] = v
	}
	noteTail := ""
	if _, has := out["next_cursor"]; has {
		delete(out, "next_cursor")
		noteTail = " next_cursor withheld: a truncated reply must not hand out a paging anchor past values " +
			"it did not deliver — re-issue the read narrower instead of paging."
	}
	var cut []string
	for {
		keys := make([]string, 0, len(out))
		for k := range out {
			if truncatable(k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		bigK, bigN := "", -1
		for _, k := range keys {
			if n := valueBytes(out[k]); n > bigN {
				bigK, bigN = k, n
			}
		}
		if bigK == "" {
			break
		}
		delete(out, bigK)
		out[bigK+"_bytes"] = bigN
		cut = append(cut, fmt.Sprintf("%s (%d bytes)", bigK, bigN))

		b, err := json.MarshalIndent(withIssues(out, truncationNote(cut, remedies)+noteTail), "", "  ")
		if err != nil {
			return nil, err
		}
		if fitsBudget(b) {
			return b, nil
		}
	}

	fb := Envelope{"ok": out["ok"], "issues": []string{truncationNote(cut, remedies) + noteTail}}
	if r, ok := out["reason"].(string); ok {
		fb["reason"] = cutTail(r, 256)
	}
	if n, ok := out["next"].(string); ok {
		fb["next"] = cutTail(n, 1024)
	}
	return json.MarshalIndent(fb, "", "  ")
}
