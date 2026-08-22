package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// ReviewScope is one recorded diff-shape declaration and the checker roster
// derived from it. Declared is the verbatim `git diff --numstat` text the
// closing step pasted — the audit trail behind the derivation — and
// NameStatus is the optional companion `git diff --name-status` text ("" when
// none was declared) that can prove an additions-only diff. StageLogID is
// the stage head it was declared at: only the newest declaration at the
// task's CURRENT head scales the roster; a stage move makes it stale and the
// round falls back to the full roster.
type ReviewScope struct {
	Class  string   `json:"class"`
	Roster []string `json:"roster"`
	Why    string   `json:"why"`
	// OptionalRoster is the round's OPTIONAL tier (task 146): size-roster seats
	// that passed the previous round with this round's delta inside the file set
	// they cleared. Only the DEMAND is lifted — running one is always allowed,
	// its report records and voids a stale consolidation like any other — and
	// review_scope_checkers keeps storing the required set alone, so every gate
	// reads one table (0030's header states the invariant).
	OptionalRoster []string `json:"optional_roster,omitempty"`
	// ForcedFull mirrors the stored review_scopes.forced_full column verbatim
	// (task 165): whether the caller passed ScopeOptions{ForceFullRoster: true}
	// for this declaration — the escape hatch's audit trail, previously written
	// but unreachable through any Go read.
	ForcedFull bool `json:"forced_full"`
	// RiskClass rides the RecordScope reply ONLY (RosterWhy's rule): the task's
	// class, read in the same transaction, so the tool can advise a
	// concurrent/destructive lead that force_full_roster exists. Never
	// serialized — it is a tasks column, not a scope-row fact.
	RiskClass string `json:"-"`
	// RosterWhy is the per-seat reason behind the roster — "coverage: failed
	// round 1", the size clause for a size-derived seat — so a lead can tell a
	// correct roster from a coincidentally-correct one (criterion 12). It rides
	// the RecordScope reply only; ScopeLog leaves it nil (omitempty drops the
	// key) because it is derived at the write, not a stored column.
	RosterWhy map[string]string `json:"roster_why,omitempty"`
	// TerminationRule and PriorRoundCommit are the round's inherited CONTEXT
	// (task 148), and they ride the RecordScope reply ONLY — exactly like
	// RosterWhy above and for the same reason: both are resolved at the write
	// from the task's CLOSES, not stored on this row, so ScopeLog and
	// ScopeLogManifest leave them empty and omitempty drops the keys (which is
	// what keeps the verbatim/manifest key parity untouched).
	//
	// TerminationRule is already RESOLVED — the recorded rule, or the default —
	// because every reader wants the floor in force, not the raw column.
	// PriorRoundCommit is "" when no close ever recorded one — which no longer
	// means silence, only a different message (finding 257) — and
	// PriorRoundCommitRound (0 when none) names the round whose close recorded it.
	// That round is carried rather than inferred because the sticky read can reach
	// back PAST the previous close, so "the current round minus one" is wrong on
	// exactly the path the field exists to serve (finding 258).
	TerminationRule string `json:"termination_rule,omitempty"`
	// TerminationRuleRecorded says whether a review_close actually wrote
	// TerminationRule, as opposed to it being the substituted default
	// (RoundMeta.EffectiveRuleWithSource) — the fact terminationRuleForWire
	// needs to pick the pointer-vs-full-echo branch, since content equality
	// against DefaultTerminationRule misclassifies a caller who explicitly
	// records that exact text (task 156 round 2). Rides the RecordScope reply
	// ONLY, like RiskClass above and for the same reason: it is derived at the
	// write from the task's closes, not a stored column, so ScopeLog and
	// ScopeLogManifest never carry it.
	TerminationRuleRecorded bool   `json:"-"`
	PriorRoundCommit        string `json:"prior_round_commit,omitempty"`
	PriorRoundCommitRound   int    `json:"prior_round_commit_round,omitempty"`
	Declared                string `json:"declared"`
	NameStatus              string `json:"name_status"`
	// Delta / DeltaNameStatus are the verbatim round-delta declarations (the
	// diff since the previous round), "" when none; Round is the round this
	// scope was declared for (currentRound at the write). Round 1 has no
	// previous round, so the cumulative IS the delta and these columns are
	// stored verbatim for audit but ignored by the classification.
	Delta           string `json:"delta"`
	DeltaNameStatus string `json:"delta_name_status"`
	Round           int    `json:"round"`
	StageLogID      int64  `json:"stage_log_id"`
	CreatedAt       string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ErrBadNumstat is returned by RecordScope when the declared text does not
// parse as `git diff --numstat` output.
var ErrBadNumstat = errors.New("numstat did not parse")

// ErrBadNameStatus is returned by RecordScope when the optional name_status
// declaration does not parse as `git diff --name-status --no-renames` output
// or does not describe the same diff as the numstat.
var ErrBadNameStatus = errors.New("name_status did not parse")

// ErrBadDeltaNumstat and ErrBadDeltaNameStatus are the DELTA-declaration twins
// of ErrBadNumstat / ErrBadNameStatus: a round-delta paste that does not parse
// is tagged distinctly so the tool can point the caller at the right
// declaration (the delta, not the cumulative).
var ErrBadDeltaNumstat = errors.New("delta numstat did not parse")

var ErrBadDeltaNameStatus = errors.New("delta name_status did not parse")

// The small-diff thresholds: at most this many files and changed lines
// (insertions + deletions) for a code diff to drop the coverage seat. The
// derived roster is RECORDED per round, so changing these later never
// rewrites what an old round required.
const (
	smallMaxFiles = 3
	smallMaxLines = 50
)

// The leaf thresholds: at most this many files and added lines for a proven
// additions-only code diff to drop the security seat. Same recording rule as
// the small thresholds: the roster is stored per round, never recomputed.
const (
	leafMaxFiles = 3
	leafMaxLines = 200
)

// isDocsPath reports whether a changed path carries no executable surface.
// It keys on the FILE itself — markdown, plain text, LICENSE — and NEVER on
// the directory holding it: code under a docs/ tree (generators, tooling) is
// still code, and a directory rule would let it silently shed the security
// and validity seats (the round-1 finding on this very feature). A docs
// suffix only counts when the stem carries no further extension: exploit.go.md
// is disguised code, not docs (the round-2 finding); the cost is over-review
// of names like CHANGELOG.v2.md. When in doubt the answer is "not docs" —
// the fail-safe direction is more review.
func isDocsPath(p string) bool {
	if path.Base(p) == "LICENSE" {
		return true
	}
	for _, suffix := range []string{".md", ".txt"} {
		if strings.HasSuffix(p, suffix) && path.Ext(strings.TrimSuffix(p, suffix)) == "" {
			return true
		}
	}
	return false
}

// classifyDiff turns verbatim `git diff --numstat` output — plus an optional
// companion `git diff --name-status --no-renames` declaration ("" means none)
// — into a risk class and the checker roster that class requires:
//
//	docs-only — every path is docs: {coverage}; there is no code surface, and
//	            what remains to judge is the text against the ask.
//	small     — code, but ≤ smallMaxFiles files and ≤ smallMaxLines changed
//	            lines: {security, validity, refuter}; the drift check (step 10)
//	            already screened criteria coverage for a diff this size.
//	leaf      — code, additions-only: every name_status entry is A, no
//	            binaries, ≤ leafMaxFiles files and ≤ leafMaxLines added
//	            lines: {validity, coverage, refuter}.
//	full      — everything else, binary files included (their size is
//	            unknowable from numstat, so the conservative class wins):
//	            all four checkers.
//
// The refuter — the purely adversarial seat ("this code has a bug; find it")
// — joins every roster containing a code seat (security or validity): small,
// leaf and full. A docs-only round has no code to refute, so it stays
// coverage-only.
//
// It also returns the SET of every path the numstat declared — deriveScope
// uses it to prove a round delta is a subset of the cumulative before trusting
// the delta to narrow the roster — plus the name-status facts the optional
// tier proves against: whether a name-status was declared and cross-checked
// at all, and whether any of its lines is an A. Both come out of the one
// crossCheckNameStatus pass this function already runs, so the tier can never
// disagree with the leaf class about what the declaration said.
//
// Security is never dropped when code changes — with one deliberate
// exception, the leaf class. Additions-only removes the edited-existing-code
// surface, not every surface: convention-loaded new files still change
// behavior with no M line — a glob-embedded migration (this repo's
// go:embed migrations/*.sql auto-executes any new .sql) or an init-bearing
// Go file runs on arrival. That residual is deliberately carried by the
// retained seats — validity (the charter owner of migrations and new-code
// correctness) and coverage (every added line judged against the brief) —
// plus the drift gate and the 3-file/200-line leaf caps bounding what a pile
// of new code can carry. The proof is the cross-checked name_status
// declaration, never an inference from the numstat alone — with one known
// residual: a name_status mistakenly taken against a different ref can
// misread an append-only modification as A, and path-set equality catches
// most such mistakes, not that one. Both declarations are stored verbatim
// for audit.
//
// The classification is pure and deterministic — same declaration, same roster.
func classifyDiff(numstat, nameStatus string) (class string, roster []string, why string, paths map[string]bool, binaries int, declared, anyAdds bool, err error) {
	files, lines, added := 0, 0, 0
	allDocs := true
	// Per-path facts for the name_status cross-check: removed counts for the
	// "an A file removed nothing" rule (binaries are skipped — their counts
	// are unknowable, and the binary class outranks leaf anyway).
	removedByPath := map[string]int{}
	binaryByPath := map[string]bool{}
	paths = map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(numstat), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			return "", nil, "", nil, 0, false, false, fmt.Errorf("%w: %q is not an added\\tremoved\\tpath line", ErrBadNumstat, line)
		}
		// Git's rename syntax ("old => new", "dir/{old => new}/file") is not
		// a path, and classifying it would let the old prefix speak for the
		// new file (the round-1 finding). Declare with --no-renames instead,
		// which lists a rename as a plain delete + add.
		if strings.Contains(parts[2], " => ") {
			return "", nil, "", nil, 0, false, false, fmt.Errorf("%w: %q is a rename line — re-run as 'git diff --numstat --no-renames'", ErrBadNumstat, line)
		}
		// A path declared twice is a garbled paste (a double-paste, a
		// concatenation of two runs) — refuse, never classify: the maps
		// collapse last-wins, and a last line that removes nothing would
		// defeat the "an A file removed nothing" cross-check below.
		if _, dup := removedByPath[parts[2]]; dup || binaryByPath[parts[2]] {
			return "", nil, "", nil, 0, false, false, fmt.Errorf("%w: %q declared twice — re-paste a single 'git diff --numstat --no-renames' run", ErrBadNumstat, parts[2])
		}
		files++
		paths[parts[2]] = true
		if !isDocsPath(parts[2]) {
			allDocs = false
		}
		if parts[0] == "-" || parts[1] == "-" {
			binaries++ // git's marker for binary files
			binaryByPath[parts[2]] = true
			continue
		}
		a, err1 := strconv.Atoi(parts[0])
		removed, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || a < 0 || removed < 0 {
			return "", nil, "", nil, 0, false, false, fmt.Errorf("%w: %q has non-numeric counts", ErrBadNumstat, line)
		}
		lines += a + removed
		added += a
		removedByPath[parts[2]] = removed
	}
	if files == 0 {
		return "", nil, "", nil, 0, false, false, fmt.Errorf("%w: no files declared", ErrBadNumstat)
	}

	declared, allAdds, anyAdds, err := crossCheckNameStatus(nameStatus, removedByPath, binaryByPath)
	if err != nil {
		return "", nil, "", nil, 0, false, false, err
	}

	switch {
	case allDocs && binaries == 0:
		return "docs-only", []string{"coverage"},
			fmt.Sprintf("all %d path(s) are docs — no code surface; coverage judges the text against the brief", files), paths, binaries, declared, anyAdds, nil
	case binaries > 0:
		return "full", append([]string{}, ValidCheckers...),
			fmt.Sprintf("%d binary file(s) in the diff — size unknowable from numstat, conservative full roster", binaries), paths, binaries, declared, anyAdds, nil
	case files <= smallMaxFiles && lines <= smallMaxLines:
		return "small", []string{"security", "validity", "refuter"},
			fmt.Sprintf("%d file(s), %d changed line(s) — coverage was already screened by the drift check; security never drops for code; the refuter red-teams every code diff", files, lines), paths, binaries, declared, anyAdds, nil
	case declared && allAdds && files <= leafMaxFiles && added <= leafMaxLines:
		return "leaf", []string{"validity", "coverage", "refuter"},
			fmt.Sprintf("%d added file(s), %d added line(s), additions-only — leaf roster: no existing file touched, validity judges the new code, coverage matches it to the brief; the refuter red-teams every code diff", files, added), paths, binaries, declared, anyAdds, nil
	default:
		return "full", append([]string{}, ValidCheckers...),
			fmt.Sprintf("%d file(s), %d changed line(s) — full roster", files, lines), paths, binaries, declared, anyAdds, nil
	}
}

