package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// VerifyRun is one verify run — the observation the author performed on the
// task's current code before shipping. Tier is how the artifact was exercised
// (delivery > slice > static > na); Residual names what was NOT observed
// (human QA, prod-auth flows, visual sign-off). StageLogID is the stage head it
// ran at; only the NEWEST run at the task's CURRENT head gates the ship and
// completion, so a stage move makes an old run stale and a re-run supersedes.
type VerifyRun struct {
	Tier       string `json:"tier"`
	Evidence   string `json:"evidence"`
	Residual   string `json:"residual"`
	Verdict    string `json:"verdict"`
	StageLogID int64  `json:"stage_log_id"`
	CreatedAt  string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ValidTiers is the set of legal verify tiers, mirroring the CHECK constraint
// in migrations/0019_verify.sql. 'inspection' is deliberately absent — the gate
// exists to require an observation OVER inspection, so it is not a tier.
var ValidTiers = []string{"delivery", "slice", "static", "na"}

// IsValidTier reports whether s is a legal verify tier.
func IsValidTier(s string) bool { return slices.Contains(ValidTiers, s) }

// ErrNoVerifyPass is returned by CloseReview on a 'ship' decision, and
// pre-checked by task_update at completion, while the current stage head has no
// passing verify run. The review_decisions_need_verify and
// tasks_completion_verify_gate triggers backstop the same rule.
var ErrNoVerifyPass = errors.New("no passing verify run at the current stage head")

// RecordVerify stores one verify run at the task's current stage head. Refused
// when the task is missing (ErrNotFound), closed (ErrTaskClosed) or not yet
// green (ErrNotGreen) — a verify run observes passing code. A re-run at the
// same head supersedes: the newest verdict is what gates, so a mistaken fail
// never needs a fake TDD cycle to recover from (the drift check's property).
func (s *Store) RecordVerify(ctx context.Context, id int64, tier, evidence, residual, verdict string) (VerifyRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VerifyRun{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return VerifyRun{}, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return VerifyRun{}, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO verify_runs (task_id, stage_log_id, tier, evidence, residual, verdict) VALUES (?, ?, ?, ?, ?, ?)`,
		id, head, tier, evidence, residual, verdict)
	if err != nil {
		return VerifyRun{}, err
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return VerifyRun{}, err
	}
	vr := VerifyRun{Tier: tier, Evidence: evidence, Residual: residual, Verdict: verdict, StageLogID: head}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM verify_runs WHERE id = ?`, rowID).Scan(&vr.CreatedAt); err != nil {
		return VerifyRun{}, err
	}
	return vr, tx.Commit()
}

// verifyPassAt reports whether the newest verify run at the given head is a
// pass — the exact condition the review_decisions_need_verify trigger enforces;
// CloseReview asks first for a friendly refusal.
func verifyPassAt(ctx context.Context, tx *sql.Tx, id, head int64) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT verdict FROM verify_runs
		                 WHERE task_id = ? AND stage_log_id = ?
		                 ORDER BY id DESC LIMIT 1), '') = 'pass'`, id, head).Scan(&ok)
	return ok, err
}

// VerifyPassCurrent reports whether the task's current stage head has a passing
// verify run — the completion pre-check's and the dashboard's view of the same
// gate the tasks_completion_verify_gate trigger enforces.
func (s *Store) VerifyPassCurrent(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT verdict FROM verify_runs
		                 WHERE task_id = ?1
		                   AND stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = ?1), 0)
		                 ORDER BY id DESC LIMIT 1), '') = 'pass'`, id).Scan(&ok)
	return ok, err
}

// VerifyLog returns a task's verify runs in the order they ran.
func (s *Store) VerifyLog(ctx context.Context, id int64) ([]VerifyRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tier, evidence, residual, verdict, stage_log_id, created_at FROM verify_runs WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	runs := []VerifyRun{}
	for rows.Next() {
		var v VerifyRun
		if err := rows.Scan(&v.Tier, &v.Evidence, &v.Residual, &v.Verdict, &v.StageLogID, &v.CreatedAt); err != nil {
			return nil, err
		}
		runs = append(runs, v)
	}
	return runs, rows.Err()
}
