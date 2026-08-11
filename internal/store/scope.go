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
	Class      string   `json:"class"`
	Roster     []string `json:"roster"`
	Why        string   `json:"why"`
	Declared   string   `json:"declared"`
	NameStatus string   `json:"name_status"`
	StageLogID int64    `json:"stage_log_id"`
	CreatedAt  string   `json:"created_at"`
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

// DeriveScope turns verbatim `git diff --numstat` output — plus an optional
// companion `git diff --name-status --no-renames` declaration ("" means none)
// — into a risk class and the checker roster that class requires:
//
//	docs-only — every path is docs: {coverage}; there is no code surface, and
//	            what remains to judge is the text against the ask.
//	small     — code, but ≤ smallMaxFiles files and ≤ smallMaxLines changed
//	            lines: {security, validity}; the drift check (step 10) already
//	            screened criteria coverage for a diff this size.
//	leaf      — code, additions-only: every name_status entry is A, no
//	            binaries, ≤ leafMaxFiles files and ≤ leafMaxLines added
//	            lines: {validity, coverage}.
//	full      — everything else, binary files included (their size is
//	            unknowable from numstat, so the conservative class wins):
//	            all three checkers.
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
// The derivation is pure and deterministic — same declaration, same roster.
func DeriveScope(numstat, nameStatus string) (class string, roster []string, why string, err error) {
	files, lines, added := 0, 0, 0
	binaries := 0
	allDocs := true
	// Per-path facts for the name_status cross-check: removed counts for the
	// "an A file removed nothing" rule (binaries are skipped — their counts
	// are unknowable, and the binary class outranks leaf anyway).
	removedByPath := map[string]int{}
	binaryByPath := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(numstat), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			return "", nil, "", fmt.Errorf("%w: %q is not an added\\tremoved\\tpath line", ErrBadNumstat, line)
		}
		// Git's rename syntax ("old => new", "dir/{old => new}/file") is not
		// a path, and classifying it would let the old prefix speak for the
		// new file (the round-1 finding). Declare with --no-renames instead,
		// which lists a rename as a plain delete + add.
		if strings.Contains(parts[2], " => ") {
			return "", nil, "", fmt.Errorf("%w: %q is a rename line — re-run as 'git diff --numstat --no-renames'", ErrBadNumstat, line)
		}
		// A path declared twice is a garbled paste (a double-paste, a
		// concatenation of two runs) — refuse, never classify: the maps
		// collapse last-wins, and a last line that removes nothing would
		// defeat the "an A file removed nothing" cross-check below.
		if _, dup := removedByPath[parts[2]]; dup || binaryByPath[parts[2]] {
			return "", nil, "", fmt.Errorf("%w: %q declared twice — re-paste a single 'git diff --numstat --no-renames' run", ErrBadNumstat, parts[2])
		}
		files++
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
			return "", nil, "", fmt.Errorf("%w: %q has non-numeric counts", ErrBadNumstat, line)
		}
		lines += a + removed
		added += a
		removedByPath[parts[2]] = removed
	}
	if files == 0 {
		return "", nil, "", fmt.Errorf("%w: no files declared", ErrBadNumstat)
	}

	declared, allAdds, err := crossCheckNameStatus(nameStatus, removedByPath, binaryByPath)
	if err != nil {
		return "", nil, "", err
	}

	switch {
	case allDocs && binaries == 0:
		return "docs-only", []string{"coverage"},
			fmt.Sprintf("all %d path(s) are docs — no code surface; coverage judges the text against the brief", files), nil
	case binaries > 0:
		return "full", append([]string{}, ValidCheckers...),
			fmt.Sprintf("%d binary file(s) in the diff — size unknowable from numstat, conservative full roster", binaries), nil
	case files <= smallMaxFiles && lines <= smallMaxLines:
		return "small", []string{"security", "validity"},
			fmt.Sprintf("%d file(s), %d changed line(s) — coverage was already screened by the drift check; security never drops for code", files, lines), nil
	case declared && allAdds && files <= leafMaxFiles && added <= leafMaxLines:
		return "leaf", []string{"validity", "coverage"},
			fmt.Sprintf("%d added file(s), %d added line(s), additions-only — leaf roster: no existing file touched, validity judges the new code, coverage matches it to the brief", files, added), nil
	default:
		return "full", append([]string{}, ValidCheckers...),
			fmt.Sprintf("%d file(s), %d changed line(s) — full roster", files, lines), nil
	}
}

