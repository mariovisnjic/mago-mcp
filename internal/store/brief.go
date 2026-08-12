package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// BriefAddendum is one appended piece of a task's brief. Seq is the 1-based
// append order (per task); the original brief is not an addendum — it lives
// on tasks.brief and renders before every addendum in the composed brief.
type BriefAddendum struct {
	Seq       int64  `json:"seq"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// AmendBrief appends one addendum to a task's brief and returns its seq AND the
// composed brief the append produced, all in one transaction. It refuses a
// missing task (ErrNotFound) and a closed task (ErrTaskClosed — completed OR
// abandoned): the brief is append-only while the task is open, at any stage
// (unlike drift, an amend needs no green). seq is COALESCE(MAX(seq),0)+1 for
// the task, so addenda number 1, 2, ... in append order.
//
// The composed brief is rendered from INSIDE this transaction, before the
// commit, so "append this and tell me what the brief now says" is one question
// answered atomically. Previously the caller composed the brief in a SEPARATE
// store call after the commit; a failure in that second read was
// indistinguishable from a failed append, so a retry doubled the addendum
// (seq N+1, no collision, both rows valid). Folding the read-back in means a
// failure here rolls the INSERT back via the deferred Rollback, so the retry
// re-appends cleanly instead of on top of a durable-but-unreported write.
func (s *Store) AmendBrief(ctx context.Context, id int64, text string) (int64, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	if status == "completed" || status == "abandoned" {
		return 0, "", ErrTaskClosed
	}

	var seq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM brief_addenda WHERE task_id = ?`, id).Scan(&seq); err != nil {
		return 0, "", err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO brief_addenda (task_id, seq, text) VALUES (?, ?, ?)`, id, seq, text); err != nil {
		return 0, "", err
	}
	if err := readBackFault(); err != nil {
		return 0, "", err
	}
	composed, err := composeBrief(ctx, tx, id)
	if err != nil {
		return 0, "", err
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	return seq, composed, nil
}

// BriefAddenda returns a task's addenda in append order (empty slice, not nil,
// so it serializes as [] not null when there are none).
func (s *Store) BriefAddenda(ctx context.Context, id int64) ([]BriefAddendum, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT seq, text, created_at FROM brief_addenda WHERE task_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	addenda := []BriefAddendum{}
	for rows.Next() {
		var a BriefAddendum
		if err := rows.Scan(&a.Seq, &a.Text, &a.CreatedAt); err != nil {
			return nil, err
		}
		addenda = append(addenda, a)
	}
	return addenda, rows.Err()
}

// ComposedBrief renders a task's full brief: the original (tasks.brief)
// verbatim, then every addendum in order, each under a delimiter that names
// its seq and date. With zero addenda it returns the original EXACTLY — no
// delimiter, no trailing whitespace. Returns ErrNotFound if no such task.
func (s *Store) ComposedBrief(ctx context.Context, id int64) (string, error) {
	return composeBrief(ctx, s.db, id)
}

// txQueryer is the read subset shared by *sql.DB and *sql.Tx, so composeBrief
// can render either from a standalone handle (ComposedBrief) or from inside a
// live transaction (AmendBrief's in-tx read-back).
type txQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// composeBrief renders a task's composed brief from q — the original
// (tasks.brief) verbatim, then every addendum in seq order under its dated
// delimiter, with zero addenda returning the original EXACTLY. Returns
// ErrNotFound if no such task. Shared so ComposedBrief and AmendBrief render
// identically; the only difference is whether q is the DB handle or the amend's
// own transaction.
func composeBrief(ctx context.Context, q txQueryer, id int64) (string, error) {
	var original string
	err := q.QueryRowContext(ctx, `SELECT brief FROM tasks WHERE id = ?`, id).Scan(&original)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	rows, err := q.QueryContext(ctx,
		`SELECT seq, text, created_at FROM brief_addenda WHERE task_id = ? ORDER BY seq`, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	addenda := []BriefAddendum{}
	for rows.Next() {
		var a BriefAddendum
		if err := rows.Scan(&a.Seq, &a.Text, &a.CreatedAt); err != nil {
			return "", err
		}
		addenda = append(addenda, a)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(addenda) == 0 {
		return original, nil
	}

	var b strings.Builder
	b.WriteString(original)
	for _, a := range addenda {
		// created_at is "YYYY-MM-DD HH:MM:SS" (datetime('now')); the date
		// portion is its first 10 chars.
		date := a.CreatedAt
		if len(date) >= 10 {
			date = date[:10]
		}
		b.WriteString("\n\n--- addendum ")
		b.WriteString(strconv.FormatInt(a.Seq, 10))
		b.WriteString(" (")
		b.WriteString(date)
		b.WriteString(") ---\n")
		b.WriteString(a.Text)
	}
	// An empty original leaves a leading "\n\n" before the first delimiter;
	// trim it so the composed brief starts at the first addendum cleanly.
	return strings.TrimLeft(b.String(), "\n"), nil
}
