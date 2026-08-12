package store

import (
	"context"
	"database/sql"
	"slices"
)

// MutationRun is one recorded mutation run: a deliberate edit to the code (the
// MUTANT, named by a stable label), the round it was observed in, where and what
// the edit was, the verdict a test suite returned for it, and the verbatim
// evidence of that verdict. It is a recorded OBSERVATION about test strength — the
// verify-run posture (an observed verdict, mago runs nothing) with the round as a
// first-class comparison axis rather than a head-pin.
//
// Like Finding it carries no Freshness embed: no gate consults a mutation run
// (migrations/0023_mutation_runs.sql says why), so there is no head at which it
// stops being consulted, and a uniformly-absent flag would be noise. Round is the
// axis the regression groups on; nothing is superseded except by a newer row in
// the same (round, mutant), which the reads pick by MAX(id).
//
// No field carries omitempty, and there are no nullable columns — so the
// MutationRunManifest projection is the same shape minus the evidence body plus its
// byte count, which is the equality the manifest-parity test pins.
type MutationRun struct {
	ID        int64  `json:"id"`
	TaskID    int64  `json:"task_id"`
	Round     int    `json:"round"`
	Mutant    string `json:"mutant"`
	Location  string `json:"location"`
	Edit      string `json:"edit"`
	Verdict   string `json:"verdict"`
	Evidence  string `json:"evidence"`
	CreatedAt string `json:"created_at"`
}

// ValidMutationVerdicts is the set of legal mutation verdicts, mirroring the CHECK
// constraint in migrations/0023_mutation_runs.sql the way ValidTiers mirrors
// verify's. The three easy to conflate are all present on purpose: `equivalent` is
// a survivor PROVEN equivalent (retired by proof, a categorically stronger
// disposition than a deferred survivor), `timed-out` is a hung run whose verdict is
// undetermined and is NOT a survivor, and `not-run` is a mutant identified but
// never executed.
var ValidMutationVerdicts = []string{"caught", "survived", "equivalent", "timed-out", "not-run"}

// IsValidMutationVerdict reports whether s is a legal mutation verdict.
func IsValidMutationVerdict(s string) bool { return slices.Contains(ValidMutationVerdicts, s) }

// mutationRunColumns is the verbatim SELECT list, kept in one place so the column
// order always matches scanMutationRun below.
const mutationRunColumns = `id, task_id, round, mutant, location, edit, verdict, evidence, created_at`

// mutationRunsOrder is the deterministic order every mutation-run read returns rows
// in: grouped by the mutant label, oldest round first within a mutant, id breaking
// a same-round tie. Stated ONCE and shared by the section reader, its manifest twin
// and the regression source read, so a single mutation to it cannot leave one
// reader ordered and another not — task 84's two-site lesson. id alone is unique,
// so the order is total, which is what makes mutation_regression's `limit` mean the
// same thing across calls. Named in that tool's description.
const mutationRunsOrder = ` ORDER BY mutant, round, id`

// scanMutationRun reads one row (in mutationRunColumns order) into a MutationRun.
func scanMutationRun(row interface{ Scan(...any) error }) (MutationRun, error) {
	var m MutationRun
	err := row.Scan(&m.ID, &m.TaskID, &m.Round, &m.Mutant, &m.Location, &m.Edit, &m.Verdict, &m.Evidence, &m.CreatedAt)
	return m, err
}

// mutationSectionWhere bounds a task_read section read: one task, optionally only
// its CURRENT (latest) round — the operative view. The two-parameter form of the
// current-round clause passes task_id twice rather than a numbered placeholder, so
// a positional LIMIT can be appended after it without mixing binding styles.
func mutationSectionWhere(taskID int64, currentRoundOnly bool) (string, []any) {
	if currentRoundOnly {
		return ` WHERE task_id = ? AND round = (SELECT COALESCE(MAX(round), 0) FROM mutation_runs WHERE task_id = ?)`,
			[]any{taskID, taskID}
	}
	return ` WHERE task_id = ?`, []any{taskID}
}

// mutationLimitClause is the row cap, appended after the order so the rows dropped
// are the tail of the stated order rather than an arbitrary sample. A non-positive
// limit emits nothing — but the section always passes maxReadMutationRuns, so the
// unbounded form is not reachable from task_read.
func mutationLimitClause(limit int) (string, []any) {
	if limit <= 0 {
		return "", nil
	}
	return ` LIMIT ?`, []any{limit}
}