// crossCheckNameStatus parses an optional `git diff --name-status
// --no-renames` declaration and verifies it describes the same diff as the
// numstat it accompanies: the same path set in both directions, and no A
// (added) path with removed lines in the numstat. It reports whether a
// declaration was made at all and, if so, whether every entry is an addition
// — the leaf class's proof. "" means no declaration: (false, false, nil),
// and the numstat-only classes stand untouched.
func crossCheckNameStatus(nameStatus string, removedByPath map[string]int, binaryByPath map[string]bool) (declared, allAdds bool, err error) {
	nameStatus = strings.TrimSpace(nameStatus)
	if nameStatus == "" {
		return false, false, nil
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
			return false, false, fmt.Errorf("%w: %q is a rename/copy line — re-run as 'git diff --name-status --no-renames'", ErrBadNameStatus, line)
		}
		if (status != "A" && status != "M" && status != "D") || len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return false, false, fmt.Errorf("%w: %q is not a status\\tpath line with status A, M or D", ErrBadNameStatus, line)
		}
		// The same last-wins collapse as the numstat map — a duplicate path
		// is the same garbled paste, refused the same way.
		if _, dup := statusByPath[parts[1]]; dup {
			return false, false, fmt.Errorf("%w: %q declared twice — re-paste a single 'git diff --name-status --no-renames' run", ErrBadNameStatus, parts[1])
		}
		statusByPath[parts[1]] = status
		if status != "A" {
			allAdds = false
		}
	}
	if len(statusByPath) == 0 {
		return false, false, fmt.Errorf("%w: no files declared", ErrBadNameStatus)
	}

	// Both declarations must describe the same diff — path-set equality in
	// both directions, and an A (added) file cannot have removed lines.
	for p, status := range statusByPath {
		if _, ok := removedByPath[p]; !ok && !binaryByPath[p] {
			return false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the name_status but not the numstat", ErrBadNameStatus, p)
		}
		if status == "A" && !binaryByPath[p] && removedByPath[p] != 0 {
			return false, false, fmt.Errorf("%w: the declarations must describe the same diff — added file %q has removed lines in the numstat", ErrBadNameStatus, p)
		}
	}
	for p := range removedByPath {
		if _, ok := statusByPath[p]; !ok {
			return false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the numstat but not the name_status", ErrBadNameStatus, p)
		}
	}
	for p := range binaryByPath {
		if _, ok := statusByPath[p]; !ok {
			return false, false, fmt.Errorf("%w: the declarations must describe the same diff — %q is in the numstat but not the name_status", ErrBadNameStatus, p)
		}
	}
	return true, allAdds, nil
}

// RecordScope derives the roster from the declared numstat — plus the
// optional name_status companion ("" means none) — and records all of it at
// the task's current stage head. Refused when the task is missing
// (ErrNotFound), closed (ErrTaskClosed), not yet green (ErrNotGreen) or a
// declaration doesn't parse (ErrBadNumstat, ErrBadNameStatus). A
// re-declaration at the same head supersedes — the newest one is what gates,
// like the drift check.
func (s *Store) RecordScope(ctx context.Context, id int64, numstat, nameStatus string) (ReviewScope, error) {
	class, roster, why, err := DeriveScope(numstat, nameStatus)
	if err != nil {
		return ReviewScope{}, err
	}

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

	res, err := tx.ExecContext(ctx,
		`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared, name_status) VALUES (?, ?, ?, ?, ?, ?)`,
		id, head, class, why, numstat, nameStatus)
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

	sc := ReviewScope{Class: class, Roster: roster, Why: why, Declared: numstat, NameStatus: nameStatus, StageLogID: head}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM review_scopes WHERE id = ?`, scopeID).Scan(&sc.CreatedAt); err != nil {
		return ReviewScope{}, err
	}
	return sc, tx.Commit()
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

// ScopeLog returns a task's scope declarations in the order they were made.
func (s *Store) ScopeLog(ctx context.Context, id int64) ([]ReviewScope, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.class, s.why, s.declared, s.name_status, s.stage_log_id, s.created_at
		FROM review_scopes s WHERE s.task_id = ? ORDER BY s.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	scopes := []ReviewScope{}
	ids := []int64{}
	for rows.Next() {
		var sc ReviewScope
		var scopeID int64
		if err := rows.Scan(&scopeID, &sc.Class, &sc.Why, &sc.Declared, &sc.NameStatus, &sc.StageLogID, &sc.CreatedAt); err != nil {
			return nil, err
		}
		scopes = append(scopes, sc)
		ids = append(ids, scopeID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i, scopeID := range ids {
		roster, err := s.scopeRoster(ctx, scopeID)
		if err != nil {
			return nil, err
		}
		scopes[i].Roster = roster
	}
	return scopes, nil
}
