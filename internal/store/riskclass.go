package store

import (
	"errors"
	"regexp"
	"slices"
)

// ValidRiskClasses is the set of NAMED risk classes a task may carry, mirroring
// the CHECK constraint in migrations/0028_risk_class.sql the same way
// ValidStatuses mirrors 0001's — the DB is the ultimate gate; this mirror just
// lets the tools layer reject a bad value with a friendly message before the
// write instead of surfacing a raw constraint error.
//
// THE ONE DEVIATION FROM THAT MIRROR, deliberate and stated at both ends (see
// the migration's own comment): the COLUMN also admits "", and this slice does
// not. The column must admit it — "" is the default every pre-0028 row takes, so
// a CHECK without it could not be applied at all — while this slice must not
// offer it, because "" is the ABSENCE of a class, not a fourth choice. A tool
// that listed "" among the options would be inviting callers to pick "unset" as
// a classification. The tools layer therefore handles "" explicitly: omitted at
// task_create, and "clear this" at task_update.
//
// concurrent and destructive are the two that COST something (see
// RequiresMatrix). 'pure' costs nothing and is still worth storing: it is a
// recorded statement that the classification was considered and answered, which
// is the difference between "not risky" and "nobody asked".
var ValidRiskClasses = []string{"concurrent", "destructive", "pure"}

// IsValidRiskClass reports whether s is a named risk class. "" is not one — it
// is the absence of a class, and the callers that accept it say so themselves.
func IsValidRiskClass(s string) bool { return slices.Contains(ValidRiskClasses, s) }

// matrixClasses are the risk classes that owe a state/interleaving-matrix
// section in their design evidence. 'pure' and "" owe nothing, which is the
// whole of "unset and pure are zero behaviour change".
var matrixClasses = []string{"concurrent", "destructive"}

// RequiresMatrix reports whether a risk class owes a matrix section at the
// design advance. Exported so the tools layer can tailor its guidance without
// re-deriving the predicate — one definition, so the hint and the gate can never
// disagree about which tasks owe one.
func RequiresMatrix(riskClass string) bool { return slices.Contains(matrixClasses, riskClass) }

// labelWord is ONE word of a label: no sentence punctuation, no quoting, no
// brackets, no colon. This alphabet is a STRUCTURAL marker and not a length
// bound — it is the difference between a label and a sentence, because a
// sentence reaches its first comma, period, quote or bracket almost immediately
// and a label never does. It is what refuses `walked the whole matrix, every
// cell …` (a comma at word four) without asking how long the line is.
const labelWord = `[^\s:;.,!?()<>"'` + "`" + `]+`

// labelWordOpen is labelWord constrained to OPEN with a letter or a digit, and
// it applies to the FIRST word of a label only. That one restriction is what
// separates a label from a QUOTED LINE OF SOURCE, because labelWord's alphabet —
// "no sentence punctuation" — admits every comment introducer there is: `//`,
// `--` and `/*` are punctuation-free by that definition, so each counted as the
// label's opening word and `// matrix: rebuilt on Stop` read as `LABEL: content`.
//
// Finding 265, and measured rather than imagined: fc2d01a's own riskclass.go:114
// — a line of THIS comment block — began `// matrix:` and the shipped recognizer
// matched it. Round 2 repaired that by rewrapping the paragraph (1242e41), which
// is fixing the document to fit the regex; this constant fixes the regex to fit
// the documents, and TestNoLaneFileIsAMatrixSection walks every .go/.md/.sql/.sh
// file in the lane to keep it that way.
//
// The tail stays `*` rather than `+`, deliberately: a one-character word ("a") is
// still a word, so the opener is counted by the pre-word budget like any other
// and `we never built a matrix:` stays refused at four words.
//
// THE COST, taken as a decision rather than met by accident: a unicode bullet
// (`• State matrix: winner x loser`) is now REFUSED, U+2022 being neither \p{L}
// nor \p{N}. It fails CLOSED — the lead reads no-matrix, rewrites the bullet as
// `-`, and advances — where admitting `•·–—‣▪` to the leading-marker set would
// add accept surface nobody has measured. riskclass_test.go pins the refusal, so
// widening it later is somebody's decision and not a side effect.
const labelWordOpen = `[\p{L}\p{N}][^\s:;.,!?()<>"'` + "`" + `]*`

