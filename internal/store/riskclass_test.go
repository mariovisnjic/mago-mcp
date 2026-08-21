package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Task 145: the optional RISK CLASS on a task, and the state/interleaving-matrix
// section a concurrent- or destructive-classed task owes at its design advance.
//
// The grounding record is task 139 (go-torrent, both concurrent AND
// destructive). Its design evidence (stage_log 523) never says "matrix", and
// rounds 2-5 were each one missed cell of the SAME winner-intent x loser-intent
// x shutdown-latch matrix (findings 221, 222, 223, 224). The first mention of a
// matrix anywhere on the task is stage_log 530 — round FOUR, in running prose.
// Nothing in the protocol forced the walk at design time.
//
// The gate's shape, stated once because every test below is a corner of it:
//
//	RequiresMatrix(rc) := rc == "concurrent" || rc == "destructive"
//	gate fires         ⟺ to == "design" && RequiresMatrix(risk_class)
//	                        && !HasMatrixSection(evidence)
//
// Both conjuncts are load-bearing and are pinned separately:
//
//   - `to == "design"` — a concurrent task's design→red, red→green and
//     green→red advances carry TEST OUTPUT, not a matrix. A gate that ignored
//     `to` would deadlock every risk-classed task at its second advance, and
//     nothing else in the suite would notice.
//   - RequiresMatrix — '' (unset) and 'pure' gate nothing. That is acceptance
//     criterion 3 in full.
//
// White-box (package store) because the gate lives in AdvanceStage and the
// recognizer is an unexported regexp: the refusal is matched on the SENTINEL
// (errors.Is ErrNoMatrix), never on message text — matching text is how a
// reverted predicate stays green when a sibling refusal happens to share a word.

