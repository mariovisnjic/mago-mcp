package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// findingRowsBudget is the share of reply.MaxReplyBytes a finding_list page may
// spend on its rows array, measured NEARLY the way the budget measures —
// marshaled with the envelope's indent, then escaped as the JSON string the
// transport embeds — with one stated delta (round 2, finding 70): the rows are
// measured STANDALONE, and inside the envelope the array nests one level
// deeper, so every row line carries two more indent bytes than the measurement
// counts. That is real money at page scale — a ~16-line lean row across a
// ~67-row page is ~2.1 KiB of uncounted indent — so the 4 KiB reserve is not
// "generous margin": it is that ~2.1 KiB indent-depth delta plus a skeleton
// (counts, cursor, `next` with its pasteable page call, issues) measured under
// 2 KiB at its largest, held with a few hundred bytes to spare. Widen the
// skeleton or deepen the nesting and this constant is the number to re-derive;
// reply.Emit's budget backstops an error here by truncating the envelope and
// withholding the cursor, so the failure mode is a narrower re-read, never a
// silent skip.
//
// WHY the page is sized HERE and not left to reply.Emit's structural budget:
// Emit cannot move a cursor. Its truncation replaces the rows wholesale, but
// this reply's next_cursor and pasteable next-page call are anchored on the
// last row of the page as FETCHED — leave them pointing there while the rows
// are dropped and a caller following them silently skips a whole page. The
// task-91 property ("the union of the pages is every matching row") only
// survives the task-92 ceiling if the anchor moves WITH the truncation, and
// only the handler knows the anchor. So the page is trimmed to the budget
// before the cursor is computed, and Emit's budget stays what it is everywhere
// else: the backstop for replies that do not page.
const findingRowsBudget = reply.MaxReplyBytes - 4096

// trimPageToBudget returns the longest prefix of rows whose marshaled, escaped
// form fits findingRowsBudget. Generic because the two projections return
// different row types. The proportional first step converges a far-over page
// in a few measurements instead of one row per pass; the loop then settles
// row-by-row, so escape expansion (measured, never modelled) cannot leave the
// result over. An empty result is possible and meaningful: the FIRST row alone
// can exceed the budget — a legal 64 KB field does it — and the caller then
// gets the row's byte size and no cursor, because an anchor at or before an
// undeliverable row would page nothing or loop.
func trimPageToBudget[T any](rows []T) []T {
	for len(rows) > 0 {
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return rows // let Emit's backstop handle a value json cannot take
		}
		q, err := json.Marshal(string(b))
		if err != nil {
			return rows
		}
		if len(q) <= findingRowsBudget {
			return rows
		}
		drop := 1
		if perRow := len(q) / len(rows); perRow > 0 {
			if d := (len(q) - findingRowsBudget) / perRow; d > 1 {
				drop = d
				if drop >= len(rows) {
					drop = len(rows) - 1
				}
			}
		}
		rows = rows[:len(rows)-drop]
	}
	return rows
}

// The two findings projections finding_list offers. lean is the DEFAULT for the
// same reason task_read's manifest exists: the cheap read is the one a caller
// should land on by accident.
const (
	findingLean = "lean"
	findingFull = "full"
)