// labelParen is a parenthetical qualifier attached DIRECTLY to the word — the
// shape a lead uses to name the matrix's dimensions: `MATRIX (all cells):`. It
// carries no length bound because its own brackets are the delimiter; that is
// the point of preferring structure to a character budget.
//
// It is admitted in exactly one position — immediately after "matrix", with no
// words between — and nowhere else. Measured, that restriction is load-bearing:
// allowing a parenthetical anywhere in the label made
// `// The matrix gate (task 145): a concurrent- or destructive-classed task…`
// (this repo's own store.go:968) satisfy the gate, because the bracket bridged
// the words between "matrix" and a later colon. Design evidence quotes code with
// file:line citations as a matter of course, so a code comment clearing the gate
// is finding 254's class exactly, not a corner.
const labelParen = `\([^)\n]*\)`

// notLower is "not a lowercase letter", with `x` admitted because x is the
// dimension separator every matrix heading in this repo uses (`3 x 2 x 2`,
// `winner x loser x latch`). It is what makes branch (3)'s ALL-CAPS test survive
// contact with real headings.
const notLower = `(?:[^\na-z]|x)`

// matrixSection recognizes the state/interleaving-MATRIX section heading a
// concurrent- or destructive-classed task owes at its design advance. THREE
// accepted shapes, each gated by a STRUCTURAL marker rather than a length
// threshold — which is the correction round 2 bought:
//
//	(1) ATX HEADING — '#'..'######' followed by whitespace, text containing
//	    "matrix" anywhere in it. The '#' + space IS the marker (CommonMark
//	    requires the space; `#State matrix` is a paragraph, not a heading), so
//	    the text after it is deliberately unbounded: a long descriptive heading
//	    is exactly the shape a real matrix heading takes.
//	      "## State matrix" / "### winner × loser × shutdown-latch matrix"
//	(2) LABEL: CONTENT — "matrix" before the FIRST colon, in a segment built
//	    only from label tokens. The COLON is the marker. This is the shape task
//	    139's own evidence writes (stage_log 523: "ALTERNATIVES CONSIDERED:",
//	    "CLASS SWEEP:", "CHOSEN APPROACH:" then "1." / "2.") and the one round 1
//	    refused. The segment must OPEN with a letter or a digit (labelWordOpen),
//	    and the marker colon must not be the colon of `:=` — without those two
//	    restrictions a quoted line of source is a label, which is finding 265.
//	      "STATE MATRIX: winner-intent x loser-intent x shutdown-latch"
//	      "Matrix of states:" / "State matrix — winner x loser:" / "MATRIX (all cells):"
//	(3) BARE ALL-CAPS LABEL — no colon, the line ends after the label.
//	    ALL-CAPS is the marker, and it is the only thing that actually separates
//	    `INTERLEAVING MATRIX` from `we never built a matrix`; no character budget
//	    can, because the fail-open case just needs a shorter sentence. The runs
//	    either side of the word are UNBOUNDED, which round 2 got wrong: it capped
//	    each at 40 runes, so `WINNER-INTENT X LOSER-INTENT X SHUTDOWN-LATCH
//	    MATRIX` — task 139's own three axes, the heading this gate exists to
//	    force — was refused (finding 266).
//	      "INTERLEAVING MATRIX" / "INTERLEAVING MATRIX (3 x 2 x 2)"
//
// A leading list marker ('-', '*', '+', '1.', '2)') is consumed before all
// three, so a matrix section inside a numbered plan still counts —
// "1. State matrix: winner × loser" is the repo's own numbered-item style.
//
// WHY LENGTH BOUNDS ARE NOT USED AS THE DISCRIMINATOR. Round 2's pre-mortem
// measured a bounded-length candidate against the lane and it was WORSE than the
// shipped regex: 11 prose matches against 9. A bound cannot separate prose from
// a label, because a shorter sentence always slips under it — and it
// simultaneously refuses long, honest headings (a 4-axis matrix heading is 61
// characters). The word counts that remain in branch (2) ({0,3} before the word,
// {0,4} after) are a secondary bound on an already-structural shape, not the
// discriminator — and WHICH string each one refuses matters, because round 2
// stated it wrongly. The bare `we never built a matrix` is NOT what {0,3}
// refuses: that line dies on the missing colon (branch 2) and the missing
// capitals (branch 3), and measured, a {0,8} pre-word bound refuses it too. What
// {0,3} actually refuses is the COLON-TERMINATED variant,
// `we never built a matrix:` — four words before the word, a branch-2 candidate
// whose only remaining defence IS the count — and what {0,4} refuses is a label-shaped line
// trailing too much after it (`Matrix of states that we considered and then
// rejected for good reasons:`, which a {0,12} bound admits, next to the accepted
// `Matrix of states:`). Both bounds bite only once the label alphabet has already
// refused everything with punctuation in it.
//
// Branch (3) carries NO bound at all, and the emphasis is round 3's correction:
// round 2 shipped a 40-rune cap either side of the word while every doc surface,
// this paragraph included, said no length bound was used. Measured, those caps
// bought nothing in the fail-open direction — the capitals do that work — and
// cost the fail-closed direction task 139's own heading (finding 266).
//
// riskclass_test.go carries one row per bound AT ITS BOUNDARY, so widening any
// of them goes red. That sentence was FALSE when round 2 wrote it: the {0,4} row
// used an eleven-word trailer against a four-word bound, so {0,5} through {0,10}
// all stayed green and {0,8} newly admitted three denial-prose shapes (finding
// 267). A five-word-trailer row is what makes it true now, and the two GENERATED
// ~600-rune rows are what keep branch (3) uncapped — a cap re-introduced at ANY
// width reddens them, where the two measured long-heading rows alone would only
// push it wider.
//
// DELIBERATELY NOT "the word matrix appears somewhere". Task 139's round-4 stage
// evidence (stage_log 530) contains "closing the untested quadrant of the intent
// matrix" in running prose — on a task whose design carried no matrix section at
// all — so a mention-test would have passed the exact evidence this gate exists
// to refuse.
//
// AND DELIBERATELY NOT "any line ending in the word", which is what round 1
// shipped and what finding 254 caught: the lane's own CLAUDE.md satisfied it at
// line 81, a wrapped prose line inside the very paragraph that specifies this
// gate. The failure that matters is not someone DEFEATING the recognizer on
// purpose — it is a lead pasting a brief, a convention quote or a `go test` log
// into evidence and clearing the gate by accident, after which the green reads
// as positive proof that a matrix walk happened. Every branch above is shaped
// against that accident.
//
// Case-insensitive except branch (3), which is explicitly case-SENSITIVE
// ((?-i:...)) because its whole discriminator is the capitals. Multiline, so
// each branch is anchored to a line rather than floating in the blob.
// [ \t\r]* before $ so a CRLF-pasted evidence blob still matches; \b after
// "matrix" so a longer word ("matrixes") never counts.
//
// ACCEPTED LIMITS, each stated here AND carrying a limit=true row in
// riskclass_test.go — because a residual named only in prose is exactly how
// three of this task's defects shipped. Seven of them, in two groups.
//
// DELIBERATE TYPING — someone had to mean it:
//
//	(L1) ALL-CAPS prose containing the word satisfies branch (3):
//	     "THIS HAS NOTHING TO DO WITH A MATRIX".
//	(L2) So does a LONG one: "THIS DESIGN HAS ABSOLUTELY NOTHING WHATSOEVER TO
//	     DO WITH ANY KIND OF MATRIX". Round 2 accepted (L1) and refused (L2),
//	     purely by accident of a length cap it should not have carried; dropping
//	     the cap makes the pair consistent.
//	(L3) A short label-shaped sentence ending in a colon satisfies branch (2):
//	     "we built the matrix and it raced:".
//
// STRUCTURALLY UNDECIDABLE — no line-shaped rule can separate them from the
// shapes above, so they are permanent (finding 268, N1 and N3):
//
//	(L4) A block-comment BODY line, " * matrix: rebuilt on Stop", and
//	(L5) a unified-diff added line, "+\tmatrix: buildMatrix(),", both satisfy
//	     branch (2) — because ` * ` and `+ ` are also legitimate markdown list
//	     markers, and the leading-marker group cannot tell the two uses apart.
//	     Refusing them means dropping `*` or `+` from the marker set and losing
//	     a real bullet style: a trade nobody has measured.
//	(L6) A bare `#` comment line, "# matrix: rebuilt on Stop", satisfies branch
//	     (1): inside a .sh or a .yml file it is byte-identical to a markdown ATX
//	     h1 containing the word.
//	(L7) A bare YAML key, "      matrix:", satisfies branch (2): it is
//	     byte-identical to a legitimate bare label, and the recognizer never
//	     reads what follows the colon.
//
// Both groups are the class the server cannot and should not chase: it records
// that a section is THERE and never judges what is under it. What is NOT
// tolerated is the ACCIDENTAL class — pasted prose and quoted source — which is
// the class that actually happened, twice, in this lane.
// (Round 1's comment named "- see the matrix" as tolerated; it is now REFUSED, a
// bullet POINTING at a matrix not being a matrix section. riskclass_test.go pins
// that reversal so the change is a decision rather than a side effect.)
//
// Go's regexp is RE2: linear time, no backtracking, so none of the nested
// quantifiers above can be driven into catastrophic behaviour by hostile
// evidence.
var matrixSection = regexp.MustCompile(
	`(?im)^[ \t]*(?:[-*+]|\d+[.)])?[ \t]*(?:` +
		// (1) ATX heading — '#' + whitespace is the marker, so no bound after it.
		`#{1,6}[ \t]+[^\n]*\bmatrix\b` +
		// (2) LABEL: content — "matrix" before the FIRST colon; the colon is the marker.
		// Before the word: the label must OPEN with a letter or a digit
		// (labelWordOpen), or a quoted comment line is a label. The opener is one of
		// the three permitted pre-word words, so {0,2} here keeps that budget at
		// three (see labelWordOpen, finding 265).
		// After the word: EITHER a parenthetical attached directly to it, OR up to
		// four plain words — never both, so a bracket cannot bridge words to a
		// later colon (see labelParen).
		// The marker colon must not be `:=`'s, or `matrix := make(...)` reads as a
		// section; `$` is the alternative, so a label ENDING the line still matches.
		`|(?:` + labelWordOpen + `[ \t]+(?:` + labelWord + `[ \t]+){0,2})?\bmatrix\b` +
		`(?:[ \t]*` + labelParen + `|(?:[ \t]+` + labelWord + `){0,4})[ \t]*:(?:[^=\n]|$)` +
		// (3) bare label, no colon — ALL-CAPS is the marker, so this branch alone is
		// case-sensitive, and the runs either side are UNBOUNDED (finding 266).
		`|(?-i:(?:[A-Z0-9]` + notLower + `*[ \t])?MATRIX\b` + notLower + `*)[ \t\r]*$` +
		`)`)

// HasMatrixSection reports whether evidence carries a matrix section heading.
// Exported so the recognizer can be pinned directly by a table test rather than
// only through the gate that consults it.
func HasMatrixSection(evidence string) bool { return matrixSection.MatchString(evidence) }

// ErrNoMatrix is returned by AdvanceStage when a concurrent- or
// destructive-classed task advances to 'design' with evidence carrying no matrix
// section.
//
// Task 145; grounded in task 139 (go-torrent), which was BOTH classes and burned
// rounds 2-5 entirely inside one un-enumerated matrix — winner-intent x
// loser-intent x shutdown-latch. Every post-round-1 defect (findings 221, 222,
// 223, 224) was a missed cell, and when round 5's validity seat finally walked
// the full matrix every cell checked out immediately. Nothing forced that walk at
// design time.
//
// No trigger backstops this one, unlike ErrNoLane and ErrNoPremortem: SQLite has
// no regex, so a trigger could only encode a strictly weaker mention-test — the
// Go/DB divergence 0026's comment names as a defect class. ErrIllegalTransition,
// in this same function, is the precedent for a Go-only gate.
var ErrNoMatrix = errors.New("design evidence has no state/interleaving-matrix section")