// classedTask returns a store holding one task with the given risk class,
// standing at 'plan' with an open lane — the exact state a design advance is
// made from. An empty riskClass means unset, which is what every pre-0028 row
// carries.
func classedTask(t *testing.T, riskClass string) (*Store, context.Context) {
	t.Helper()
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "class me", "", "", "", riskClass); err != nil {
		t.Fatalf("create task (risk_class %q): %v", riskClass, err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	return st, ctx
}

// noMatrixEvidence is design evidence in the shape this repo actually writes it
// — task 139's own section labels (stage_log 523), which are ALL-CAPS label
// lines with no markdown '#' anywhere. It contains no matrix section, and it is
// the evidence the gate must refuse for a concurrent or destructive task.
const noMatrixEvidence = `ROOT CAUSE / CURRENT BEHAVIOR: The remove button calls v.onRemove(hash) directly (gui.go:258).
KEY FACTS: the wind-up edge is h.done, closed after run() returns (manager.go:237-240).
ALTERNATIVES CONSIDERED:
(a) Recompute root at delete time via chooseTorrentDir — REJECTED.
(b) GUI-owned delete after Remove returns — REJECTED.
CHOSEN APPROACH:
1. Capture the root at attach time.
2. Manager owns the delete.
CLASS SWEEP: All Remove call sites reviewed.`

// matrixEvidence is the SAME evidence with a matrix section added — the only
// difference between a refusal and a pass, so nothing else can explain the
// change in verdict.
const matrixEvidence = noMatrixEvidence + `

## Winner-intent × loser-intent × shutdown-latch matrix

| winner | loser | latch | outcome |
|---|---|---|---|
| delete | delete | open   | loser yields nil |
| delete | plain  | open   | loser yields nil |
| plain  | delete | open   | loser errors "files were not deleted" |
| delete | delete | latched | fresh delete refused, mark handed back |`

// --- The recognizer ------------------------------------------------------

// TestMatrixRecognizerAcceptsHeadingsAndRejectsProse pins the recognizer's
// BOUNDARY, in both directions. Round 1 shipped a table that did not: all 11 of
// its rows were run against three materially different regexes and every one
// produced identical verdicts, so the table constrained nothing and findings 254
// (fail-open) and 255 (fail-closed) both shipped green (finding 256).
//
// Every row below is therefore labelled with the DIRECTION it constrains, and
// every round-2 row is sourced verbatim from the round-1 finding text rather
// than from any proposed regex — the pre-mortem caught a candidate table
// silently dropping `INTERLEAVING MATRIX (3 x 2 x 2)` because the regex it was
// written beside could not pass it. Tune the regex to the table, never the
// table to the regex.
//
// The two directions, and why each is a real failure and not a preference:
//
//   - FAIL-OPEN (finding 254): a lead pastes the task's brief, a CLAUDE.md
//     quote, or a test log into design evidence; the line happens to end on the
//     word "matrix"; the gate passes and the green gate now reads as positive
//     evidence that a matrix walk happened when none did. Measured on this
//     lane's own artifact — the shipped recognizer accepts CLAUDE.md:81, a
//     wrapped prose line inside the very convention paragraph that specifies the
//     gate. The document specifying the gate passes the gate.
//   - FAIL-CLOSED (finding 255): a lead writes a REAL, fully enumerated matrix
//     under this repo's dominant label style and the gate refuses it. This
//     change's own fixtures write `LABEL: content` for three of four ALL-CAPS
//     labels, and the shipped docs lead with "a heading LINE containing the word
//     matrix" before narrowing — so the refused shape is the documented one.
//
// A `limit` row records a DECISION about a case the recognizer tolerates rather
// than a requirement it must meet. Flipping a limit row from accept to reject is
// a TIGHTENING and welcome; the row exists so that the tolerance is a decision
// somebody made, not an accident nobody noticed.
func TestMatrixRecognizerAcceptsHeadingsAndRejectsProse(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		want  bool
		limit bool // a tolerated residual, not a requirement — see above
		why   string
	}{
		// ==== ROUND 1 — preserved verbatim, all 11 verdicts unchanged ====
		// Accepted: honest section headings.
		{"atx bare", "## State matrix\n| a | b |\n", true, false,
			"the plainest markdown heading"},
		{"atx descriptive", "### Winner-intent × loser-intent × shutdown-latch matrix\nrows\n", true, false,
			"the heading task 139's matrix would actually have carried — a literal-only recognizer would refuse it"},
		{"allcaps label with colon", "CLASS SWEEP: ...\n\nSTATE MATRIX:\nwinner x loser\n", true, false,
			"task 139's own evidence style (stage_log 523) uses ALL-CAPS labels and no '#' at all"},
		{"allcaps label bare", "INTERLEAVING MATRIX\nrows\n", true, false,
			"the brief names state OR interleaving; the recognizer keys on the word, not the qualifier"},
		{"crlf", "## State matrix\r\nrows\r\n", true, false,
			"a Windows-pasted evidence blob must not be refused over a carriage return"},
		{"indented atx", "  ## state matrix\n", true, false,
			"leading whitespace is not a reason to refuse"},
		{"lowercase label", "state matrix:\n", true, false,
			"case-insensitive, so neither convention is privileged"},

		// Rejected: mentions, not sections.
		{"task 139 round-4 prose verbatim",
			"Also folded in (currently green, carried per the revise notes): a plain-Remove-loses-to-delete-winner " +
				"nil assertion inside TestRemoveAndDeleteYieldsToWinnersDelete, closing the untested quadrant of the " +
				"intent matrix.\n", false, false,
			"THE load-bearing row: this is stage_log 530 verbatim. A recognizer this satisfies gates nothing"},
		{"mid-sentence mention",
			"We considered the interleaving matrix but rejected it because the state space is small.\n", false, false,
			"a mention inside a sentence is not a section"},
		{"task 139 design evidence shape", noMatrixEvidence, false, false,
			"the real, whole, matrix-less design evidence the gate must refuse"},
		{"word inside another word", "The matrixes were considered elsewhere\n", false, false,
			"\\b so a longer word never counts"},
		{"empty", "", false, false,
			"no evidence is no matrix"},

		// ==== ROUND 2 — FAIL-CLOSED (finding 255): real matrices the gate refuses ====
		// Every string here is quoted verbatim from finding 255's narrative, except
		// the numbered one, which is quoted verbatim from the round-2 pre-mortem.
		{"label content — the repo's dominant style",
			"CLASS SWEEP: reviewed.\n\nSTATE MATRIX: winner-intent x loser-intent x shutdown-latch\n" +
				"| winner | loser | latch | outcome |\n", true, false,
			"finding 255's headline: a lead writes a REAL enumerated matrix under this exact label and the " +
				"gate answers no-matrix. The two branches were asymmetric — ATX allowed trailing text, the " +
				"label branch demanded the line END at the word — with nothing documenting the asymmetry"},
		{"allcaps label with a parenthetical",
			"INTERLEAVING MATRIX (3 x 2 x 2)\ncells follow\n", true, false,
			"finding 255 verbatim. Naming the matrix's SHAPE after the word is the most natural thing a " +
				"lead does, and it is the row the pre-mortem caught a candidate table silently dropping"},
		{"title-case label qualified after the word",
			"State matrix — winner x loser:\ncells\n", true, false,
			"finding 255 verbatim — the colon is at the END of the qualification, not glued to the word"},
		{"label leading with the word",
			"Matrix of states:\ncells\n", true, false,
			"finding 255 verbatim — 'matrix' need not be the last word of the label"},
		{"allcaps label with a parenthetical and colon",
			"MATRIX (all cells):\ncells\n", true, false,
			"finding 255 verbatim"},
		{"numbered label",
			"CHOSEN APPROACH:\n1. State matrix: winner × loser\n2. the fix\n", true, false,
			"pre-mortem Break 3 verbatim. The repo's own evidence style numbers its items " +
				"(task 139's stage_log 523 writes 'CHOSEN APPROACH:' then '1.' then '2.')"},

		// ==== ROUND 2 — FAIL-OPEN (finding 254): prose the gate must refuse ====
		// Every string here is quoted verbatim from finding 254's narrative or from
		// the round-2 pre-mortem's measured table.
		{"CLAUDE.md:81 wrapped prose — the artifact that exposed the defect",
			"  walked the whole matrix, every cell checked out immediately, so the matrix\n", false, false,
			"finding 254's measured case, verbatim: a wrapped prose line inside the very convention " +
				"paragraph this task adds. NOT the deliberate-defeat limit riskclass.go documents — this is " +
				"ACCIDENTAL satisfaction by text pasted for unrelated reasons, the class that actually happens"},
		{"quoted brief line",
			"> the brief said: build the matrix\n", false, false,
			"finding 254 names a quoted-brief line as passing; this is the pre-mortem's verbatim probe. " +
				"Quoting the ask is ordinary practice when writing design evidence"},
		{"evidence DENYING a matrix — bare",
			"we never built a matrix\n", false, false,
			"finding 254 verbatim. Evidence that says a matrix was NOT built must not satisfy a gate " +
				"that exists to demand one — this is the sharpest form of the fail-open defect"},
		{"evidence DENYING a matrix — under a label",
			"ROOT CAUSE: nothing to do with a matrix\n", false, false,
			"finding 254 verbatim"},
		{"go test output line",
			"--- FAIL: TestGate/rejects prose ending in matrix\n", false, false,
			"finding 254 names a `go test` output line as passing; this is the pre-mortem's verbatim probe. " +
				"Red/green evidence is pasted test output, so this text is one copy-paste away from any lane"},

		// ==== ROUND 2 — DECISIONS, so they are choices rather than accidents ====
		{"hash with no space is not a heading",
			"#State matrix\ncells\n", false, false,
			"CommonMark: an ATX heading requires whitespace after the '#' run, so this is a paragraph " +
				"beginning with '#'. The shipped recognizer accepts it by writing `#{1,6}[ \\t]*` with a " +
				"ZERO-width gap. Pinned as a deliberate tightening, not left to whichever way the regex fell"},
		{"the old documented limit is now refused",
			"- see the matrix\n", false, false,
			"riskclass.go's ACCEPTED LIMIT paragraph names `- see the matrix` as tolerated. A bullet that " +
				"POINTS at a matrix is not a matrix section, and the round-2 shape refuses it — so the " +
				"paragraph is now wrong and must be rewritten. Pinned so the doc change is forced"},
		{"all-caps shouting prose",
			"THIS HAS NOTHING TO DO WITH A MATRIX\n", true, true,
			"TOLERATED RESIDUAL, not a requirement. ALL-CAPS is the structural marker that separates " +
				"`INTERLEAVING MATRIX` from `we never built a matrix`, and a lead who SHOUTS a denial in " +
				"caps defeats it. Same class as the deliberate-defeat limit: nobody types this by accident, " +
				"where a wrapped prose line is pasted by accident every day. Tightening this row later is " +
				"an improvement — flip it and say so"},
		{"short label-shaped denial ending in a colon",
			"we built the matrix and it raced:\n", true, true,
			"TOLERATED RESIDUAL, and the SECOND one — riskclass.go's ACCEPTED LIMIT paragraph names it in " +
				"prose (`a short label-shaped sentence ending in a colon`) beside the ALL-CAPS one, but only " +
				"the ALL-CAPS one had a row, so half a documented tolerance was unpinned. Branch (2)'s marker " +
				"is the colon, and three words before the word plus none after is inside both budgets, so a " +
				"lead who ends a short denial with a colon satisfies it. Deliberate typing, like the row " +
				"above, not the pasted-prose class. If the recognizer now REFUSES it that is a TIGHTENING to " +
				"record — flip the row to want=false and drop the limit flag; do not widen the regex to " +
				"restore it"},

		// ==== ROUND 3 — DISCRIMINATION: one row per branch-(2) knob ====
		// A drift check mutated matrixSection nine ways; six went red on the rows
		// above and THREE passed the whole table, so three of branch (2)'s
		// structural choices were documented in riskclass.go and constrained by
		// nothing. One row each, chosen so that widening the knob flips exactly
		// that row and nothing else — a row that only re-asserts a verdict some
		// other row already carries adds no discriminating power (finding 256's
		// lesson: 11 rows, three materially different regexes, identical verdicts).
		{"code comment quoting the gate — the paren-position mutant's own case",
			"// The matrix gate (task 145): a concurrent- or destructive-classed task owes a\n", false, false,
			"riskclass.go:53-65 says labelParen is admitted in EXACTLY ONE position — glued to the word — " +
				"and cites THIS line (this repo's own store.go:968) as the measurement: allowing a " +
				"parenthetical anywhere in the label lets the bracket bridge the words between `matrix` and " +
				"the later colon, and the line passes. Nothing pinned that, so the restriction the comment " +
				"calls load-bearing could be relaxed silently. Design evidence quotes code with file:line " +
				"citations as a matter of course, so a code comment clearing the gate is finding 254's class " +
				"exactly"},
		{"parenthetical bridging to a later colon — the same line without the comment marker",
			"The matrix gate (task 145): a concurrent- or destructive-classed task owes a\n", false, false,
			"the row above with `// ` stripped, and it exists because round 3 MEASURED that the row above " +
				"stopped pinning what it claims to. Once labelWordOpen refuses a `//` opener (finding 265), " +
				"that line dies at its first character and never reaches labelParen — so relaxing the paren " +
				"POSITION left the whole suite green, which is finding 256's defect exactly: a restriction " +
				"riskclass.go:53-65 calls load-bearing, constrained by nothing. This line opens with a " +
				"letter, so the opener rule passes it through and the only thing refusing it is the " +
				"position restriction — the bracket would otherwise bridge `gate` between `matrix` and the " +
				"later colon"},
		{"denial with a colon — four words before the word",
			"we never built a matrix:\n", false, false,
			"pins branch (2)'s {0,3} PRE-word budget, which nothing else does. The colon-less " +
				"`we never built a matrix` row above does NOT pin it: that line is refused by the missing " +
				"colon and the missing capitals, so a {0,8} budget refuses it too (measured). Add the colon " +
				"and the line becomes a branch-2 candidate whose only remaining defence is the word count — " +
				"`we never built a` is four words. Widen {0,3} and evidence DENYING a matrix satisfies the " +
				"gate that exists to demand one"},
		{"label-shaped line trailing too much after the word",
			"Matrix of states that we considered and then rejected for good reasons:\n", false, false,
			"pins branch (2)'s {0,4} POST-word budget, the mirror of the row above and equally unpinned. " +
				"`Matrix of states:` is an ACCEPTED row two blocks up, so the word alphabet, the leading " +
				"position and the colon are all satisfied here — the only thing refusing this line is the " +
				"count of words after `matrix`, eleven of them. Widen {0,4} and a sentence saying the " +
				"matrix was REJECTED reads as a matrix section. ELEVEN is too far past the bound to pin " +
				"the bound itself — see the five-word row in the finding-267 block below, which is what " +
				"actually holds the number"},

		// ==== ROUND 3 — FINDING 265: a label must OPEN with a letter or a digit ====
		// labelWord's alphabet is "no sentence punctuation", and a COMMENT MARKER is
		// punctuation-free by that definition — so `//`, `--` and `/*` each counted as
		// the label's first word and every line below cleared the gate. Design
		// evidence quotes source with file:line facts as a matter of course, so these
		// are valid, contract-honouring pastes and not crafted strings. labelWordOpen
		// constrains the FIRST word only; its tail stays `*`, so a one-character word
		// ("a") is still a word and the pre-word budget still bites.
		{"go line comment as the label",
			"// matrix: rebuilt on Stop\n", false, false,
			"finding 265's first listed paste. A `//` comment is the most-quoted shape in this repo's " +
				"design evidence, and under labelWord it is a punctuation-free word — so the line reads " +
				"as `LABEL: content` and clears the gate with no matrix under it"},
		{"sql line comment as the label",
			"-- matrix: one row per pair\n", false, false,
			"finding 265 verbatim. The same defect in the migrations' own comment syntax — and this one " +
				"cleared TWICE over, because the leading-marker group eats the first `-` as a list bullet " +
				"and labelWord ate the second"},
		{"block comment opener as the label",
			"/* matrix: see paper */\n", false, false,
			"finding 265 verbatim. Distinct from the block-comment BODY row in the residuals block below " +
				"(` * matrix: …`), which stays TOLERATED because `*` is a real markdown list marker — " +
				"`/*` is not, and nothing else in this table refuses it"},
		{"go short variable declaration",
			"matrix := make(map[state][]op)\n", false, false,
			"finding 265 verbatim, and the one sub-case the opener rule does NOT reach: `matrix` opens " +
				"the line legitimately, the post-word budget takes zero words, and `:` is the marker — so " +
				"DECLARING a variable named matrix reads as a matrix section. Its own fix is the " +
				"`:(?:[^=\\n]|$)` guard: a colon that is half of `:=` is an assignment operator, not a " +
				"label terminator. Pasting the implementation under CHOSEN APPROACH is ordinary practice"},
		{"the lane's own comment line, fc2d01a verbatim",
			"// matrix:` — four words before the word, a branch-2 candidate whose only\n", false, false,
			"finding 265's decisive evidence, and the reason the class is not hypothetical: this is " +
				"riskclass.go:114 exactly as commit fc2d01a wrote it — a line of the comment block that " +
				"DOCUMENTS this recognizer, matched by the shipped recognizer, in this lane, in this " +
				"round. It was fixed by rewrapping the prose (1242e41) rather than by fixing the " +
				"recognizer, and the whole-file guard read only CLAUDE.md, so the file where it fired " +
				"stayed unguarded. Pinned verbatim so the RECOGNIZER is what has to hold, not the wrap"},

		// ==== ROUND 3 — FINDING 267: the post-word budget, pinned AT its boundary ====
		{"label-shaped line with a five-word trailer",
			"Matrix of states we then rejected:\n", false, false,
			"finding 267: the eleven-word row above is refused by {0,4} and by {0,12} alike, so it pins " +
				"the INTENT and not the NUMBER — mutations {0,5} through {0,10} all left the suite green, " +
				"and at {0,8} the recognizer newly accepted three denial-prose shapes. Five words after " +
				"the word is exactly one past the bound, so widening {0,4} by one flips this row and " +
				"nothing else. Both rows stay: the long one says why the bound exists, this one says " +
				"where it is"},

		// ==== ROUND 3 — FINDING 266: branch (3) carries NO length cap ====
		// The shipped branch (3) admitted a bounded run either side of MATRIX, which
		// is a LENGTH BOUND — the exact discriminator riskclass.go's own comment says
		// it does not use, and which every doc surface denied existed. Measured over
		// the store's real evidence blobs the caps bought zero fail-open value (the
		// capitals do that work), so they were pure fail-closed cost.
		{"allcaps label with a long axis run before the word",
			"WINNER-INTENT X LOSER-INTENT X SHUTDOWN-LATCH MATRIX\n", true, false,
			"finding 266's flagship, and not a synthetic string: it is task 139's three axes spelled out " +
				"— the very matrix this gate exists to force. 44 runes run before ` MATRIX`, past the " +
				"first cap, so the shipped recognizer answered no-matrix on the most likely real heading " +
				"while a shorter six-word label passed"},
		{"allcaps label with a long parenthetical after the word",
			"INTERLEAVING MATRIX (WINNER-INTENT X LOSER-INTENT X SHUTDOWN-LATCH)\n", true, false,
			"finding 266's mirror: 48 runes TRAIL `MATRIX`, past the second cap. `INTERLEAVING MATRIX " +
				"(3 x 2 x 2)` is an accepted row two blocks up, so naming the axes instead of their sizes " +
				"is the same shape — and labelParen is documented as unbounded, which it was under branch " +
				"(2) and was not under branch (3)"},
		{"generated: unbounded run BEFORE the word",
			strings.Repeat("LONG-AXIS-NAME ", 40) + "MATRIX", true, false,
			"GENERATED, ~600 runes, and it pins what the two measured rows cannot. Those pin only that " +
				"the cap is at least 44 and at least 48 — a fix that answered finding 266 by widening the " +
				"cap instead of dropping it passes both and leaves the same defect one longer heading " +
				"away. This row pins the ABSENCE of a cap, so re-introducing one at ANY width goes red"},
		{"generated: unbounded run AFTER the word",
			"MATRIX " + strings.Repeat("(AXIS-A X AXIS-B) ", 40), true, false,
			"the same absence-of-a-cap pin on the TRAILING repeat, because the cap appeared twice and a " +
				"fix that unbounded only one of them would leave the other in place. Go's regexp is RE2 — " +
				"linear time, no backtracking — so an unbounded repeat here is a size question, never a " +
				"ReDoS one"},

		// ==== ROUND 3 — FINDING 268: the carried residuals, one row each ====
		// A residual named in prose and pinned by nothing is how three of this task's
		// findings shipped. riskclass.go's ACCEPTED LIMIT paragraph names five; the
		// first three had no row at all, and the last two are finding 268's N1 and N3
		// — structurally undecidable, therefore permanent.
		{"the LONG shouted denial",
			"THIS DESIGN HAS ABSOLUTELY NOTHING WHATSOEVER TO DO WITH ANY KIND OF MATRIX\n", true, true,
			"TOLERATED RESIDUAL, and the row that shows the length cap was never a defence: the SHORT " +
				"shouted denial two blocks up was accepted and this LONG one was refused — by the cap, " +
				"purely by accident of length. Dropping the cap (finding 266) accepts both, which is " +
				"consistent rather than worse: ALL-CAPS is branch (3)'s whole marker, and shouting a " +
				"denial in capitals defeats it deliberately. Tighten it later by finding a better marker " +
				"than capitals — never by re-capping the length, which refuses the two honest long " +
				"headings above in order to catch this one"},
		{"block-comment body line",
			" * matrix: rebuilt on Stop\n", true, true,
			"TOLERATED RESIDUAL. ` * ` is a block-comment continuation AND `*` is a legitimate markdown " +
				"list marker; the leading-marker group cannot tell them apart, so this clears the gate " +
				"where the `/* matrix: …` opener row above does not. Refusing it means dropping `*` from " +
				"the marker set and losing a real bullet style — a trade nobody has measured, so it is " +
				"recorded as tolerated rather than taken blind"},
		{"unified diff added line",
			"+\tmatrix: buildMatrix(),\n", true, true,
			"TOLERATED RESIDUAL, and the most reachable of the three: `+` is a markdown list marker, so " +
				"a diff's added line is indistinguishable from a bulleted label, and pasting a diff into " +
				"design evidence is ordinary. The same trade as the row above, at `+` instead of `*`"},
		{"bare '#' comment line — finding 268 N1",
			"# matrix: rebuilt on Stop\n", true, true,
			"TOLERATED RESIDUAL and PERMANENTLY latent: `# matrix: …` in a shell script or a YAML file " +
				"is byte-identical to a markdown ATX h1 containing the word. No line-shaped rule can " +
				"separate them, so branch (1) admits it by construction — which is why finding 265 put " +
				"this sub-case out of scope. The row exists so the tolerance is recorded rather than " +
				"rediscovered by a later round"},
		{"bare YAML strategy key — finding 268 N3",
			"      matrix:\n        go: [1.22, 1.23]\n", true, true,
			"TOLERATED RESIDUAL, the last one riskclass.go's ACCEPTED LIMIT paragraph names. A GitHub " +
				"Actions `matrix:` key is indistinguishable from a legitimate bare label: `Matrix of " +
				"states:` and this differ only in what follows the colon, and the recognizer never reads " +
				"what follows the colon. Latent by the same undecidability as the row above"},

		// ==== ROUND 3 — DECISION: unicode list markers are REFUSED ====
		{"unicode bullet before a real label",
			"• State matrix: winner x loser\n", false, false,
			"A DECISION, taken in the tightening direction, and recorded because it is a real cost: `•` " +
				"(U+2022, category So) is neither \\p{L} nor \\p{N}, so the opener rule refuses a genuine " +
				"matrix label carried under a unicode bullet. The alternative was widening the " +
				"leading-marker alternation to `•·–—‣▪` and accepting these lines. The REFUSAL is what is " +
				"pinned: it fails CLOSED — the lead reads no-matrix, rewrites `•` as `-`, and advances, " +
				"loud and recoverable in one edit — where widening adds new ACCEPT surface in a final " +
				"round on no measurement, and every accept this task added on no measurement became a " +
				"finding. If a real lane hits this, flip the row and widen the alternation: a decision " +
				"somebody makes, not a gap nobody noticed"},
		{"en-dash bullet before a real label",
			"– State matrix: winner x loser\n", false, false,
			"the same decision at the other bullet a lead actually produces — U+2013 EN DASH, what an " +
				"editor autocorrects a leading `-` into. One row per character rather than one for the " +
				"set, because `•` is category So and `–` is category Pd: \\p{L}\\p{N} excludes them for " +
				"different reasons, so a widening that admitted only one would leave the other row red"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := HasMatrixSection(c.in)
			if got == c.want {
				return
			}
			direction := "FAIL-OPEN (finding 254): prose satisfies the gate"
			if c.want {
				direction = "FAIL-CLOSED (finding 255): a real matrix section is refused"
			}
			note := ""
			if c.limit {
				note = "\nNOTE: this is a `limit` row — a tolerated residual. If the recognizer now REFUSES " +
					"it, that is a tightening, not a regression: flip the row to want=false, drop the limit " +
					"flag, and record the improvement."
			}
			t.Errorf("HasMatrixSection = %v, want %v — %s\nwhy: %s\ninput: %q%s",
				got, c.want, direction, c.why, c.in, note)
		})
	}
}