// The row cap. finding_list is the first tool since task_list to return rows
// across ALL tasks, and task_list is exactly what had to be bounded after a real
// client refused a 56,771 B payload. The three shape bounds this tool also has —
// status defaults to open, the lean projection, the count — cap nothing: at
// 460.9 B/row lean, one repo's 38 tasks at 5 findings each is ~88 KB, already above
// that refusal, and ~202 KB at 1,064.9 B/row full. So the row count is capped too,
// and the cap ANNOUNCES itself: `total` beside `count`, and `issues` naming what to
// do about the gap. A declared cap is not a silent one.
//
// THE FRAME of those two figures, which is the part that kept getting lost: they
// are reply bytes as reply.Emit ships them — json.MarshalIndent, reply/reply.go:46 —
// measured as the MARGINAL cost of one more row, at a 611-byte narrative AND at the
// rest of a row as the tests write it: a one-line title, a file.go:NNN citation,
// status open, an empty resolution. The FIXTURE is part of the frame and not
// decoration — three of them, differing only in those non-narrative columns,
// measured 460.9 / 433.2 / 395.2 B a lean row, and a frame naming only the narrative
// does not pin that 66 B spread. Three per-row numbers also circulated in this
// task's record (337, 269, 460.9) and none of them disagreed about the data; they
// disagreed about the frame and nobody wrote it down. A compact row is ~269 B and
// MarshalIndent adds ~120-150 B/row at this nesting depth, which is that gap.
//
// So these MODEL the slope, they do not bound the reply — and the escape is EVERY
// free-text column, not just the narrative. title, citation, narrative and
// resolution carry no length contract in the schema at all: no jsonschema
// maxLength, no CHECK, only the Go-side 64 KB-a-field screen at
// finding_record.go:126 and finding_resolve.go:34. So by the write path's own
// contract one LEAN row can legally carry title + citation + resolution ~= 192 KB,
// about 3.4x that refusal, because lean drops only `narrative` — `resolution` is
// verbatim in BOTH projections (store/manifest.go:376). Do not restate either
// figure without its frame, and do not restate either as a bound.
const (
	defaultFindingLimit = 50
	maxFindingLimitLean = 120
	maxFindingLimitFull = 50

	// The highest `limit` ANY projection accepts. At or above it no combination of the
	// arguments this tool takes returns another row — there is no offset and no cursor,
	// and `status` / `required` are filters — so this is the constant the declaration
	// tests against before it decides whether a remedy exists to offer.
	maxFindingLimitAny = max(maxFindingLimitLean, maxFindingLimitFull)

	// The bare call — finding_list(task_id=1), no `limit` at all — must never be
	// refused, so the default has to be legal at the LOWER of the two ceilings. This
	// is the one break the prose assertion in finding_list_test.go cannot see: it
	// compares the strings to the constants, so a change that moves a ceiling AND its
	// advertised number together stays green while the tool starts refusing its own
	// documented default with "limit out of range: 50" under a remedy that says "omit
	// it for 50" — a refusal contradicting itself on the call a caller lands on by
	// accident. Compile-time, because it is a property of the constants, not of a run:
	// a negative difference does not convert to uint.
	_ = uint(min(maxFindingLimitLean, maxFindingLimitFull) - defaultFindingLimit)

	// And the same guard from BELOW, which the one above cannot give: it holds for
	// a default of 0 (0 <= 50) and 0 is not "no rows returned" — FindingFilter's
	// limitClause emits nothing at all for Limit <= 0 (store/findings.go), so the
	// query ships with NO LIMIT clause and the bare call becomes an unbounded read
	// with no cap to declare (measured: ok=true count=7 total=7 limit=0 issues=[]),
	// which is the payload task 83 exists to have removed. A negative default is the
	// same hole with a refusal on top: `limit < 0` is rejected, so the tool would
	// refuse its own documented default. One token, at compile time, for both.
	_ = uint(defaultFindingLimit - 1)
)

// findingProjection is one of the two shapes a findings row comes back in: the
// value a caller passes for `detail`, the `limit` ceiling THAT projection
// enforces, and what moving to it does to the row. The table is the only place
// either fact is stated, so "the projection this caller is not on" and "which of
// the two has the higher ceiling" are read off it rather than written into a
// branch — the round-4 defect was a branch that knew lean's ceiling was higher
// and nothing that knew why.
type findingProjection struct {
	name  string
	max   int
	shift string
}

var findingProjections = []findingProjection{
	{findingLean, maxFindingLimitLean, "drops the narrative, the heavy column"},
	{findingFull, maxFindingLimitFull, "adds the narrated failure for the ones you will act on"},
}

// findingProjectionNamed looks a `detail` value up. The lookup IS the validation:
// an unknown value has no ceiling and no row shape, and the refusal's list of
// legal ones is the table's own names, so the two cannot disagree.
func findingProjectionNamed(detail string) (findingProjection, bool) {
	for _, p := range findingProjections {
		if p.name == detail {
			return p, true
		}
	}
	return findingProjection{}, false
}

// findingProjectionNames is the legal `detail` values, for a refusal that names
// them.
func findingProjectionNames() []string {
	names := make([]string, 0, len(findingProjections))
	for _, p := range findingProjections {
		names = append(names, p.name)
	}
	return names
}

// findingPosition is WHERE one caller stands: the projection it asked for, the
// `limit` it passed, and the filter it composed. Round 6's rule is that every
// caller-facing sentence finding_list emits is composed from THIS and nothing
// else. Five rounds each fixed one false sentence by hand and minted a new one,
// and what they had in common was not the wording: each clause was written for a
// remembered subset of the arguments and guarded by the string its author already
// had in mind. So the clauses below name an axis, a value or a projection only by
// reading it back off this struct — delete a clause, narrow it to where it is
// true, or derive it; never add a promise.
type findingPosition struct {
	proj   findingProjection
	limit  int
	filter store.FindingFilter
}

// other is the projection this caller is NOT on. Exactly two exist, so it is
// derived by exclusion.
func (p findingPosition) other() findingProjection {
	for _, o := range findingProjections {
		if o.name != p.proj.name {
			return o
		}
	}
	return p.proj
}

