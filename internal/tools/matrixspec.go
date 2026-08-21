package tools

// matrixRecognizerSpec is the ONE spelling of the matrix-recognizer's
// accepted shapes — task 155 (context diet), AC2. Every site that used to
// hand-write its own (a)/(b)/(c) enumeration now draws from this constant
// instead, the way store.DefaultTerminationRule is substituted in exactly one
// place (internal/store/review.go) and tools.greenCloseProtocol is referenced
// at two call sites (internal/tools/green_next.go:19 and
// internal/tools/task_update.go:109): restated in a jsonschema tag or a tool
// description it would drift from the text actually returned, which is
// exactly what findings 254/255/265/266 in riskclass_test.go are the history
// of happening to the recognizer's regex vs its hand-copied prose.
//
// Full spelling of the shapes and their edge cases lives in
// internal/store/riskclass.go (the regex itself) and docs/rationale.md (the
// incident history that motivated each edge case); this constant is the
// short, caller-facing summary substituted verbatim at every full-substitution
// site (task_create's description, task_advance's description, and the
// no-matrix refusal), so the description a caller reads up front and the
// refusal it gets on failure can never independently drift.
const matrixRecognizerSpec = `a state/interleaving-matrix section in the evidence, opened by a heading LINE in one of three shapes: ` +
	`(a) a markdown heading containing "matrix" ("## State matrix" — the space after the #s is required); (b) a "LABEL: content" line with "matrix" ` +
	`before the first colon ("STATE MATRIX: winner × loser × latch"); or (c) a bare ALL-CAPS label ending the line ` +
	`("INTERLEAVING MATRIX"). A leading -/*/1. list marker is fine (a unicode bullet is not); (a)/(b) are ` +
	`case-insensitive, (c) is not. Ordinary prose does not count — a label must OPEN with a letter/digit and ":=" ` +
	`is not a label colon. Only (b) bounds nearby words (three before, four after "matrix"); (a)/(c) carry no ` +
	`length limit. The server checks only that such a line exists — enumerating the cells is yours.`