// laneGuardExclusions are the only files in the lane allowed to satisfy the
// recognizer, because their content IS matrix fixtures: the two test files that
// carry accepted-shape strings on purpose.
//
// THE COST OF THIS LIST, stated because it is a real one and will be paid: a
// future document with a LEGITIMATE matrix heading in it — a design note, a
// README section that walks a state matrix, an ADR — joins this list, and
// somebody has to notice the red and decide that. That is the price of asserting
// over the whole tree instead of one file. It is worth paying, because the
// alternative is what round 2 shipped: a single-file assertion is dodged by a
// fix that special-cases that file, and the file where the defect ACTUALLY fired
// (riskclass.go, finding 265) was not the file being guarded.
var laneGuardExclusions = []string{
	"internal/store/riskclass_test.go",
	"tests/risk_class_test.go",
}

// TestNoLaneFileIsAMatrixSection is finding 254's measured case widened to
// finding 265's: not "CLAUDE.md must not satisfy the gate" but "NOTHING a lead
// might paste out of this repo may satisfy it".
//
// Round 2 guarded CLAUDE.md alone. In the same round, riskclass.go:114 — a line
// of the comment block documenting this very recognizer — began `// matrix:` and
// matched, and the guard could not see it. The repair shipped as a REWRAP of the
// prose (1242e41), which is fixing the document to fit the regex. This walk is
// the guard that makes the regex fit the documents: every .go, .md, .sql and .sh
// file in the lane, which is the only corpus of real, un-cherry-picked prose the
// suite has.
//
// On failure it names every offending line, because "the file matches" is not
// actionable and "riskclass.go:114 matches, here it is" is.
func TestNoLaneFileIsAMatrixSection(t *testing.T) {
	// go test runs with CWD = the package dir, so the lane root is two up.
	const root = "../.."
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			// In a worktree .git is a FILE, in a clone it is a directory; skip
			// either, and never read whatever git has staged in there.
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".md", ".sql", ".sh":
		default:
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if slices.Contains(laneGuardExclusions, rel) {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		scanned++
		if !HasMatrixSection(string(body)) {
			return nil
		}
		var offending []string
		for i, line := range strings.Split(string(body), "\n") {
			if HasMatrixSection(line) {
				offending = append(offending, fmt.Sprintf("  %s:%d  %q", rel, i+1, line))
			}
		}
		t.Errorf("HasMatrixSection(<whole %s>) = true — a file in this lane satisfies the gate "+
			"(findings 254, 265). Any lead who pastes this text into design evidence as context clears "+
			"the gate with no matrix enumerated anywhere, and the green gate then reads as positive "+
			"evidence that the walk happened. Fix the RECOGNIZER, not the file — rewrapping the prose "+
			"is what round 2 did and what finding 265 caught. If the file genuinely carries a real "+
			"matrix heading, add it to laneGuardExclusions and say why.\n%d offending line(s):\n%s",
			rel, len(offending), strings.Join(offending, "\n"))
		return nil
	})
	if err != nil {
		// A hard failure, never a skip: a guard that quietly walks nothing when the
		// layout moves is the guard not being there at all.
		t.Fatalf("walk %s: %v — this test's subject is the whole lane; if the layout changed, "+
			"fix the walk, do not drop the assertion", root, err)
	}
	// A floor, for the same reason: a wrong root or an over-broad exclusion list
	// turns this into a test that reads zero files and passes. The lane carries
	// ~190 matching files, so 50 is a floor that only a broken walk trips.
	if scanned < 50 {
		t.Fatalf("the lane walk scanned only %d file(s) from %q — expected the whole tree. "+
			"A guard that reads nothing passes for the wrong reason", scanned, root)
	}
}