// route names the OTHER projection as a way to rows this call did not get, and
// only where that is true of THIS caller: from at (or above) its own ceiling,
// because below it raising `limit` reaches those rows where the caller already
// is, and only while the other projection's ceiling accepts the `limit` this
// caller passed. detail=lean accepts limit=120, which is exactly what detail=full
// refused; at limit=121 neither does, and then there is no route and none may be
// named.
func (p findingPosition) route(tailKnown bool) (string, bool) {
	o := p.other()
	if p.limit < p.proj.max || p.limit > o.max {
		return "", false
	}
	if !tailKnown {
		return fmt.Sprintf("detail=%s accepts a limit up to %d", o.name, o.max), true
	}
	return fmt.Sprintf("detail=%s caps at %d and returns further rows for the same filter", o.name, o.max), true
}

// narrowing offers the axes this caller left UNSET whose other values cover the
// rows a cap dropped — read from the filter's own axis list (store's Axes, the
// read side of the WHERE clause the caller actually got), which is what keeps
// three promises at once. An axis the caller already pinned is never offered back
// to it: changing it returns the same rows or a refusal. An axis whose other
// values are DISJOINT (`status`) or whose complement is not expressible
// (`required`) is never offered as a narrowing at all — they answer other
// questions, not this one's tail. And an axis COARSER than one already set is
// determined by it (a finding's task fixes its repo), so it narrows nothing:
// only a grain finer than everything set is a remedy.
func (p findingPosition) narrowing() string {
	finest := 0
	for _, a := range p.filter.Axes() {
		if a.Set && a.Reach == store.ReachEnumerable && a.Grain > finest {
			finest = a.Grain
		}
	}
	names := []string{}
	for _, a := range p.filter.Axes() {
		if a.Set || a.Reach != store.ReachEnumerable || a.Grain <= finest {
			continue
		}
		names = append(names, "`"+a.Name+"`")
	}
	if len(names) == 0 {
		return ""
	}
	return "narrowing " + strings.Join(names, " or ") + " (one value at a time partitions the same rows)"
}

// exit is what takes rows OUT of the set this read asked for — empty where
// nothing does. A finding leaves a status only while that status is one it can
// still leave: ValidFindingClosings are the two it can move TO and there is no
// move back, so on a read of one of THOSE the lifecycle is not a remedy but an
// action that moves the tail further away. That is round 5's F1 exactly — the
// clause was composed without reading `status` at all, so at status=resolved and
// status=withdrawn it named the one action that makes the answer worse.
func (p findingPosition) exit() string {
	status := p.filter.Status
	if status == "" || store.IsValidFindingClosing(status) {
		return ""
	}
	return fmt.Sprintf("moving findings to %s, which takes them out of the %s set",
		strings.Join(store.ValidFindingClosings, " or "), status)
}

// capRemedy is what THIS caller can do about the rows the cap left out. Three
// positions, three different true sentences, and the discriminator is the
// caller's own `limit` against the ceilings — never the projection alone, which
// held only by the coincidence that full's ceiling equals the default:
//
//	limit below this projection's ceiling   raising `limit` returns more rows.
//	limit at it, and the other accepts it   raising is refused here; that
//	                                        projection returns further rows.
//	neither                                 nothing this tool takes returns
//	                                        another row. State THAT.
//
// The third is a FACT, not a remedy, and that is the point: there is no offset
// and no cursor, so at the highest ceiling no sentence of the form "here is how
// to reach the dropped rows" is true, and an invented one sends the caller to a
// call this same tool refuses. What may still be said there is what CHANGES the
// answer — which is composed from the axes this caller left open and the status
// it is reading, and is empty when it has left none.
func (p findingPosition) capRemedy(dropped int) string {
	if p.limit < p.proj.max {
		out := fmt.Sprintf("Raise `limit` (max %d)", p.proj.max)
		if n := p.narrowing(); n != "" {
			out += ", or split the read by " + n
		}
		return out
	}
	if r, ok := p.route(true); ok {
		out := fmt.Sprintf("`limit` is at this projection's ceiling of %d, so raising it is REFUSED here; %s",
			p.proj.max, r)
		if n := p.narrowing(); n != "" {
			out += ". The rows left out also come back by " + n
		}
		return out
	}
	// At this projection's ceiling with no projection accepting the limit: this
	// caller is at the highest ceiling any of them has, derived from the two branches
	// above rather than restated as a number. Neither raising `limit` nor switching
	// `detail` reaches more — but this is no longer a dead end: the keyset cursor
	// emitted in `next` pages the whole tail (task 91), so the terminal branch states
	// the ceiling fact and adds only what CHANGES the answer here (the axes left open,
	// the status lifecycle), complementary to paging rather than a substitute for it.
	out := fmt.Sprintf("`limit` is at %d, the highest ceiling any projection here has, so neither raising `limit` "+
		"nor switching `detail` returns more — page the tail with the next-page call in `next`", p.limit)
	changes := []string{}
	if n := p.narrowing(); n != "" {
		changes = append(changes, n)
	}
	if e := p.exit(); e != "" {
		changes = append(changes, e)
	}
	if len(changes) == 0 {
		return out
	}
	return out + ". What also changes the answer: " + strings.Join(changes, ", or ")
}

