package store

import (
	"context"
	"database/sql"
	"errors"
)

// DriftCheck is one drift-check run — the cheap post-green pass (criteria
// coverage vs the brief, scope, test fidelity) that runs before checker
// effort is spent. StageLogID is the stage head it checked; only the newest
// check at the task's CURRENT head gates the review.
type DriftCheck struct {
	Verdict    string `json:"verdict"`
	Report     string `json:"report"`
	StageLogID int64  `json:"stage_log_id"`
	CreatedAt  string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ErrNoDriftPass is returned by the round writers — RecordReview,
// RecordConsolidation, and CloseReview — while the current stage head has no
// passing drift check. The cheap pass runs before the checkers and stays
// required through the round; the tasks_completion_drift_gate trigger extends
// the same rule to task completion.
var ErrNoDriftPass = errors.New("no passing drift check at the current stage head")

// RecordDrift stores one drift-check run at the task's current stage head.
// Refused when the task is missing (ErrNotFound), closed (ErrTaskClosed) or
// not yet green (ErrNotGreen) — drift is checked on passing code. A re-run at
// the same head is allowed and supersedes: the newest verdict is what gates,
// so a mistaken fail never needs a fake TDD cycle to recover from.
func (s *Store) RecordDrift(ctx context.Context, id int64, verdict, report string) (DriftCheck, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DriftCheck{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return DriftCheck{}, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return DriftCheck{}, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO drift_checks (task_id, stage_log_id, verdict, report) VALUES (?, ?, ?, ?)`,
		id, head, verdict, report)
	if err != nil {
		return DriftCheck{}, err
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return DriftCheck{}, err
	}
	dc := DriftCheck{Verdict: verdict, Report: report, StageLogID: head}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM drift_checks WHERE id = ?`, rowID).Scan(&dc.CreatedAt); err != nil {
		return DriftCheck{}, err
	}
	return dc, tx.Commit()
}

// driftPassAt reports whether the newest drift check at the given head is a
// pass — the exact condition the review_reports_need_drift_pass trigger
// enforces; RecordReview asks first for a friendly refusal.
func driftPassAt(ctx context.Context, tx *sql.Tx, id, head int64) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT verdict FROM drift_checks
		                 WHERE task_id = ? AND stage_log_id = ?
		                 ORDER BY id DESC LIMIT 1), '') = 'pass'`, id, head).Scan(&ok)
	return ok, err
}

// DriftPassCurrent reports whether the task's current stage head has a
// passing drift check — the dashboard's view of the same gate.
func (s *Store) DriftPassCurrent(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT verdict FROM drift_checks
		                 WHERE task_id = ?1
		                   AND stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = ?1), 0)
		                 ORDER BY id DESC LIMIT 1), '') = 'pass'`, id).Scan(&ok)
	return ok, err
}

// DriftLog returns a task's drift checks in the order they ran.
func (s *Store) DriftLog(ctx context.Context, id int64) ([]DriftCheck, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT verdict, report, stage_log_id, created_at FROM drift_checks WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	checks := []DriftCheck{}
	for rows.Next() {
		var c DriftCheck
		if err := rows.Scan(&c.Verdict, &c.Report, &c.StageLogID, &c.CreatedAt); err != nil {
			return nil, err
		}
		checks = append(checks, c)
	}
	return checks, rows.Err()
}