// TestRequiresMatrixCoversExactlyConcurrentAndDestructive pins which classes owe
// a matrix. 'pure' is a RECORDED statement that the classification was considered
// and answered — the difference between "not risky" and "nobody asked" — so it is
// a named class that gates nothing, and "" (unset, what every pre-0028 row
// carries) gates nothing either.
func TestRequiresMatrixCoversExactlyConcurrentAndDestructive(t *testing.T) {
	for _, c := range []struct {
		class string
		want  bool
	}{
		{"concurrent", true},
		{"destructive", true},
		{"pure", false},
		{"", false},
		{"spicy", false}, // never storable (the column CHECK), still answered
	} {
		if got := RequiresMatrix(c.class); got != c.want {
			t.Errorf("RequiresMatrix(%q) = %v, want %v", c.class, got, c.want)
		}
	}
}

// --- Enum mirroring ------------------------------------------------------

// checkValues extracts the literal list from a `CHECK (<col> IN ('a', 'b'))`
// clause in a migration body, so the mirror assertion reads the DB's own
// vocabulary rather than a second hand-written copy of it.
func checkValues(t *testing.T, body, column string) []string {
	t.Helper()
	re := regexp.MustCompile(`CHECK\s*\(\s*` + regexp.QuoteMeta(column) + `\s+IN\s*\(([^)]*)\)`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no `CHECK (%s IN (...))` clause found in the migration body:\n%s", column, body)
	}
	var out []string
	for _, raw := range strings.Split(m[1], ",") {
		out = append(out, strings.Trim(strings.TrimSpace(raw), "'"))
	}
	sort.Strings(out)
	return out
}

