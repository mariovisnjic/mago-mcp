package store

import "context"

// rowScanner is the read subset every row this package scans through shares:
// *sql.Row and *sql.Rows both satisfy it. It replaces the anonymous
// `interface{ Scan(...any) error }` that scanTask, scanMutationRun and
// scanFinding each declared independently — one named type instead of three
// structurally-identical-but-distinct ones, which is what lets a single scan
// function be handed to queryAll below (a generic parameter needs the exact
// declared type, not merely a structurally compatible one).
type rowScanner interface {
	Scan(dest ...any) error
}

// queryAll runs query against q — a *sql.DB or a *sql.Tx, both already
// satisfying txQueryer (brief.go) — and scans every returned row through scan,
// in row order. It is the one generic body behind the Query -> defer Close ->
// for Next -> Scan -> append -> rows.Err() skeleton this package repeated at
// 30+ call sites: every reader whose scan function has the
// `func(rowScanner) (T, error)` shape (scanTask, scanMutationRun, scanFinding,
// and the readers this task collapses onto it) can hand queryAll its query,
// args and scan func instead of restating the loop.
//
// The result is non-nil (empty, not nil) on a successful zero-row read — the
// wire-shape convention nearly every caller here already kept by hand
// ("[] not null") — and nil on ANY error (a failing query, a failing scan, or
// a failing rows.Err()): a caller that gets an error must never also get a
// partially-filled slice.
func queryAll[T any](ctx context.Context, q txQueryer, query string, args []any, scan func(rowScanner) (T, error)) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
