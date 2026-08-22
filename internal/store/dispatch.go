package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Dispatch is one dispatch record — a build subagent the lead spawned. Under
// the resume model it carries an opaque agent handle so a lead that lost its
// context can wake it again, plus enough identity (task, label, when) to know
// which agent it is. Handle and EndedAt are pointers because both are nullable:
// Handle is nil when the lead opened without a resumable token, EndedAt is nil
// while the dispatch is still running.
type Dispatch struct {
	ID        int64   `json:"id"`
	TaskID    int64   `json:"task_id"`
	Label     string  `json:"label"`
	Handle    *string `json:"handle"`
	StartedAt string  `json:"started_at"`
	EndedAt   *string `json:"ended_at"`

	// Tokens and DurationMS are the seat's cost, reported at the close (task 147).
	// Pointers, and NOT omitempty, both deliberately: a pointer is the only way to
	// tell tokens=0 (a real zero — the seat ran and cost nothing) from "not
	// reported" (nobody measured), and dispatch_list's totals treat those two
	// differently — it SUMS the first and COUNTS the second. No omitempty makes an
	// unreported value serialize as an explicit "tokens": null, the shape Handle
	// and EndedAt already have, so an absence is visible rather than inferred from
	// a missing key.
	//
	// Only CloseDispatch writes them, so an OPEN row is nil on both by
	// construction. ActiveDispatches leaves them nil too — it selects three
	// columns for the dashboard chip and never reads a cost (see its comment).
	Tokens     *int64 `json:"tokens"`
	DurationMS *int64 `json:"duration_ms"`
}

// Dispatch states, derived from (ended_at, handle) — the vocabulary
// ListDispatches filters on and the dashboard renders:
//   - running: ended_at IS NULL — the agent is still working (an 'agent
//     running' chip).
//   - parked: closed but a handle was kept (ended_at IS NOT NULL AND handle IS
//     NOT NULL) — a resumable warm agent.
//   - all: every row, whatever its state (a closed handle-less "forgotten" row
//     is neither running nor parked, so it appears only under all).
const (
	DispatchRunning = "running"
	DispatchParked  = "parked"
	DispatchAll     = "all"
)

// DispatchFilter selects which dispatches ListDispatches returns: TaskID scopes
// to one task (0 means every task), State is one of the constants above ("" is
// treated as all).
type DispatchFilter struct {
	TaskID int64
	State  string
}

// maxOpenDispatches bounds a task's simultaneously-open dispatches. It sits far
// above the ~8-10 a real task ever spawns (investigate, tdd-red, green, the
// four review seats, the consolidator), so it never trips legitimate parallel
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
// The handle is the opaque, harness-agnostic resume token: "" stores NULL (a
// lead that cannot resume), anything else is inserted verbatim (never parsed).
// The tool caps its byte length; the store only records it.
func (s *Store) OpenDispatch(ctx context.Context, taskID int64, label, handle string) (int64, error) {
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
		`INSERT INTO dispatches (task_id, label, handle) VALUES (?, ?, NULLIF(?, ''))`, taskID, label, handle)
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
//
// tokens and durationMS are the seat's cost as the harness reported it on the
// completion wake-up. Both are nil-able for the absent-vs-zero distinction: nil
// means NOT REPORTED and must stay NULL in the column, while a non-nil 0 is a
// genuine zero. The close is the ONLY writer — an open row can never carry a
// cost — and it stays once-only: the ended_at IS NULL guard means a second call
// is ErrNotFound and cannot amend a value.
//
// A nil binds SQL NULL, so an unreported cost stays distinguishable from a
// reported zero. Plain assignment rather than COALESCE: nothing else writes these
// columns, so a row reaching this UPDATE is NULL on both and there is no prior
// value to preserve — a COALESCE here would only be able to protect a value that
// cannot exist. The non-negative screen lives in the tool (dispatch_close) with
// the CHECK in 0027 as the backstop; the store records what it is handed.
func (s *Store) CloseDispatch(ctx context.Context, id int64, tokens, durationMS *int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE dispatches SET ended_at = datetime('now'), tokens = ?, duration_ms = ?
		 WHERE id = ? AND ended_at IS NULL`, tokens, durationMS, id)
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
//
// It deliberately selects THREE columns, not the row: its one caller is the
// dashboard, which renders a chip from the label and hashes (id, label) into the
// ETag. So the returned Dispatch is partially populated by design — TaskID,
// Handle, EndedAt, Tokens and DurationMS are all left zero — and the cost columns
// join that list rather than changing it. A running row has no cost to read
// anyway: only CloseDispatch writes one.
func (s *Store) ActiveDispatches(ctx context.Context, taskID int64) ([]Dispatch, error) {
	return queryAll(ctx, s.db,
		`SELECT id, label, started_at FROM dispatches WHERE task_id = ? AND ended_at IS NULL ORDER BY id`,
		[]any{taskID}, scanActiveDispatch)
}

// scanActiveDispatch reads one row (id, label, started_at order) into a
// Dispatch — ActiveDispatches' partial shape (see its own comment for why
// TaskID, Handle, EndedAt, Tokens and DurationMS stay zero).
func scanActiveDispatch(row rowScanner) (Dispatch, error) {
	var d Dispatch
	err := row.Scan(&d.ID, &d.Label, &d.StartedAt)
	return d, err
}

// ListDispatches returns a filtered set of dispatch records with their handle
// and identity, in id order (empty slice, not nil, so it serializes as [] when
// there are none). It is the post-compaction recovery read: a lead that lost
// its context reads back which agents it spawned (running) and which are still
// resumable (parked). State filters by the derived state — running (ended_at IS
// NULL), parked (closed but a handle survived), or all (every row, including a
// closed handle-less "forgotten" one that is in neither set). running and
// parked are disjoint by ended_at, so the dashboard never renders one as the
// other. TaskID == 0 spans every task (task 87 item 1's cross-task query).
func (s *Store) ListDispatches(ctx context.Context, f DispatchFilter) ([]Dispatch, error) {
	where := []string{}
	args := []any{}
	if f.TaskID != 0 {
		where = append(where, "task_id = ?")
		args = append(args, f.TaskID)
	}
	switch f.State {
	case DispatchRunning:
		where = append(where, "ended_at IS NULL")
	case DispatchParked:
		where = append(where, "ended_at IS NOT NULL AND handle IS NOT NULL")
	}
	// The column list and the Scan below are ONE order — extend both together, at
	// the same position, or every row silently reads shifted values.
	q := `SELECT id, task_id, label, handle, started_at, ended_at, tokens, duration_ms FROM dispatches`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id"

	return queryAll(ctx, s.db, q, args, scanDispatch)
}

// scanDispatch reads one row (id, task_id, label, handle, started_at,
// ended_at, tokens, duration_ms order) into a Dispatch — ListDispatches' full
// shape.
func scanDispatch(row rowScanner) (Dispatch, error) {
	var d Dispatch
	err := row.Scan(&d.ID, &d.TaskID, &d.Label, &d.Handle, &d.StartedAt, &d.EndedAt, &d.Tokens, &d.DurationMS)
	return d, err
}