// ScopeOptions are the caller's declarations beside the diff pastes — the
// RoundMeta precedent: a struct named at every call site rather than a fifth
// adjacent positional argument.
type ScopeOptions struct {
	// ForceFullRoster suppresses the OPTIONAL tier for this declaration: every
	// seat the size class and carry-forward derive stays required. It changes
	// the tiering only, never the size derivation — the escape hatch a
	// destructive-risk task's lead reaches for.
	ForceFullRoster bool
}

// optionalInputs is the round-history evidence the optional tier derives from,
// computed by RecordScope inside its transaction (like the carry-forward set)
// and passed into the pure worker. The zero value means "no evidence": no seat
// goes optional, which is the fail-safe and what deriveScope's non-DB callers get.
type optionalInputs struct {
	// prevPassSeats holds the seats with an operative round-(N-1) PASS — the
	// carriedSeats query with the opposite verdict, pinned to the same prior
	// decision head.
	prevPassSeats map[string]bool
	// prevPaths is the cleared surface: the path set of the previous round's
	// operative scope declaration. nil means no prior declaration (the round ran
	// the undeclared fallback), under which nothing is provably cleared.
	prevPaths map[string]bool
	// prevClass is that same declaration's STORED class column — what the prior
	// round actually demanded, which for a delta-narrowed round is deliberately
	// narrower than what its cumulative text would re-classify. "" whenever
	// prevPaths is nil.
	prevClass string
	// force mirrors ScopeOptions.ForceFullRoster.
	force bool
}

