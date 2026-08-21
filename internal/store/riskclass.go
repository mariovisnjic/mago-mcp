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

// matrixSection recognizes the state/interleaving-MATRIX section heading a
// concurrent- or destructive-classed task owes at its design advance. Two
// accepted shapes, because this repo's design evidence uses both:
//
//	(1) an ATX heading whose text contains "matrix"
//	    "## State matrix" / "### winner × loser × shutdown-latch matrix"
//	(2) a label line ENDING in "matrix", optional trailing colon — the ALL-CAPS
//	    style task 139's own design evidence uses (stage_log 523 writes
//	    "ALTERNATIVES CONSIDERED:", "CLASS SWEEP:", and no '#' anywhere)
//	    "STATE MATRIX:" / "INTERLEAVING MATRIX"
//
// Case-insensitive and multiline. The ATX marker is OPTIONAL precisely because
// of (2): requiring '#' would refuse the convention this repo actually writes
// design evidence in.
//
// DELIBERATELY NOT "the word matrix appears somewhere". Task 139's round-4 stage
// evidence (stage_log 530) contains "closing the untested quadrant of the intent
// matrix" in running prose — on a task whose design carried no matrix section at
// all — so a mention-test would have passed the exact evidence this gate exists
// to refuse. The line anchors are the whole of the anti-prose property: a
// mid-sentence mention starts no line and ends none.
//
// [ \t\r]* before $ so a CRLF-pasted evidence blob still matches; \b after
// "matrix" so a longer word ("matrixes") never counts.
//
// ACCEPTED LIMIT, stated rather than hidden: a deliberately-typed bullet such as
// "- see the matrix" satisfies shape (2). Not closed, because the server checks
// that the section is THERE and never what is under it — any recognizer is
// defeatable by someone willing to type a fake heading. The gate's value is that
// it fires BEFORE the code exists, exactly as the pre-mortem gate's does.
var matrixSection = regexp.MustCompile(
	`(?im)^[ \t]*(?:#{1,6}[ \t]*.*\bmatrix\b|.*\bmatrix\b[ \t]*:?[ \t\r]*$)`)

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