// TestValidRiskClassesMirrorsTheColumnCheck holds the convention store.go:36-43
// states verbatim for ValidStatuses: the Go slice MUST stay in sync with the
// CHECK constraint, because the DB is the ultimate gate and the mirror only
// exists to make the tools layer's refusal friendly.
//
// It also pins the ONE documented deviation: "" is legal in the COLUMN (it is
// the default every pre-0028 row carries) and deliberately ABSENT from
// ValidRiskClasses, because "" is the ABSENCE of a class — listing it would
// offer "unset" to a caller as a fourth class. An undocumented deviation and a
// drifted mirror look identical from the outside, so the deviation is asserted
// in both directions rather than tolerated by omission.
func TestValidRiskClassesMirrorsTheColumnCheck(t *testing.T) {
	body := riskClassMigrationBody(t)
	inColumn := checkValues(t, body, "risk_class")

	if !slices.Contains(inColumn, "") {
		t.Errorf("the risk_class CHECK does not admit '' (%v) — every pre-0028 row defaults to it, "+
			"so a CHECK without '' makes the migration itself unappliable", inColumn)
	}
	if slices.Contains(ValidRiskClasses, "") {
		t.Errorf("ValidRiskClasses contains '' (%v) — '' is the ABSENCE of a class, not a fourth choice; "+
			"the tools layer handles it explicitly as omit/clear", ValidRiskClasses)
	}

	wantSlice := make([]string, 0, len(inColumn))
	for _, v := range inColumn {
		if v != "" {
			wantSlice = append(wantSlice, v)
		}
	}
	gotSlice := slices.Clone(ValidRiskClasses)
	sort.Strings(gotSlice)
	if !slices.Equal(gotSlice, wantSlice) {
		t.Errorf("ValidRiskClasses = %v, want %v (the CHECK's named values, minus '') — "+
			"the mirror has drifted from the constraint it mirrors", gotSlice, wantSlice)
	}

	for _, v := range ValidRiskClasses {
		if !IsValidRiskClass(v) {
			t.Errorf("IsValidRiskClass(%q) = false for a value in ValidRiskClasses", v)
		}
	}
	if IsValidRiskClass("") {
		t.Error("IsValidRiskClass(\"\") = true — '' must not read as a named class")
	}
	if IsValidRiskClass("spicy") {
		t.Error("IsValidRiskClass(\"spicy\") = true — an unknown value must be refused")
	}
}