// deriveScope is the pure classifier the review round's roster derives from —
// see classifyDiff's doc comment for the class/roster rules it composes. It
// additionally returns the optional tier and the per-seat roster reasons for
// the RecordScope reply. Pure and DB-free — the round, the carry-forward set
// and the optional evidence are computed by RecordScope and passed in.
//
// It takes the verbatim CUMULATIVE declaration (numstat + optional
// name_status, the whole lane against base) and — for round >= 2 — the round
// DELTA (the diff since the previous round's commit), the round number, and
// the seats that failed the previous round:
//
//   - round < 2, or no delta → classify the cumulative, exactly as before
//     (criterion 3: round 1 is unchanged).
//   - round >= 2 with a valid delta whose paths are a subset of the cumulative
//     → classify the DELTA (the round's actual change), not the ever-growing
//     cumulative.
//   - round >= 2 with a delta touching a path OUTSIDE the cumulative (a wrong
//     base, or a revert to base-identical) → unverifiable, so WIDEN to the full
//     roster; never trust it to narrow.
//   - a delta that does not parse → ErrBadDeltaNumstat / ErrBadDeltaNameStatus.
//
// The carry-forward seats (every checker that failed the previous round) are
// then unioned onto whatever the scoped diff classified. Every branch only ever
// widens or holds the roster, never narrows it below the scoped diff's class —
// a narrowing bug silently skips a checker seat, the worst failure this
// codebase can have.
func deriveScope(cumNumstat, cumNameStatus, deltaNumstat, deltaNameStatus string, round int, carrySeats []string, opt optionalInputs) (class string, roster, optionalRoster []string, why string, rosterWhy map[string]string, err error) {
	// The cumulative always classifies — it is the always-present declaration,
	// and a parse failure here is the same ErrBadNumstat / ErrBadNameStatus as
	// before, surfaced before any delta work.
	cumClass, cumRoster, cumWhy, cumPaths, _, _, _, err := classifyDiff(cumNumstat, cumNameStatus)
	if err != nil {
		return "", nil, nil, "", nil, err
	}

	// Pick the diff the roster derives from — the fail-safe table. Only ever
	// narrows on a delta proven to be a subset of the cumulative; every other
	// branch holds or widens. The optional tier keys on the same proof: only a
	// TRUSTED delta (parsed, subset) carries its paths forward, so the
	// delta-mismatch fail-safe suppresses optionality along with the narrowing.
	sizeClass, sizeRoster, sizeWhy := cumClass, cumRoster, cumWhy
	var delta deltaFacts
	if round >= 2 && strings.TrimSpace(deltaNumstat) != "" {
		dClass, dRoster, dWhy, dPaths, dBinaries, dDeclared, dAnyAdds, derr := classifyDiff(deltaNumstat, deltaNameStatus)
		if derr != nil {
			return "", nil, nil, "", nil, deltaErr(derr)
		}
		if subsetPaths(dPaths, cumPaths) {
			sizeClass, sizeRoster, sizeWhy = dClass, dRoster, dWhy
			delta = deltaFacts{
				class: dClass, paths: dPaths, binaries: dBinaries,
				declared: dDeclared, anyAdds: dAnyAdds, trusted: true,
			}
		} else {
			sizeClass = "full"
			sizeRoster = append([]string{}, ValidCheckers...)
			sizeWhy = "the round delta touches path(s) outside the cumulative diff — unverifiable base; full roster (fail-safe)"
		}
	}

	optionalSet := optionalSeats(sizeRoster, delta, carrySeats, opt)
	roster, optionalRoster, rosterWhy, why = composeRoster(sizeRoster, sizeWhy, carrySeats, optionalSet, round)
	return sizeClass, roster, optionalRoster, why, rosterWhy, nil
}

