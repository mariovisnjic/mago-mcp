package store

import (
	"context"
	"database/sql"
	"errors"
)

// Dispatch is one open dispatch record — a build subagent the lead spawned and
// has not yet closed. It carries only what the dashboard's 'agent running' chip
// needs (the label) plus the id (the close key, and the ETag input).
type Dispatch struct {
	ID        int64  `json:"id"`
	Label     string `json:"label"`
	StartedAt string `json:"started_at"`
}

// maxOpenDispatches bounds a task's simultaneously-open dispatches. It sits far
// above the ~7-9 a real task ever spawns (investigate, tdd-red, green, the
// three review seats, the consolidator), so it never trips legitimate parallel
// work — it is a runaway backstop: without it a buggy open-without-close loop
// would grow the dashboard chips and the ETag hash input unboundedly on every
// poll. Each open row's chip/ETag line is already bounded by the tool's label
// cap; this bounds their count.
const maxOpenDispatches = 64

// ErrTooManyDispatches is returned by OpenDispatch when a task already has
// maxOpenDispatches open — close finished ones with CloseDispatch first.
var ErrTooManyDispatches = errors.New("too many open dispatches for the task")

// OpenDispatch records a running build subagent for a task and returns the new
// dispatch id, all in one transaction. It refuses a missing task (ErrNotFound)
// and a closed task (ErrTaskClosed — completed OR abandoned): a dispatch tracks
// in-flight work, and a closed task has none. Many may be open at once (the
// review seats run in parallel), so there is no single-open guard.
func (s *Store) OpenDispatch(ctx context.Context, taskID int64, label string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if status == "completed" || status == "abandoned" {
		return 0, ErrTaskClosed
	}

	var open int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dispatches WHERE task_id = ? AND ended_at IS NULL`, taskID).Scan(&open); err != nil {
		return 0, err
	}
	if open >= maxOpenDispatches {
		return 0, ErrTooManyDispatches
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO dispatches (task_id, label) VALUES (?, ?)`, taskID, label)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// CloseDispatch stamps a dispatch's ended_at so it drops off the active set (and
// the dashboard chip clears). Returns ErrNotFound if no OPEN dispatch has that
// id — already closed or never existed. There is no status guard: a late
// wake-up must be able to close a dangling row even after the task itself
// closed.
func (s *Store) CloseDispatch(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE dispatches SET ended_at = datetime('now') WHERE id = ? AND ended_at IS NULL`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ActiveDispatches returns a task's still-open dispatches in id order (empty
// slice, not nil, so it serializes as [] not null when there are none). Many
// may be open at once — one per running build subagent.
func (s *Store) ActiveDispatches(ctx context.Context, taskID int64) ([]Dispatch, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, label, started_at FROM dispatches WHERE task_id = ? AND ended_at IS NULL ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	dispatches := []Dispatch{}
	for rows.Next() {
		var d Dispatch
		if err := rows.Scan(&d.ID, &d.Label, &d.StartedAt); err != nil {
			return nil, err
		}
		dispatches = append(dispatches, d)
	}
	return dispatches, rows.Err()
}