// riskClassMigrationBody returns the body of the migration that introduces
// risk_class, selected by CONTENT rather than by number so the assertion does
// not depend on which slot the implementation picks.
func riskClassMigrationBody(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var names []string
	var body string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
		b, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(b), "risk_class") {
			if body != "" {
				t.Fatalf("more than one migration mentions risk_class — the column is added once")
			}
			body = string(b)
		}
	}
	if body == "" {
		sort.Strings(names)
		t.Fatalf("no migration introduces risk_class (applied all of %v)", names)
	}
	return body
}

// --- Round-trip through the store ---------------------------------------

// TestRiskClassRoundTripsThroughTheStore pins acceptance criterion 1 at the
// layer that owns the column: created with a class, read back with it, listed
// with it, changed, and CLEARED. The clear is the escape hatch the gate's
// refusal points at — a mis-classified task must not be a dead end, since mago
// has no human channel (the ErrReroundCap precedent, store.go:113-124).
func TestRiskClassRoundTripsThroughTheStore(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")

	got, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.RiskClass != "concurrent" {
		t.Errorf("GetTask risk_class = %q, want %q", got.RiskClass, "concurrent")
	}

	list, err := st.ListTasks(ctx, "")
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if len(list) != 1 || list[0].RiskClass != "concurrent" {
		t.Errorf("ListTasks risk_class = %+v, want one row carrying %q", list, "concurrent")
	}

	// Change it.
	destructive := "destructive"
	updated, err := st.UpdateTask(ctx, 1, nil, nil, nil, &destructive)
	if err != nil {
		t.Fatalf("update risk_class: %v", err)
	}
	if updated.RiskClass != "destructive" {
		t.Errorf("after update risk_class = %q, want %q", updated.RiskClass, "destructive")
	}

	// Clear it. nil means "leave unchanged"; a pointer to "" means "clear".
	blank := ""
	cleared, err := st.UpdateTask(ctx, 1, nil, nil, nil, &blank)
	if err != nil {
		t.Fatalf("clear risk_class: %v", err)
	}
	if cleared.RiskClass != "" {
		t.Errorf("after clear risk_class = %q, want \"\" — a wrong classification must be clearable", cleared.RiskClass)
	}

	// nil leaves it alone, which is what makes the clear above meaningful.
	concurrent := "concurrent"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &concurrent); err != nil {
		t.Fatalf("re-set risk_class: %v", err)
	}
	subject := "renamed"
	untouched, err := st.UpdateTask(ctx, 1, &subject, nil, nil, nil)
	if err != nil {
		t.Fatalf("update subject only: %v", err)
	}
	if untouched.RiskClass != "concurrent" {
		t.Errorf("a subject-only update changed risk_class to %q — nil must mean unchanged", untouched.RiskClass)
	}
}

