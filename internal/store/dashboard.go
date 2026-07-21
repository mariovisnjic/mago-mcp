package store

import (
	"context"
	"database/sql"
	"errors"
)

// ClaimDashboard records the nonce of the process currently holding the
// dashboard port — the shared secret an adopter checks the port-holder serves
// before trusting it (see migration 0014). The newest binder's claim wins.
func (s *Store) ClaimDashboard(ctx context.Context, nonce string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO dashboard_session (id, nonce, updated_at) VALUES (1, ?, datetime('now'))
		ON CONFLICT(id) DO UPDATE SET nonce = excluded.nonce, updated_at = excluded.updated_at`,
		nonce)
	return err
}

// ReleaseDashboard clears the claim IF it is still nonce's — a compare-and-
// clear, so a process whose listener died removes its own stale nonce without
// wiping a claim a concurrent rebind already made.
func (s *Store) ReleaseDashboard(ctx context.Context, nonce string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM dashboard_session WHERE id = 1 AND nonce = ?`, nonce)
	return err
}

// DashboardNonce returns the currently claimed dashboard nonce, or "" when no
// process has claimed the port — in which case no peer may be adopted (an
// empty expected value must never match a served marker).
func (s *Store) DashboardNonce(ctx context.Context) (string, error) {
	var nonce string
	err := s.db.QueryRowContext(ctx,
		`SELECT nonce FROM dashboard_session WHERE id = 1`).Scan(&nonce)
	if errors.Is(err, sql.ErrNoRows) {
		// No row yet = nothing claimed; that is not an error, it is "".
		return "", nil
	}
	return nonce, err
}