// deltaFacts is everything the optional tier proves against about the round
// delta, collected from the ONE classifyDiff pass deriveScope runs on it. The
// zero value means "no trusted delta", under which no seat goes optional.
type deltaFacts struct {
	class    string
	paths    map[string]bool
	binaries int
	declared bool // a name-status was declared and cross-checked
	anyAdds  bool // some declared line is an A
	trusted  bool // parsed, and paths proven a subset of the cumulative
}

// optionalSeats applies the eligibility rules (task 146) and returns the
// size-roster seats whose DEMAND is lifted this round. Every rule is a proof
// requirement, and any missing proof fails toward required — the same direction
// every other branch in this file falls:
//
//   - the delta must be TRUSTED (declared, parsed, subset of the cumulative);
//   - the caller must not have forced the full roster;
//   - a previous-round declaration must exist (prevPaths nil means the round
//     ran the undeclared fallback — nothing is provably cleared);
//   - the delta must carry no binary (its size is unknowable from numstat, so
//     nothing about it is provably within any surface);
//   - the delta's paths must all lie inside the cleared set;
//   - the delta's NAME-STATUS must be declared, with no A line: the numstat
//     alone cannot tell an A from an M, and an A inside the cleared path set
//     is content no prior pass ever read — a file deleted one round and
//     re-added rewritten the next sits at a "cleared" path with none of its
//     lines cleared;
//   - the delta's CLASS must demand no seat the previous round's class did
//     not: a class-escalating delta (small prior, full delta) is not the diff
//     the prior passes cleared, however contained its paths, and the required
//     roster must never shrink as the delta grows;
//   - the seat itself must hold an operative previous-round PASS and must not
//     be carried forward as failed (the carry always wins).
//
// The never-empty floor: when every size seat would go optional and nothing is
// carried, the last ValidCheckers-ordered size seat stays required — the
// refuter on a code class, coverage on docs-only — because a zero-seat round
// would consolidate over an empty pile and close over nothing, the extreme form
// of the narrowing this file names as its worst failure.
func optionalSeats(sizeRoster []string, delta deltaFacts, carrySeats []string, opt optionalInputs) map[string]bool {
	if !delta.trusted || opt.force || opt.prevPaths == nil || delta.binaries > 0 || !subsetPaths(delta.paths, opt.prevPaths) {
		return nil
	}
	// The name-status proofs. No declaration means no proof of "no new files";
	// an A line is the counter-proof itself.
	if !delta.declared || delta.anyAdds {
		return nil
	}
	// The class comparison: the delta's canonical seat set must be a subset of
	// the prior class's. An empty mapping on EITHER side suppresses — the
	// unrecognized-class default is unreachable under the 0015 CHECK, and
	// fail-safe is what an unreachable branch owes.
	dSeats, pSeats := classRoster(delta.class), classRoster(opt.prevClass)
	if len(dSeats) == 0 || len(pSeats) == 0 || !seatSubset(dSeats, pSeats) {
		return nil
	}
	carried := map[string]bool{}
	for _, c := range carrySeats {
		carried[c] = true
	}
	optional := map[string]bool{}
	for _, c := range sizeRoster {
		if opt.prevPassSeats[c] && !carried[c] {
			optional[c] = true
		}
	}
	if len(optional) == len(sizeRoster) && len(carrySeats) == 0 {
		floor := ""
		for _, c := range ValidCheckers {
			if optional[c] {
				floor = c
			}
		}
		delete(optional, floor)
	}
	return optional
}