// limitRefusal is the same three positions seen from above the ceiling: the legal
// range HERE, the default that is always legal, and — only where the caller's own
// `limit` fits under it — the projection that accepts the very value this one
// refused. Past every ceiling no projection does, and then the refusal names
// none: the round-4 defect one column over is pointing a caller at a projection
// that refuses its arguments too.
func (p findingPosition) limitRefusal() string {
	out := fmt.Sprintf("pass a limit between 1 and %d at detail=%s, or omit it for %d",
		p.proj.max, p.proj.name, defaultFindingLimit)
	if r, ok := p.route(false); ok {
		out += "; " + r
	}
	if n := p.narrowing(); n != "" {
		out += ". Under that ceiling the same question is answered by " + n
	}
	return out
}

// findingListInput is the argument schema for finding_list. Every field is
// optional: no scope reads every task's findings, bounded by the limit.
type findingListInput struct {
	// FindingID is task 158's pasteable-true fix: finding_resolve's and
	// finding_correct's own not-found remedies say "verify with finding_list",
	// but neither caller necessarily knows the finding's task_id or status —
	// especially finding_correct, which acts only on CLOSED findings, exactly
	// the set `status`'s default (open) excludes. Set, it looks up ONE finding
	// by id and `status` is left UNFILTERED (any status matches) unless the
	// caller also passes one explicitly — a status guess is not needed to
	// verify an id.
	FindingID int64  `json:"finding_id,omitempty" jsonschema:"look up ONE finding by id, regardless of status — the id finding_record (or any finding read) returned. status is left unfiltered unless you also pass one"`
	TaskID    int64  `json:"task_id,omitempty" jsonschema:"scope to one task's findings"`
	RepoPath  string `json:"repo_path,omitempty" jsonschema:"scope to every task that opened a lane in this repo (absolute path, as passed to task_start) — the cross-task what-is-outstanding-here query"`
	Status    string `json:"status,omitempty" jsonschema:"open (the default) | resolved | withdrawn — unless finding_id is set, in which case the default is unfiltered (any status)"`
	Required  bool   `json:"required,omitempty" jsonschema:"only the items a review_close(revise) demanded — with status=open, the next round's check-off list"`
	Detail    string `json:"detail,omitempty" jsonschema:"lean (the default — every field except the narrative, which is the heavy one) | full (adds the narrated failure)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max rows to return (default 50; ceiling is per projection — 120 at detail=lean, 50 at detail=full, the narrative being the heavy column, so at full the default IS the ceiling and the next rows are read at detail=lean); when more match, total says how many and issues says what is reachable and what is not"`
	// The keyset cursor. When total > count the reply hands back next_cursor =
	// {after_task_id, after_id} (the last returned row's (task_id, id)); pass BOTH back
	// to read the next page. They are applied together as one anchor — a half cursor
	// is refused.
	AfterTaskID int64 `json:"after_task_id,omitempty" jsonschema:"keyset cursor, with after_id: pass back next_cursor.after_task_id from a capped reply to read the next page (the two go together)"`
	AfterID     int64 `json:"after_id,omitempty" jsonschema:"keyset cursor, with after_task_id: pass back next_cursor.after_id from a capped reply to read the next page (the two go together)"`
}

// findingListDescription is finding_list's tool description. It lives here rather
// than inline in tools.go for one reason: it ADVERTISES the ceilings, and an
// advertised ceiling has to be pinned to the constant that enforces it — the
// description said "max 200" for a whole round because nothing could see both.
// A literal inside NewServer is unreadable from a test (the SDK exposes no
// registered-tool accessor), so the string is a function the in-package assertion
// in finding_list_test.go reads, the same shape taskReadDescription and
// findingRecordDescription already have.
//
// AND, being a function, it can SPRINTF a constant instead of restating it:
// maxFindingLimitAny was advertised twice — here and in the Limit tag — and
// pinned by neither, since "the highest ceiling there is" matches none of the
// per-ceiling patterns that test asserts. The tag's copy is DELETED (a struct tag
// must be a constant literal, so a number in one can only ever be hand-copied,
// and the tag already states 120 at detail=lean, which is pinned); this one is
// DERIVED, which leaves nothing left to disagree.
func findingListDescription() string {
	return "List findings — the cross-task query no other tool can answer: pass repo_path for \"what is still outstanding on THIS repo?\" across every task that ever opened a lane in it, or task_id for one task's. " +
		"`status` defaults to open, because a resolved finding is history rather than an answer to what is outstanding; pass resolved or withdrawn to read those back. `required` narrows to the items a review_close(revise) demanded, which is how the next round checks them off. " +
		"BOUNDED: `detail` defaults to the lean projection, every field except the narrative (the heavy column); detail=full adds it for the ones you will act on. `limit` defaults to 50 and its ceiling is per projection — 120 at lean, 50 at full, so at full the default IS the ceiling: the next rows are read at detail=lean, not by raising `limit`. The reply carries TWO numbers — `count` = rows returned, `total` = rows matching the filter. " +
		"When total > count the cap declares itself in `issues`, and the reply hands back a keyset cursor — next_cursor = {after_task_id, after_id}, the last returned row's (task_id, id) — plus a pasteable next-page finding_list(...) call in `next`. Pass the cursor back to read the next page; the whole tail is reachable through reads alone, and next_cursor's ABSENCE is the unambiguous last page (no zero-row probe). `status` / `required` are filters over other subsets, not the cursor. No row is ever hidden silently. Paging bounds reachability, not the reply's BYTES: a single oversized field can still exceed the transport, which is a separate concern. " +
		"Ordered by task_id then id — oldest finding first within each task — so `limit` means the same thing across calls."
}