// TestUnclassedTaskReadsAsUnset pins the migration-safety property at the Go
// level: a task created without a class carries "", not a NULL and not a
// surprise default. "" is ONE value for "unknown", per 0020_findings.sql:44-46.
func TestUnclassedTaskReadsAsUnset(t *testing.T) {
	st, ctx := classedTask(t, "")
	got, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.RiskClass != "" {
		t.Errorf("unclassed task risk_class = %q, want \"\"", got.RiskClass)
	}
}

// --- The gate fires ------------------------------------------------------

// TestDesignAdvanceRefusedWithoutMatrixSection is acceptance criterion 2. Both
// gating classes are covered, because task 139 was BOTH — and a gate wired to
// only one of them would have caught it anyway, which is exactly the kind of
// half-fix a single-class test cannot see.
func TestDesignAdvanceRefusedWithoutMatrixSection(t *testing.T) {
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			_, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
			if !errors.Is(err, ErrNoMatrix) {
				t.Fatalf("advance to design with no matrix section: err = %v, want ErrNoMatrix", err)
			}
			// The refusal must NAME what is missing (criterion 2). Matched on the
			// sentinel above; the text is checked only for the noun a reader needs.
			if !strings.Contains(strings.ToLower(err.Error()), "matrix") {
				t.Errorf("refusal does not name the matrix: %q", err)
			}

			// And the stage must not have moved: a refused advance writes nothing.
			task, gerr := st.GetTask(ctx, 1)
			if gerr != nil {
				t.Fatalf("get task: %v", gerr)
			}
			if task.Stage != "plan" {
				t.Errorf("stage = %q after a refused advance, want plan — the transaction must roll back", task.Stage)
			}
			log, lerr := st.StageLog(ctx, 1)
			if lerr != nil {
				t.Fatalf("stage log: %v", lerr)
			}
			if len(log) != 0 {
				t.Errorf("stage_log has %d row(s) after a refused advance, want 0 — "+
					"a refused advance must not record evidence", len(log))
			}
		})
	}
}

// TestDesignAdvanceAcceptedWithMatrixSection is the other half of criterion 2:
// the SAME evidence plus a matrix heading passes. Same fixture, one added
// section — so nothing but the heading can explain the change in verdict.
func TestDesignAdvanceAcceptedWithMatrixSection(t *testing.T) {
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			task, err := st.AdvanceStage(ctx, 1, "design", matrixEvidence)
			if err != nil {
				t.Fatalf("advance to design WITH a matrix section: %v", err)
			}
			if task.Stage != "design" {
				t.Errorf("stage = %q, want design", task.Stage)
			}
		})
	}
}

// labelMatrixEvidence is the SAME design evidence as matrixEvidence, carrying a
// matrix under this repo's ALL-CAPS `LABEL: content` style instead of an ATX
// heading. Finding 255's second half: both round-1 gate-level accept fixtures
// used the ATX shape only, so the label branch's accept path was never exercised
// end to end and could be broken without any gate-level test noticing.
//
// This is ADDED beside the ATX fixture, never swapped for it — the pre-mortem
// flagged the swap explicitly, because switching would trade one uncovered
// branch for the other and leave the suite exactly as blind as it was.
const labelMatrixEvidence = noMatrixEvidence + `

STATE MATRIX: winner-intent x loser-intent x shutdown-latch

| winner | loser  | latch   | outcome                               |
|--------|--------|---------|---------------------------------------|
| delete | delete | open    | loser yields nil                      |
| delete | plain  | open    | loser yields nil                      |
| plain  | delete | open    | loser errors "files were not deleted" |
| delete | delete | latched | fresh delete refused, mark handed back|`