// composeRoster splits the size-derived seats into the required roster (unioned
// with the carry-forward, which only ever WIDENS) and the optional tier, orders
// both by ValidCheckers, and composes the human `why` (the size clause first,
// so the existing substring contract holds, then a per-seat clause for each
// carried and each optional seat) alongside the structured per-seat RosterWhy.
func composeRoster(sizeRoster []string, sizeWhy string, carrySeats []string, optionalSet map[string]bool, round int) (roster, optionalRoster []string, rosterWhy map[string]string, why string) {
	member := map[string]bool{}
	for _, c := range sizeRoster {
		member[c] = true
	}
	carried := map[string]bool{}
	for _, c := range carrySeats {
		carried[c] = true
		member[c] = true
	}

	rosterWhy = map[string]string{}
	roster = []string{}
	optionalRoster = []string{}
	whyParts := []string{sizeWhy}
	prev := round - 1
	for _, c := range ValidCheckers {
		if !member[c] {
			continue
		}
		switch {
		case carried[c]:
			roster = append(roster, c)
			reason := fmt.Sprintf("%s: failed round %d", c, prev)
			rosterWhy[c] = reason
			whyParts = append(whyParts, reason)
		case optionalSet[c]:
			optionalRoster = append(optionalRoster, c)
			reason := fmt.Sprintf("%s: passed round %d; delta within cleared surface", c, prev)
			rosterWhy[c] = reason
			whyParts = append(whyParts, reason)
		default:
			roster = append(roster, c)
			rosterWhy[c] = sizeWhy
		}
	}
	return roster, optionalRoster, rosterWhy, strings.Join(whyParts, "; ")
}

// subsetPaths reports whether every path in sub also appears in super.
func subsetPaths(sub, super map[string]bool) bool {
	for p := range sub {
		if !super[p] {
			return false
		}
	}
	return true
}

// classRoster is the canonical seat set a size class demands — the same
// mapping classifyDiff's switch emits, stated once as data so the optional
// tier's class comparison can never drift from the classifier. The default is
// EMPTY, not full: an unrecognized class (unreachable under the 0015 CHECK)
// must suppress the tier, and full would instead let it match a full prior.
func classRoster(class string) []string {
	switch class {
	case "docs-only":
		return []string{"coverage"}
	case "small":
		return []string{"security", "validity", "refuter"}
	case "leaf":
		return []string{"validity", "coverage", "refuter"}
	case "full":
		return append([]string{}, ValidCheckers...)
	default:
		return []string{}
	}
}

// seatSubset reports whether every seat in sub also appears in super — the
// paths twin above, over seat names.
func seatSubset(sub, super []string) bool {
	member := map[string]bool{}
	for _, c := range super {
		member[c] = true
	}
	for _, c := range sub {
		if !member[c] {
			return false
		}
	}
	return true
}