// countMutationRuns is how many rows the section WHERE matches, ignoring the limit
// — the `total` half of the section's two numbers, so the cap can declare itself
// instead of hiding rows.
func countMutationRuns(ctx context.Context, tx *sql.Tx, where string, args []any) (int, error) {
	var total int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mutation_runs`+where, args...).Scan(&total)
	return total, err
}

// RecordMutationRun stores one mutation run and returns the full row, in one
// transaction. It refuses a missing task (ErrNotFound) and, deliberately, has NO
// task-status guard: it follows RecordFinding/CloseDispatch rather than the review
// writers' reviewOpenTask, because a mutation sweep is often reconstructed AFTER a
// task shipped and must be filed against the closed task. The round > 0 and verdict
// CHECKs are the store-side backstop; the tool validates both first for a friendly
// refusal.
func (s *Store) RecordMutationRun(ctx context.Context, taskID int64, round int, mutant, location, edit, verdict, evidence string) (MutationRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MutationRun{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// The FK would refuse an unknown task anyway; asking first turns a raw
	// constraint error into the repo's one not-found envelope.
	var exists bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM tasks WHERE id = ?)`, taskID).Scan(&exists); err != nil {
		return MutationRun{}, err
	}
	if !exists {
		return MutationRun{}, ErrNotFound
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO mutation_runs (task_id, round, mutant, location, edit, verdict, evidence)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		taskID, round, mutant, location, edit, verdict, evidence)
	if err != nil {
		return MutationRun{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return MutationRun{}, err
	}
	// Read the row back inside the transaction, so the row the caller is told it
	// wrote is the row it wrote (the created_at default in particular).
	m, err := scanMutationRun(tx.QueryRowContext(ctx,
		`SELECT `+mutationRunColumns+` FROM mutation_runs WHERE id = ?`, id))
	if err != nil {
		return MutationRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return MutationRun{}, err
	}
	return m, nil
}

// ListMutationRuns returns a task's mutation runs in mutationRunsOrder, plus the
// TOTAL matching count (before the limit) so the section's cap can declare itself.
// currentRoundOnly narrows to the task's LATEST round — the operative view
// task_read shows at detail=operative; false returns every round. Both reads share
// ONE read snapshot, so the total and the rows are one observation.
func (s *Store) ListMutationRuns(ctx context.Context, taskID int64, currentRoundOnly bool, limit int) ([]MutationRun, int, error) {
	// ReadOnly keeps this DEFERRED under the DSN's _txlock=immediate, so a read
	// never takes the write lock — the eight-read-sites convention (see
	// ListFindings). No writer belongs in here.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	where, args := mutationSectionWhere(taskID, currentRoundOnly)
	total, err := countMutationRuns(ctx, tx, where, args)
	if err != nil {
		return nil, 0, err
	}

	lim, limArgs := mutationLimitClause(limit)
	rows, err := tx.QueryContext(ctx,
		`SELECT `+mutationRunColumns+` FROM mutation_runs`+where+mutationRunsOrder+lim,
		append(args, limArgs...)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	runs := []MutationRun{} // non-nil so it serializes as [] not null when empty
	for rows.Next() {
		m, err := scanMutationRun(rows)
		if err != nil {
			return nil, 0, err
		}
		runs = append(runs, m)
	}
	return runs, total, rows.Err()
}

// MutationRegressionRuns returns the NEWEST run per (round, mutant) for a task, in
// mutationRunsOrder — the rows mutation_regression groups by mutant to compute the
// verdict-change diff. A re-run in the same round supersedes by MAX(id), mirroring
// verify's re-run-supersedes, so the diff never reads a verdict a later run
// corrected. There is no UNIQUE(task_id, round, mutant), which is exactly why this
// dedupe is a query rather than a constraint.
func (s *Store) MutationRegressionRuns(ctx context.Context, taskID int64) ([]MutationRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mutationRunColumns+` FROM mutation_runs
		 WHERE task_id = ?
		   AND id = (SELECT MAX(id) FROM mutation_runs sub
		             WHERE sub.task_id = mutation_runs.task_id
		               AND sub.round = mutation_runs.round
		               AND sub.mutant = mutation_runs.mutant)`+mutationRunsOrder, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	runs := []MutationRun{}
	for rows.Next() {
		m, err := scanMutationRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, m)
	}
	return runs, rows.Err()
}