// TestDesignAdvanceAcceptedWithLabelContentMatrixSection is finding 255 at the
// GATE, not just at the recognizer: a lead classes a task concurrent, writes a
// real fully-enumerated matrix in the repo's dominant label style, and
// task_advance answers no-matrix — refusing evidence that contains exactly the
// artifact the gate exists to demand.
//
// Both gating classes, because the refusal is per-class and a half-fix that
// covered only `concurrent` would still block every destructive task.
func TestDesignAdvanceAcceptedWithLabelContentMatrixSection(t *testing.T) {
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			task, err := st.AdvanceStage(ctx, 1, "design", labelMatrixEvidence)
			if err != nil {
				t.Fatalf("advance to design with a LABEL: content matrix section: %v — this is the repo's "+
					"OWN dominant evidence style (finding 255), and the shipped docs lead with \"a heading "+
					"LINE containing the word matrix\" before narrowing, so the refused shape is the "+
					"documented one", err)
			}
			if task.Stage != "design" {
				t.Errorf("stage = %q, want design", task.Stage)
			}
		})
	}
}

// TestReclassifyingBeforeTheAdvanceClearsTheObligation pins the escape hatch the
// refusal's `next` points at, and the reason it works: AdvanceStage reads
// risk_class FRESH inside its own transaction rather than from a value cached at
// task_create. Without that, the refusal would be a dead end — and mago has no
// human channel to appeal to.
func TestReclassifyingBeforeTheAdvanceClearsTheObligation(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); !errors.Is(err, ErrNoMatrix) {
		t.Fatalf("precondition: want ErrNoMatrix, got %v", err)
	}
	pure := "pure"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &pure); err != nil {
		t.Fatalf("reclassify to pure: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); err != nil {
		t.Fatalf("advance after reclassifying to pure: %v — the gate must re-read the class, "+
			"or a mis-classified task can never advance", err)
	}
}

// --- The gate does NOT fire ---------------------------------------------

// TestUnclassedAndPureDesignAdvanceUnchanged is acceptance criterion 3: a task
// with no class, and one classed 'pure', advance to design on exactly today's
// terms — matrix-less evidence and all.
func TestUnclassedAndPureDesignAdvanceUnchanged(t *testing.T) {
	for _, class := range []string{"", "pure"} {
		name := class
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			task, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
			if err != nil {
				t.Fatalf("advance to design with risk_class %q: %v — unset and pure gate NOTHING", class, err)
			}
			if task.Stage != "design" {
				t.Errorf("stage = %q, want design", task.Stage)
			}
		})
	}
}

// TestMatrixGateFiresOnlyAtTheDesignAdvance pins the `to == "design"` conjunct
// the design evidence called load-bearing. A concurrent task's design→red,
// red→green and green→red advances carry TEST OUTPUT — there is no matrix in a
// `--- FAIL: TestX` block and there should not be. A gate that dropped the `to`
// check would deadlock every risk-classed task at its second advance, and no
// other test in this suite would notice, because every other task is unclassed.
func TestMatrixGateFiresOnlyAtTheDesignAdvance(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")

	if _, err := st.AdvanceStage(ctx, 1, "design", matrixEvidence); err != nil {
		t.Fatalf("advance to design: %v", err)
	}
	// Each of these carries evidence with no matrix in it, which is correct for
	// what the stage claims.
	for _, step := range []struct{ to, evidence string }{
		{"red", "--- FAIL: TestShutdownYieldsToClaimedDelete\n    remove_files_test.go:425: a delete asked during shutdown must yield nil"},
		{"green", "ok mariovisnjic/go-torrent 117.141s — full -race suite green"},
		{"red", "--- FAIL: TestShutdownRefusalRepeats — the second delete must be refused too"},
	} {
		task, err := st.AdvanceStage(ctx, 1, step.to, step.evidence)
		if err != nil {
			t.Fatalf("advance to %q on a concurrent task: %v — the matrix gate must fire ONLY at "+
				"to_stage=design; test output has no matrix and needs none", step.to, err)
		}
		if task.Stage != step.to {
			t.Errorf("stage = %q, want %q", task.Stage, step.to)
		}
	}
}

// TestClassifyingAfterTheDesignAdvanceRefusesNothing states the boundary a
// reader may reasonably expect the other way: the gate is evaluated AT the
// advance and stores no obligation, so classifying a task mid-flight does not
// retroactively invalidate a design that already landed.
func TestClassifyingAfterTheDesignAdvanceRefusesNothing(t *testing.T) {
	st, ctx := classedTask(t, "")
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); err != nil {
		t.Fatalf("advance to design unclassed: %v", err)
	}
	concurrent := "concurrent"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &concurrent); err != nil {
		t.Fatalf("classify after the fact: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "red", "--- FAIL: TestX"); err != nil {
		t.Fatalf("advance to red after a late classification: %v — the gate keys on the ADVANCE, "+
			"not on a stored obligation", err)
	}
}

// TestIllegalTransitionOutranksTheMatrixGate pins the ORDER of the two checks. A
// plan→green skip is a stage skip whatever the evidence says, and reporting it
// as a missing matrix would send the caller to fix the wrong thing.
func TestIllegalTransitionOutranksTheMatrixGate(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")
	_, err := st.AdvanceStage(ctx, 1, "green", noMatrixEvidence)
	if !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("plan→green on a concurrent task: err = %v, want ErrIllegalTransition", err)
	}
	if errors.Is(err, ErrNoMatrix) {
		t.Error("a stage skip was reported as a missing matrix — the caller would fix the wrong thing")
	}
}

// TestLaneGateOutranksTheMatrixGate keeps the existing first gate first: a task
// with no lane is refused for the lane, not for the matrix, whatever its class.
// The lane is the enforced FIRST step of every task (0007_lane_gate.sql).
func TestLaneGateOutranksTheMatrixGate(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "no lane", "", "", "", "concurrent"); err != nil {
		t.Fatalf("create task: %v", err)
	}
	_, err = st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
	if !errors.Is(err, ErrNoLane) {
		t.Fatalf("laneless concurrent task: err = %v, want ErrNoLane", err)
	}
}