// deltaErr re-tags a delta declaration's parse failure as the DELTA-tagged
// sentinel, so the tool's refusal points at the round-delta paste rather than
// the cumulative. It wraps with %v (not %w) for the inner error so the result
// is the Delta variant only, never also the base sentinel.
func deltaErr(err error) error {
	switch {
	case errors.Is(err, ErrBadNumstat):
		return fmt.Errorf("%w: %v", ErrBadDeltaNumstat, err)
	case errors.Is(err, ErrBadNameStatus):
		return fmt.Errorf("%w: %v", ErrBadDeltaNameStatus, err)
	default:
		return err
	}
}

// crossCheckNameStatus parses an optional `git diff --name-status
// --no-renames` declaration and verifies it describes the same diff as the
// numstat it accompanies: the same path set in both directions, and no A
// (added) path with removed lines in the numstat. It reports whether a
// declaration was made at all and, if so, whether every entry is an addition
// (the leaf class's proof) and whether ANY entry is one (the optional tier's
// counter-proof: an A line is content no prior pass read, however small its
// counts, so the tier reads it in THIS pass rather than growing a sibling
// parser that could disagree). "" means no declaration:
// (false, false, false, nil), and the numstat-only classes stand untouched.
func crossCheckNameStatus(nameStatus string, removedByPath map[string]int, binaryByPath map[string]bool) (declared, allAdds, anyAdds bool, err error) {
	nameStatus = strings.TrimSpace(nameStatus)
	if nameStatus == "" {
		return false, false, false, nil
	}

	statusByPath := map[string]string{}
	allAdds = true
	for _, line := range strings.Split(nameStatus, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		status := parts[0]
		// R### (rename) and C### (copy) statuses mean the declaration was
		// made without --no-renames — the same refusal, and for the same
		// reason, as the numstat's " => " lines.
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			return false, false, false, fmt.Errorf("%w: %q is a rename/copy line — re-run as 'git diff --name-status --no-renames'", ErrBadNameStatus, line)
		}
		if (status != "A" && status != "M" && status != "D") || len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return false, false, false, fmt.Errorf("%w: %q is not a status\\tpath line with status A, M or D", ErrBadNameStatus, line)
		}
		// The same last-wins collapse as the numstat map — a duplicate path
		// is the same garbled paste, refused the same way.
		if _, dup := statusByPath[parts[1]]; dup {
			return false, false, false, fmt.Errorf("%w: %q declared twice — re-paste a single 'git diff --name-status --no-renames' run", ErrBadNameStatus, parts[1])
		}
		statusByPath[parts[1]] = status
		if status == "A" {
			anyAdds = true
		} else {
			allAdds = false
		}
	}
	if len(statusByPath) == 0 {
		return false, false, false, fmt.Errorf("%w: no files declared", ErrBadNameStatus)
	}

	// Both declarations must describe the same diff — path-set equality in
	// both directions, and an A (added) file cannot have removed lines.
	for p, status := range statusByPath {
		if _, ok := removedByPath[p]; !ok && !binaryByPath[p] {
			return false, false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the name_status but not the numstat", ErrBadNameStatus, p)
		}
		if status == "A" && !binaryByPath[p] && removedByPath[p] != 0 {
			return false, false, false, fmt.Errorf("%w: the declarations must describe the same diff — added file %q has removed lines in the numstat", ErrBadNameStatus, p)
		}
	}
	for p := range removedByPath {
		if _, ok := statusByPath[p]; !ok {
			return false, false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the numstat but not the name_status", ErrBadNameStatus, p)
		}
	}
	for p := range binaryByPath {
		if _, ok := statusByPath[p]; !ok {
			return false, false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the numstat but not the name_status", ErrBadNameStatus, p)
		}
	}
	return true, allAdds, anyAdds, nil
}

