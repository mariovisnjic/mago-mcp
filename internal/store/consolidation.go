package store

import (
	"context"
	"database/sql"
	"errors"
)

// ReviewConsolidation is the consolidator's record for one review round: the
// synthesis of the round's checker reports after the FP screen, and the
// decision it proposes. Its freshness is double-keyed: StageLogID is the
// stage head it consolidated at, and ReportsHead is the watermark of the
// report pile it read — MAX(review_reports.id) for the round at that head,
// computed by the server. Only a consolidation at the task's CURRENT head
// whose watermark still equals the pile unlocks the close; a stage move OR a
// later report voids it, a re-run at the same head supersedes.
type ReviewConsolidation struct {
	Round       int    `json:"round"`
	Proposal    string `json:"proposal"`
	Report      string `json:"report"`
	StageLogID  int64  `json:"stage_log_id"`
	ReportsHead int64  `json:"reports_head"`
	CreatedAt   string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ErrNoConsolidation is returned by CloseReview while the current round has
// no operative consolidation — none at the current stage head, or the newest
// one was superseded by a report that landed after it. The consolidator seat
// has the last word before the decision.
var ErrNoConsolidation = errors.New("no consolidation over the round's current reports")

// RecordConsolidation stores the consolidator's proposal for the current
// round. Refused when the task is missing (ErrNotFound), closed
// (ErrTaskClosed), not yet green (ErrNotGreen), while required checker
// reports are missing at the current head (ErrReviewIncomplete; the missing
// roster is returned) — the consolidator reads the reports, so they must all
// exist first — or while the current head has no passing drift check
// (ErrNoDriftPass; the drift gate stays required through the seat). A re-run
// at the same head supersedes: the newest proposal is
// what the close carries.
func (s *Store) RecordConsolidation(ctx context.Context, id int64, proposal, report string) (rc ReviewConsolidation, missing []string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return ReviewConsolidation{}, nil, err
	}
	round, err := currentRound(ctx, tx, id)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}

	if missing, err = missingCheckers(ctx, tx, id, round, head); err != nil {
		return ReviewConsolidation{}, nil, err
	}
	if len(missing) > 0 {
		return ReviewConsolidation{}, missing, ErrReviewIncomplete
	}

	// The drift gate extends to the seat (task 18): the newest drift verdict
	// at this head must be a pass — a fail re-recorded after the reports
	// blocks the synthesis until a re-run clears it. The
	// review_consolidations_need_drift_pass trigger backstops this.
	passed, err := driftPassAt(ctx, tx, id, head)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}
	if !passed {
		return ReviewConsolidation{}, nil, ErrNoDriftPass
	}

	// The watermark: the pile the consolidator is signing off on. Computed
	// here, in the same transaction — the trigger refuses any other value.
	reportsHead, err := reportsHeadAt(ctx, tx, id, round, head)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head) VALUES (?, ?, ?, ?, ?, ?)`,
		id, round, proposal, report, head, reportsHead)
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return ReviewConsolidation{}, nil, err
	}
	rc = ReviewConsolidation{Round: round, Proposal: proposal, Report: report, StageLogID: head, ReportsHead: reportsHead}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM review_consolidations WHERE id = ?`, rowID).Scan(&rc.CreatedAt); err != nil {
		return ReviewConsolidation{}, nil, err
	}
	return rc, nil, tx.Commit()
}

// reportsHeadAt returns MAX(review_reports.id) for the round at the given
// stage head (0 if none) — the watermark a consolidation signs and the value
// it is later compared against.
func reportsHeadAt(ctx context.Context, tx *sql.Tx, id int64, round int, head int64) (int64, error) {
	var reportsHead int64
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM review_reports WHERE task_id = ? AND round = ? AND stage_log_id = ?`,
		id, round, head).Scan(&reportsHead)
	return reportsHead, err
}

// ReportsHeadAt is the out-of-transaction sibling of reportsHeadAt: the same
// watermark, for a reader outside a writer transaction (task_read, to say
// whether a recorded consolidation still speaks for the round's report pile).
// It opens a read-only transaction and CALLS the expression above rather than
// restating it, the way RequiredRosterCurrent calls requiredRoster — so this
// joins the single-source ledger the 0009/0013/0019 migration comments keep
// rather than adding another copy to it. A second copy of a freshness
// expression is what those comments warn silently splits the gate.
func (s *Store) ReportsHeadAt(ctx context.Context, id int64, round int, head int64) (int64, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	return reportsHeadAt(ctx, tx, id, round, head)
}

// consolidationAt returns the newest consolidation proposal for the round at
// the given head, or ErrNoConsolidation when there is none — or when its
// watermark trails the round's current report pile (a report landed after
// the synthesis, superseding it). The exact condition the
// review_decisions_need_consolidation trigger enforces; CloseReview asks
// first for a friendly refusal.
func consolidationAt(ctx context.Context, tx *sql.Tx, id int64, round int, head int64) (string, error) {
	var proposal string
	var watermark int64
	err := tx.QueryRowContext(ctx,
		`SELECT proposal, reports_head FROM review_consolidations
		 WHERE task_id = ? AND round = ? AND stage_log_id = ?
		 ORDER BY id DESC LIMIT 1`, id, round, head).Scan(&proposal, &watermark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoConsolidation
	}
	if err != nil {
		return "", err
	}
	reportsHead, err := reportsHeadAt(ctx, tx, id, round, head)
	if err != nil {
		return "", err
	}
	if watermark != reportsHead {
		return "", ErrNoConsolidation
	}
	return proposal, nil
}

// ConsolidationLog returns a task's consolidations in the order they were
// recorded — task_read's audit trail for the seat, and the read surface the
// consolidator's caller uses alongside the review reports.
func (s *Store) ConsolidationLog(ctx context.Context, id int64) ([]ReviewConsolidation, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT round, proposal, report, stage_log_id, reports_head, created_at FROM review_consolidations WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cons := []ReviewConsolidation{}
	for rows.Next() {
		var c ReviewConsolidation
		if err := rows.Scan(&c.Round, &c.Proposal, &c.Report, &c.StageLogID, &c.ReportsHead, &c.CreatedAt); err != nil {
			return nil, err
		}
		cons = append(cons, c)
	}
	return cons, rows.Err()
}

// ConsolidationStates returns the consolidations without their report text —
// the dashboard's read: it renders only round/proposal/freshness, so the
// heaviest column stays out of the per-poll query.
func (s *Store) ConsolidationStates(ctx context.Context, id int64) ([]ReviewConsolidation, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT round, proposal, stage_log_id, reports_head, created_at FROM review_consolidations WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cons := []ReviewConsolidation{}
	for rows.Next() {
		var c ReviewConsolidation
		if err := rows.Scan(&c.Round, &c.Proposal, &c.StageLogID, &c.ReportsHead, &c.CreatedAt); err != nil {
			return nil, err
		}
		cons = append(cons, c)
	}
	return cons, rows.Err()
}