// findingList answers "what is still outstanding?" — for one task, or across every
// task of one repo, which is the query no other tool can answer.
func (h *handlers) findingList(ctx context.Context, _ *mcp.CallToolRequest, in findingListInput) (*mcp.CallToolResult, any, error) {
	status := strings.TrimSpace(in.Status)
	// The "open" default is skipped for an id-scoped lookup (task 158): a
	// point lookup by finding_id needs no status guess to land on the right
	// row, and finding_correct's not-found remedy — the caller this exists
	// for — acts only on CLOSED findings, exactly what the default excludes.
	// An explicitly-passed status still narrows further either way.
	if status == "" && in.FindingID == 0 {
		status = "open" // a resolved finding is history, not an answer to what is outstanding
	}
	if status != "" && !store.IsValidFindingStatus(status) {
		return reply.Emit(reply.Fail("invalid-argument", "use one of: "+strings.Join(store.ValidFindingStatuses, ", ")+" (or omit for open)", "unknown status: "+truncEcho(status)))
	}
	detail := strings.TrimSpace(in.Detail)
	if detail == "" {
		detail = findingLean
	}
	proj, known := findingProjectionNamed(detail)
	if !known {
		return reply.Emit(reply.Fail("invalid-argument",
			"use detail "+strings.Join(findingProjectionNames(), " or ")+" ("+findingLean+" is the default)",
			"unknown detail: "+truncEcho(detail)))
	}
	// The ceiling is per PROJECTION, and the refusal names the one that APPLIES. The
	// narrative is the heavy column, so at the modelled rates a single scalar has to be
	// wrong for one: 120 fixes lean and models full at ~128 KB, well past the refusal,
	// while 52 fixes full and guts the cross-repo query.
	//
	// Neither ceiling BOUNDS the reply, and this comment used to claim one did ("the
	// worst case is lean 120 x 460.9 …"): a row count cannot bound a payload whose
	// per-row size is free text, at any ceiling — see the free-text escape in the
	// row-cap comment above. One row
	// measured 123,471 B at BOTH projections, 2.2x that stated worst case.
	//
	// And full's ceiling IS defaultFindingLimit, which cuts two ways. The value a caller
	// lands on without asking can never be refused — but `limit` cannot be raised at
	// full AT ALL, so the same coincidence that makes the default safe makes the cap
	// unraisable there. That coincidence is NOT what the declaration below keys on: it
	// keys on where the caller's own `limit` sits against the ceilings, which is the
	// only thing that decides whether a remedy exists.
	limit := in.Limit
	if limit == 0 {
		limit = defaultFindingLimit
	}
	// The repo scope is canonicalised and required to be absolute, mirroring
	// taskStart's own repo_path checks — the one writer of the column, which now stores
	// a Clean'd path. Only absolute paths are ever stored, so a relative one matches
	// zero tasks and nothing else, and answered as "no open findings in this scope"
	// it reads as a clean repo. Cleaned only when NON-EMPTY: filepath.Clean("")
	// returns ".", which would turn "no repo scope" into a filter on a relative path
	// the column never holds — every unscoped read then answers nothing.
	repo := strings.TrimSpace(in.RepoPath)
	if repo != "" {
		repo = filepath.Clean(repo)
		if !filepath.IsAbs(repo) {
			return reply.Emit(reply.Fail("invalid-argument",
				"pass repo_path as an absolute path — the same one task_start opened the lane with (task_read returns it)",
				"repo_path must be an absolute path: "+truncEcho(repo)))
		}
	}

	// The keyset cursor: after_task_id and after_id are the (task_id, id) of the last
	// row of the previous page — the next_cursor a capped reply hands back. They are
	// ONE anchor, applied together: a half cursor (one without the other) cannot form
	// a keyset predicate, and both must be non-negative (task and finding ids start at
	// 1). Validated up front so a mistyped cursor names the pair rather than silently
	// reading from row 0.
	if in.AfterTaskID < 0 || in.AfterID < 0 {
		return reply.Emit(reply.Fail("invalid-argument",
			"after_task_id and after_id are the keyset cursor a capped reply hands back — pass both as non-negative ids, or neither",
			fmt.Sprintf("cursor ids must be non-negative: after_task_id=%d, after_id=%d", in.AfterTaskID, in.AfterID)))
	}
	if (in.AfterTaskID == 0) != (in.AfterID == 0) {
		return reply.Emit(reply.Fail("invalid-argument",
			"after_task_id and after_id are one keyset cursor and go together — pass BOTH (the next_cursor a capped reply returns), or neither",
			fmt.Sprintf("half a cursor: after_task_id=%d, after_id=%d", in.AfterTaskID, in.AfterID)))
	}

	filter := store.FindingFilter{
		ID:          in.FindingID,
		TaskID:      in.TaskID,
		RepoPath:    repo,
		Status:      status,
		Required:    in.Required,
		Limit:       limit,
		AfterTaskID: in.AfterTaskID,
		AfterID:     in.AfterID,
	}
	// The filter is composed BEFORE the `limit` screen, because the refusal is
	// derived from it too: which axes this caller has already narrowed by decides
	// what is left to offer, and the scope has to be validated before it can be
	// read off. Every sentence below — the refusal, the cap declaration, `next` —
	// is composed from this position and nothing else.
	pos := findingPosition{proj: proj, limit: limit, filter: filter}
	if limit < 0 || limit > proj.max {
		return reply.Emit(reply.Fail("invalid-argument",
			pos.limitRefusal(), fmt.Sprintf("limit out of range: %d", limit)))
	}

	var rows any
	var count, fetched, total int
	// The keyset anchor for the NEXT page is the last row of THIS one — captured from
	// the concrete slice before it is boxed into `rows any`, at both projections since
	// the two return different row types. Captured AFTER the byte trim, which is the
	// point of trimming here at all: the anchor has to sit on the last row the caller
	// actually received (see findingRowsBudget).
	var lastTaskID, lastID int64
	// The FIRST fetched row, kept for the dead-end declaration below: when the
	// byte trim leaves nothing, this is the blocker the note must name — its
	// cursor coordinates and all FOUR free-text field sizes, exact in both
	// projections (round 2, finding 67; round 3, finding 71: `resolution` is
	// verbatim in both projections too, and non-empty exactly on closed rows,
	// so a resolved-set blocker's weight can be entirely the column a
	// three-size note omits). The corrections trail (task 93) is the FIFTH
	// weight-bearer, verbatim in both projections like resolution and non-empty
	// only on closed rows like resolution — so it joins the size list for
	// exactly finding 71's reason: a blocker whose weight is its trail would
	// otherwise produce a note declaring an overflow its own numbers cannot
	// explain. Its figure is the summed correction TEXT bytes plus the row
	// count — field bytes, the same convention as the other four (none of the
	// five counts its JSON overhead).
	var blockTaskID, blockID int64
	var blockTitle, blockCitation, blockNarrative, blockResolution int
	var blockCorrections, blockCorrectionsBytes int
	if detail == findingFull {
		found, matched, err := h.store.ListFindings(ctx, filter)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		kept := trimPageToBudget(found)
		rows, count, fetched, total = kept, len(kept), len(found), matched
		if n := len(kept); n > 0 {
			lastTaskID, lastID = kept[n-1].TaskID, kept[n-1].ID
		}
		if len(found) > 0 {
			b := found[0]
			blockTaskID, blockID = b.TaskID, b.ID
			blockTitle, blockCitation, blockNarrative, blockResolution =
				len(b.Title), len(b.Citation), len(b.Narrative), len(b.Resolution)
			blockCorrections, blockCorrectionsBytes = correctionsWeight(b.Corrections)
		}
	} else {
		found, matched, err := h.store.ListFindingsManifest(ctx, filter)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		kept := trimPageToBudget(found)
		rows, count, fetched, total = kept, len(kept), len(found), matched
		if n := len(kept); n > 0 {
			lastTaskID, lastID = kept[n-1].TaskID, kept[n-1].ID
		}
		if len(found) > 0 {
			b := found[0]
			blockTaskID, blockID = b.TaskID, b.ID
			blockTitle, blockCitation, blockNarrative, blockResolution =
				len(b.Title), len(b.Citation), b.NarrativeBytes, len(b.Resolution)
			blockCorrections, blockCorrectionsBytes = correctionsWeight(b.Corrections)
		}
	}

	// This reply has TWO declarations to make, so the slice is built once and
	// APPENDED to. A second `env["issues"] = ...` would discard whichever ran
	// first — the defect task 83 carried as a note on the read path, live here.
	issues := []string{}
	// Zero rows has two causes and they are not the same answer: the repo is clean,
	// or the scope never covered anything. Canonicalising both sides narrows the
	// second — it does not remove it, for a symlinked realpath, a typo'd absolute
	// path, or a repo whose tasks all sit at the empty string. Only asked when there
	// is nothing to report.
	if repo != "" && total == 0 {
		tasks, err := h.store.TasksInRepo(ctx, repo)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if tasks == 0 {
			issues = append(issues, "no task has ever opened a lane at repo_path="+truncEcho(repo)+
				" — this is an EMPTY SCOPE, not a clean repo. Check it against the repo_path task_start stored "+
				"(task_read returns it): a symlinked path resolves to a different absolute one, and a task that "+
				"never opened a lane has no repo at all")
		}
	}
	// The cap declares itself: a caller can always tell what it did NOT get, and
	// what to do about it. That is the property "no silent cap" exists to protect.
	// TWO caps can fire and each owns its own true sentence: the byte trim (the
	// page `limit` allowed would exceed the reply ceiling — task 92) and the row
	// cap (`limit` left matching rows unfetched). When the trim fired, the old
	// row-cap sentence — "capped at limit=N" — would attribute the gap to the
	// wrong bound, so the byte declaration replaces it and carries the whole
	// story, the `limit` remainder included.
	switch {
	case count < fetched && count > 0:
		note := fmt.Sprintf(
			"findings truncated to the first %d of the %d rows `limit` allowed — the full page would exceed "+
				"the %d-byte reply ceiling. Nothing is unreachable: the keyset cursor anchors on the last row "+
				"RETURNED, so page the tail with the next-page call in `next`, or lower `limit`",
			count, fetched, reply.MaxReplyBytes)
		if total > fetched {
			note += fmt.Sprintf("; beyond this page, %d more rows match the filter (total %d)", total-fetched, total)
		}
		// The projection route holds under a byte trim wherever the position
		// composes it at all — lean's rows are the lighter shape, so from full's
		// ceiling "detail=lean returns further rows" stays true of a trimmed page
		// — and the position composes it nowhere it is false (never below this
		// projection's ceiling, never past the other's). Same source of truth as
		// capRemedy's, so the two declarations cannot disagree about the route.
		if r, ok := pos.route(true); ok {
			note += ". " + r
		}
		// The status lifecycle clause, from the same position: composed only for
		// a status findings can still leave (exit reads filter.Status), which is
		// both directions of round 5's rule at once — never offered to a reader
		// of resolved/withdrawn (the action moves the tail away), and present at
		// the terminal band, where it is the only thing besides paging that
		// still changes the answer.
		if e := pos.exit(); e != "" {
			note += ". What also changes the answer: " + e
		}
		issues = append(issues, note)
	case count < fetched:
		// count == 0: the FIRST matching row alone exceeds the budget — a legal
		// 64 KB title or citation does it, at EVERY projection (both are verbatim
		// in both), which is why the sentence this replaces was round 2's finding
		// 67: it offered a lean re-read that returns this same dead end whenever
		// the heavy field is not the narrative, and named no row, so the tail
		// behind the blocker was unreachable through advertised routes. The note
		// now NAMES the blocker — its cursor coordinates and all FOUR field
		// sizes (resolution included, or a resolved-set note would declare an
		// overflow its own numbers cannot explain — round 3, finding 71) — and
		// offers a route true for every trigger field: resolve the
		// named row out of the set (offered only where the row can still leave
		// it, the same status-lifecycle rule the exit clause follows), or pass
		// the named pair as a caller-ELECTED skip. The structured next_cursor
		// stays absent: electing to page past an undelivered row is the caller's
		// decision, never this reply's — a silent skip is the one thing a keyset
		// walk must never do.
		note := fmt.Sprintf(
			"no rows returned: the first matching row alone would exceed the %d-byte reply ceiling — an "+
				"oversized value never fits one reply at any `detail`. The blocking row is finding %d "+
				"(title_bytes=%d, citation_bytes=%d, narrative_bytes=%d, resolution_bytes=%d, "+
				"corrections_bytes=%d across %d correction rows), stored intact. ",
			reply.MaxReplyBytes, blockID, blockTitle, blockCitation, blockNarrative, blockResolution,
			blockCorrectionsBytes, blockCorrections)
		if status == "open" {
			note += fmt.Sprintf("Past it: finding_resolve %d (moving it to resolved or withdrawn takes it "+
				"out of this set), or ELECT to skip it — re-issue this read with after_task_id=%d, "+
				"after_id=%d. ", blockID, blockTaskID, blockID)
		} else {
			note += fmt.Sprintf("Past it: ELECT to skip it — re-issue this read with after_task_id=%d, "+
				"after_id=%d. ", blockTaskID, blockID)
		}
		note += "No next_cursor rides this reply: the skip is the caller's explicit choice, never a silent page-past."
		issues = append(issues, note)
	case total > count:
		// WHICH remedy is true depends on where the CALLER is, and that is the whole
		// of it: the sentence is capRemedy's, composed from this caller's `limit`
		// against the ceilings, the axes its filter left open, and the status it is
		// reading. Nothing here restates an axis or a projection — the version this
		// replaces named `task_id`, `status` and `required` in a clause written for a
		// caller that had set none of them, and that clause was still shipped to the
		// callers that had set all three.
		//
		// The ORDER is named without naming its columns: "task_id" is an axis, and a
		// caller that pinned it must not read its own argument back as a remedy.
		issues = append(issues, fmt.Sprintf(
			"%d of %d matching findings returned — capped at limit=%d, and the %d left out are the TAIL of the "+
				"stated order (grouped by task, oldest first), not a random sample. %s",
			count, total, limit, total-count, pos.capRemedy(total-count)))
	}

	// statusLabel names the scope in prose: `status` itself is "" when a
	// finding_id lookup left it unfiltered (task 158), and interpolating that
	// blank directly would read as "1 of 1  finding(s)" — grammatically silent
	// about the very thing that made this read different from the default.
	statusLabel := status
	if statusLabel == "" {
		statusLabel = "any-status"
	}
	next := fmt.Sprintf("%d of %d %s finding(s)", count, total, statusLabel)
	if total == 0 {
		next = "no " + statusLabel + " findings in this scope"
	}
	// The projection worth naming is the one the caller is NOT on — telling it to
	// pass the `detail` it already passed is a no-op dressed as an action — and only
	// while there are rows for it to change the shape of, and while its ceiling
	// accepts the `limit` this call passed. Pointing a caller at a projection that
	// refuses its own arguments is the same dead end one column over.
	if o := pos.other(); count > 0 && limit <= o.max {
		next += fmt.Sprintf(" — detail=%s %s", o.name, o.shift)
	}
	// total > count is the exact "more remains" signal (countFindings applies the
	// same cursor, so total is the rows AFTER it). When it holds, the reply ends
	// `next` with the pasteable next-page call — the caller's own filters plus the
	// keyset anchored on the last returned row — and carries the same anchor as the
	// structured next_cursor below. The pasteable call lives in `next`, NOT `issues`:
	// it echoes `detail=`, which the below-ceiling cap declaration in issues must stay
	// free of. Its absence is the unambiguous last page — no zero-row probe.
	// `count > 0` guards the empty byte-trimmed page: with no row delivered there is
	// no last row to anchor on, and a cursor at the pre-page anchor would loop.
	more := total > count && count > 0
	if more {
		next += " — next page: " + nextPageCall(filter, detail, lastTaskID, lastID)
	}
	env := reply.OK(next, reply.Envelope{
		"findings": rows,
		"count":    count,
		"total":    total,
		"status":   status,
		"detail":   detail,
		"limit":    limit,
	})
	if more {
		env["next_cursor"] = map[string]any{"after_task_id": lastTaskID, "after_id": lastID}
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	return reply.Emit(env)
}

// correctionsWeight is a trail's contribution to its row's size as the dead-end
// note reports it: the summed correction TEXT bytes and the row count. Field
// bytes by the same convention as the four scalar sizes beside it — the author
// column (bounded vocabulary) and the per-row JSON overhead are not counted,
// exactly as none of the other four counts its own key or quoting.
func correctionsWeight(cs []store.FindingCorrection) (rows, textBytes int) {
	for _, c := range cs {
		textBytes += len(c.Text)
	}
	return len(cs), textBytes
}

// nextPageCall renders the pasteable finding_list(...) that advances the keyset: the
// SAME filters this call carried (only the ones actually set, so a caller pastes back
// exactly what it passed) plus after_task_id/after_id anchored on the last returned
// row. Every value is one the tool validates on — status ∈ ValidFindingStatuses,
// detail one of the projection names, the rest ints — so the paste is a call this
// tool accepts and returns the next contiguous page for, not a template with a hole.
func nextPageCall(f store.FindingFilter, detail string, afterTaskID, afterID int64) string {
	parts := []string{}
	if f.TaskID != 0 {
		parts = append(parts, fmt.Sprintf("task_id=%d", f.TaskID))
	}
	if f.RepoPath != "" {
		parts = append(parts, "repo_path="+f.RepoPath)
	}
	parts = append(parts, "status="+f.Status)
	if f.Required {
		parts = append(parts, "required=true")
	}
	parts = append(parts,
		"detail="+detail,
		fmt.Sprintf("limit=%d", f.Limit),
		fmt.Sprintf("after_task_id=%d", afterTaskID),
		fmt.Sprintf("after_id=%d", afterID))
	return "finding_list(" + strings.Join(parts, ", ") + ")"
}