// seatsWithVerdict returns the distinct checkers that returned the given
// verdict in the given (previous) round, pinned to that round's decision head.
// With 'fail' it is the carry-forward set — the seats a revise round must
// re-hear regardless of how small its delta is (criterion 11), which only ever
// WIDENS the roster. With 'pass' it is the optional tier's evidence (task 146),
// which only ever lifts a DEMAND under the proofs optionalSeats requires. One
// parameterised query rather than two hand-written twins, per decisionCurrent's
// precedent: a second copy is how a predicate silently splits. The verdicts
// operative when round `p` closed are the ones at the prior decision's
// stage_log_id; currentRound = closed decisions + 1, so for round >= 2 the
// prior decision row always exists and the subquery is never null in a
// reachable state.
func seatsWithVerdict(ctx context.Context, tx *sql.Tx, id int64, prevRound int, verdict string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT checker FROM review_reports
		WHERE task_id = ? AND round = ? AND verdict = ?
		  AND stage_log_id = (SELECT stage_log_id FROM review_decisions
		                      WHERE task_id = ? AND round = ? ORDER BY id DESC LIMIT 1)`,
		id, prevRound, verdict, id, prevRound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	member := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		member[c] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	seats := []string{}
	for _, c := range ValidCheckers {
		if member[c] {
			seats = append(seats, c)
		}
	}
	return seats, nil
}

// prevClearedPaths returns the PREV-ROUND EVIDENCE the optional tier proves
// deltas against: the path set of the previous round's operative scope
// declaration — the newest review_scopes row for that round at the head its
// decision closed at, the same pinning seatsWithVerdict uses — and that row's
// STORED class column. The round column matters: a revise close writes no
// stage_log row, so the current round's re-declaration shares the head, and
// head alone would let this round's own paste speak for the previous panel's.
//
// The class is the COLUMN, never re-derived from the stored cumulative text: a
// delta-narrowed prior round stored the narrow class deliberately, and
// re-classifying its cumulative would call that round "full" and wave a
// class-escalating delta through the very comparison the class exists to feed.
//
// (nil, "") without error when no such declaration exists (the round ran the
// undeclared fallback — nothing is provably cleared) or when the stored paths
// do not parse (unreachable for a row this store validated at its own write);
// the WHOLE tuple nils together, so a parse failure can never pair an absent
// path set with a live class.
func prevClearedPaths(ctx context.Context, tx *sql.Tx, id int64, prevRound int) (map[string]bool, string, error) {
	var declared, nameStatus, class string
	err := tx.QueryRowContext(ctx, `
		SELECT declared, name_status, class FROM review_scopes
		WHERE task_id = ?1 AND round = ?2
		  AND stage_log_id = (SELECT stage_log_id FROM review_decisions
		                      WHERE task_id = ?1 AND round = ?2 ORDER BY id DESC LIMIT 1)
		ORDER BY id DESC LIMIT 1`, id, prevRound).Scan(&declared, &nameStatus, &class)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	_, _, _, paths, _, _, _, cerr := classifyDiff(declared, nameStatus)
	if cerr != nil {
		return nil, "", nil
	}
	return paths, class, nil
}

// RecordScope derives the roster from the declared numstat — plus the optional
// name_status companion ("" means none), the optional round DELTA declarations,
// and the seats that failed the previous round — and records all of it at the
// task's current stage head. The round, the carry-forward set and the optional
// tier's evidence (previous-round passes and the cleared surface, task 146) are
// computed inside the transaction (never trusted from the caller). Refused when
// the task is missing (ErrNotFound), closed (ErrTaskClosed), not yet green
// (ErrNotGreen) or a declaration doesn't parse (ErrBadNumstat, ErrBadNameStatus,
// ErrBadDeltaNumstat, ErrBadDeltaNameStatus). A re-declaration at the same head
// supersedes — the newest one is what gates, like the drift check.
//
// The returned ReviewScope also carries the round's inherited context — the
// active termination rule and the newest recorded round_commit (task 148) — read
// in the same transaction. Neither affects the derivation: they are context the
// tool layer turns into guidance.
func (s *Store) RecordScope(ctx context.Context, id int64, numstat, nameStatus, deltaNumstat, deltaNameStatus string, opts ScopeOptions) (ReviewScope, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReviewScope{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return ReviewScope{}, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return ReviewScope{}, err
	}
	round, err := currentRound(ctx, tx, id)
	if err != nil {
		return ReviewScope{}, err
	}

	// The carry-forward seats and the optional tier's evidence — only for
	// round >= 2 (round 1 has no previous round). The carry union in deriveScope
	// only ever widens the roster; the optional evidence only ever lifts a
	// demand under optionalSeats' proofs.
	var carrySeats []string
	opt := optionalInputs{force: opts.ForceFullRoster}
	if round >= 2 {
		if carrySeats, err = seatsWithVerdict(ctx, tx, id, round-1, "fail"); err != nil {
			return ReviewScope{}, err
		}
		passSeats, err := seatsWithVerdict(ctx, tx, id, round-1, "pass")
		if err != nil {
			return ReviewScope{}, err
		}
		opt.prevPassSeats = map[string]bool{}
		for _, c := range passSeats {
			opt.prevPassSeats[c] = true
		}
		if opt.prevPaths, opt.prevClass, err = prevClearedPaths(ctx, tx, id, round-1); err != nil {
			return ReviewScope{}, err
		}
	}

	class, roster, optionalRoster, why, rosterWhy, err := deriveScope(numstat, nameStatus, deltaNumstat, deltaNameStatus, round, carrySeats, opt)
	if err != nil {
		return ReviewScope{}, err
	}

	forced := 0
	if opts.ForceFullRoster {
		forced = 1
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared, name_status, delta, delta_name_status, round, optional_roster, forced_full)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, head, class, why, numstat, nameStatus, deltaNumstat, deltaNameStatus, round,
		strings.Join(optionalRoster, " "), forced)
	if err != nil {
		return ReviewScope{}, err
	}
	scopeID, err := res.LastInsertId()
	if err != nil {
		return ReviewScope{}, err
	}
	for _, c := range roster {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO review_scope_checkers (scope_id, checker) VALUES (?, ?)`, scopeID, c); err != nil {
			return ReviewScope{}, err
		}
	}

	// The round's inherited context, read in THIS transaction so the rule the
	// reply states and the round it states it for are one observation. The risk
	// class rides along for the same reason — the advisory the tool composes
	// from it must describe the task as this declaration found it.
	meta, err := activeRoundMeta(ctx, tx, id)
	if err != nil {
		return ReviewScope{}, err
	}
	var riskClass string
	if err := tx.QueryRowContext(ctx,
		`SELECT risk_class FROM tasks WHERE id = ?`, id).Scan(&riskClass); err != nil {
		return ReviewScope{}, err
	}

	effectiveRule, ruleRecorded := meta.EffectiveRuleWithSource()
	sc := ReviewScope{
		Class: class, Roster: roster, OptionalRoster: optionalRoster, Why: why, RosterWhy: rosterWhy,
		ForcedFull:              opts.ForceFullRoster,
		RiskClass:               riskClass,
		TerminationRule:         effectiveRule,
		TerminationRuleRecorded: ruleRecorded,
		PriorRoundCommit:        meta.RoundCommit, PriorRoundCommitRound: meta.RoundCommitRound,
		Declared: numstat, NameStatus: nameStatus,
		Delta: deltaNumstat, DeltaNameStatus: deltaNameStatus,
		Round: round, StageLogID: head,
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM review_scopes WHERE id = ?`, scopeID).Scan(&sc.CreatedAt); err != nil {
		return ReviewScope{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReviewScope{}, err
	}
	return sc, nil
}

// requiredRoster returns the checkers the current round must hear from at the
// given head: the newest scope declaration's roster, or — fail-safe, and for
// any head the declaration has gone stale on — the full ValidCheckers. Order
// always follows ValidCheckers. The swapped review_decisions_fresh_reports
// trigger enforces the same rule at the decision write.
func requiredRoster(ctx context.Context, tx *sql.Tx, id int64, head int64) ([]string, error) {
	var scopeID int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM review_scopes WHERE task_id = ? AND stage_log_id = ? ORDER BY id DESC LIMIT 1`,
		id, head).Scan(&scopeID)
	if errors.Is(err, sql.ErrNoRows) {
		return append([]string{}, ValidCheckers...), nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT checker FROM review_scope_checkers WHERE scope_id = ?`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	member := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		member[c] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	roster := []string{}
	for _, c := range ValidCheckers {
		if member[c] {
			roster = append(roster, c)
		}
	}
	return roster, nil
}

// RequiredRosterCurrent returns the roster the task's current head requires —
// the dashboard's view of the same derivation the review writers use.
func (s *Store) RequiredRosterCurrent(ctx context.Context, id int64) ([]string, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return requiredRoster(ctx, tx, id, head)
}

// scopeLogRow is one ScopeLog row paired with its own id — the FK the
// roster fetch below needs but ReviewScope itself does not carry.
type scopeLogRow struct {
	sc ReviewScope
	id int64
}

// scanScopeLogRow reads one row (id, class, why, optional_roster,
// forced_full, declared, name_status, delta, delta_name_status, round,
// stage_log_id, created_at order) into a scopeLogRow.
func scanScopeLogRow(row rowScanner) (scopeLogRow, error) {
	var r scopeLogRow
	var optional string
	if err := row.Scan(&r.id, &r.sc.Class, &r.sc.Why, &optional, &r.sc.ForcedFull, &r.sc.Declared, &r.sc.NameStatus,
		&r.sc.Delta, &r.sc.DeltaNameStatus, &r.sc.Round, &r.sc.StageLogID, &r.sc.CreatedAt); err != nil {
		return scopeLogRow{}, err
	}
	r.sc.OptionalRoster = strings.Fields(optional) // "" stores "none": zero fields, omitempty drops the key
	return r, nil
}

// ScopeLog returns a task's scope declarations in the order they were made.
func (s *Store) ScopeLog(ctx context.Context, id int64) ([]ReviewScope, error) {
	rows, err := queryAll(ctx, s.db, `
		SELECT s.id, s.class, s.why, s.optional_roster, s.forced_full, s.declared, s.name_status, s.delta, s.delta_name_status, s.round, s.stage_log_id, s.created_at
		FROM review_scopes s WHERE s.task_id = ? ORDER BY s.id`, []any{id}, scanScopeLogRow)
	if err != nil {
		return nil, err
	}

	scopes := make([]ReviewScope, len(rows))
	for i, r := range rows {
		scopes[i] = r.sc
		roster, err := s.scopeRoster(ctx, r.id)
		if err != nil {
			return nil, err
		}
		scopes[i].Roster = roster
	}
	return scopes, nil
}
