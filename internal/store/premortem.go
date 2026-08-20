package store

import (
	"context"
	"database/sql"
	"errors"
)

// Premortem is one pre-mortem: an adversarial pass over the PROPOSED fix, made
// as a text sketch after a review_close(revise) and before the loop-back to
// 'red' that implements it. Sketch is the fix as pseudocode and Report is the
// attack on it — two columns, because the sketch is the artifact whose absence
// let task 139's round-3 and round-4 regressions each cost a full review round,
// and merged into one body it is unenforceable.
//
// StageLogID is the head it was written at, and it is the whole gate: a
// pre-mortem unlocks the green→red advance only while that head is still the
// task's current one, so it can never satisfy a later revise than its own.
// Verdict is recorded and never consulted by any gate — a 'fail' is the useful
// outcome (it is what the author changes before writing code), so gating on it
// would invert the point.
type Premortem struct {
	Round      int    `json:"round"`
	Verdict    string `json:"verdict"`
	Sketch     string `json:"sketch"`
	Report     string `json:"report"`
	StageLogID int64  `json:"stage_log_id"`
	CreatedAt  string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ErrNoPendingRevise is returned by RecordPremortem when there is no revise
// standing at the current head — a pre-mortem is a BETWEEN-rounds record, so
// inside an ordinary open round there is no proposed fix to attack yet. The
// mirror of ErrNoPremortem below: one predicate, both directions.
var ErrNoPendingRevise = errors.New("no revise decision pending at the current stage head")

// ErrNoPremortem is returned by AdvanceStage when a green→red loop-back would
// implement a fix the review just asked for without anyone having attacked the
// proposed fix first. The tasks_red_needs_premortem trigger backstops it.
var ErrNoPremortem = errors.New("pending revise has no premortem at the current stage head")

// RecordPremortem stores one pre-mortem at the task's current stage head and
// returns it. Refused when the task is missing (ErrNotFound), closed
// (ErrTaskClosed), not yet green (ErrNotGreen) or has no revise pending at the
// current head (ErrNoPendingRevise).
//
// Append-only, with no duplicate refusal: the gate is EXISTS, so a corrected
// second pre-mortem at the same head is allowed and BOTH stay on the record. As
// with every other evidence gate here, the server gates that a record exists,
// not that it is good.
func (s *Store) RecordPremortem(ctx context.Context, id int64, verdict, sketch, report string) (Premortem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Premortem{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return Premortem{}, err
	}
	// The window, read with the same expression that arms the gate in
	// AdvanceStage — so "when may I write one" and "when do I owe one" are one
	// question with one answer.
	pending, err := reviseCurrent(ctx, tx, id)
	if err != nil {
		return Premortem{}, err
	}
	if !pending {
		return Premortem{}, ErrNoPendingRevise
	}

	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return Premortem{}, err
	}
	// Provenance, derived in-transaction and never trusted from the caller (0012's
	// rule): the round this pre-mortem prepares. Nothing gates on it.
	round, err := currentRound(ctx, tx, id)
	if err != nil {
		return Premortem{}, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO premortems (task_id, round, verdict, sketch, report, stage_log_id) VALUES (?, ?, ?, ?, ?, ?)`,
		id, round, verdict, sketch, report, head)
	if err != nil {
		return Premortem{}, err
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return Premortem{}, err
	}
	p := Premortem{Round: round, Verdict: verdict, Sketch: sketch, Report: report, StageLogID: head}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM premortems WHERE id = ?`, rowID).Scan(&p.CreatedAt); err != nil {
		return Premortem{}, err
	}
	return p, tx.Commit()
}

// premortemAtHead reports whether any pre-mortem is pinned to the given head —
// the satisfying half of the gate. EXISTS rather than "the newest one", because
// no verdict is consulted: any recorded attack on the proposed fix clears it.
func premortemAtHead(ctx context.Context, tx *sql.Tx, id, head int64) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM premortems WHERE task_id = ? AND stage_log_id = ?)`, id, head).Scan(&ok)
	return ok, err
}

// PremortemLog returns a task's pre-mortems in the order they were recorded.
func (s *Store) PremortemLog(ctx context.Context, id int64) ([]Premortem, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT round, verdict, sketch, report, stage_log_id, created_at
		 FROM premortems WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []Premortem{}
	for rows.Next() {
		var p Premortem
		if err := rows.Scan(&p.Round, &p.Verdict, &p.Sketch, &p.Report, &p.StageLogID, &p.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}
