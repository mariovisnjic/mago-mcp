package store

import (
	"context"
	"database/sql"
)

// TaskAnchors is ONE observation of everything task_read's envelope anchors on:
// the stage head, the roster that head requires, whether a ship stands at it, the
// round in progress, every report's and decision's shape, the operative round's
// report pile, and how many findings are still open.
//
// Why one struct and one transaction: the read path made ~13 independent
// snapshots — only two of its reads were explicit transactions, and WAL gives
// every bare Query its own view — and TWO of them fed the same reply from
// different observations of review_decisions: `round` (COUNT + 1) from one and the
// review_decisions section from another. A concurrent review_close landing between
// them yields a reply that says round 3 beside three decision rows, from which a
// reader applying the documented derivation computes 4. That is not a
// mask-versus-envelope disagreement a caller can reason around; it is the envelope
// contradicting the payload it ships with, in exactly the field that exists so a
// reader can VERIFY the server's verdict instead of trusting it. Several sessions
// share ~/.mago-mcp/store.db, and the findings section adds one more snapshot to
// the same handler.
type TaskAnchors struct {
	Head           int64
	Roster         []string
	Shipped        bool
	Round          int
	OperativeRound int
	Reports        []ReviewReportManifest
	Decisions      []ReviewDecisionManifest
	Pile           int64
	OpenFindings   int
	// Meta is the task's ACTIVE round metadata (task 148): the newest non-empty
	// termination_rule and round_commit across its closes. Read HERE, in the same
	// transaction as Round and the decision rows it is derived from, for the reason
	// this struct exists — a separate read could hand back a rule from a close the
	// same reply's decision section does not contain.
	Meta ActiveRoundMeta
	// The verbatim halves, filled only when the caller asks for bodies. They are
	// the SAME two queries as Reports/Decisions above with the bodies included, so
	// reading them separately — which is what task_read did — is one more
	// observation of review_decisions than the `round` above was derived from, and
	// that is precisely the pair that could contradict each other.
	VerbatimReports   []ReviewReport
	VerbatimDecisions []ReviewDecision
}

// ReadAnchors returns every anchor above from a single read transaction, plus —
// when bodies is true — the verbatim report and decision rows, so a read that
// returns those sections makes ONE observation of review_decisions rather than
// two. bodies is a flag rather than a second function because the second function
// is exactly what the skew was: two entry points, two snapshots, one reply.
//
// Each anchor is computed by CALLING the in-transaction helper the gates themselves
// use — stageHead, requiredRoster, shipCurrent, currentRound, reviewLogManifest,
// reportsHeadAt, openFindingCount, reviewLog — never by restating its expression
// here. That is the RequiredRosterCurrent / ReportsHeadAt pattern: this joins the
// single-source ledger the 0009/0013/0019 migration comments keep rather than
// adding another copy to it, which is also why the exported readers the dashboard
// holds keep their signatures untouched — they simply stop being what task_read
// calls.
//
// operativeRoundOf is the read path's operative-round rule, passed IN rather than
// reimplemented: the report pile is keyed on the round the read path's mask will
// use, so the pile has to be read in THIS transaction, and there is exactly one
// definition of that round — in the layer that owns the masks
// (tools.operativeRound).
func (s *Store) ReadAnchors(ctx context.Context, id int64, bodies bool,
	operativeRoundOf func(reports []ReviewReportManifest, head int64, inProgress int) int) (TaskAnchors, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TaskAnchors{}, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	var a TaskAnchors
	if a.Head, err = stageHead(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	if a.Roster, err = requiredRoster(ctx, tx, id, a.Head); err != nil {
		return TaskAnchors{}, err
	}
	if a.Shipped, err = shipCurrent(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	if a.Round, err = currentRound(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	if a.Reports, a.Decisions, err = reviewLogManifest(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	a.OperativeRound = operativeRoundOf(a.Reports, a.Head, a.Round)
	if a.Pile, err = reportsHeadAt(ctx, tx, id, a.OperativeRound, a.Head); err != nil {
		return TaskAnchors{}, err
	}
	if a.OpenFindings, err = openFindingCount(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	if a.Meta, err = activeRoundMeta(ctx, tx, id); err != nil {
		return TaskAnchors{}, err
	}
	// Last, and only when asked: the bodies are the expensive half, and a caller
	// that wants sizes (or neither review section) must not pay for them.
	if bodies {
		if a.VerbatimReports, a.VerbatimDecisions, err = reviewLog(ctx, tx, id); err != nil {
			return TaskAnchors{}, err
		}
	}
	return a, nil
}
