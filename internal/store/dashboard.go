package store

import (
	"context"
	"database/sql"
	"errors"
)

// ClaimDashboard records the nonce of the process currently holding the
// dashboard port — the shared secret an adopter checks the port-holder serves
// before trusting it (see migration 0014). The newest binder's claim wins.
//
// A claim is NEVER released — only ever superseded by a newer bind's own
// ClaimDashboard call. There used to be a ReleaseDashboard compare-and-clear,
// called when a holder's listener died; task 165 deleted it as dead
// machinery guarding against a risk that isn't real: a stale claim left
// behind by a dead holder authenticates nothing on its own, since
// isMagoDashboard only trusts a peer that PROVES possession of the nonce by
// answering a live HMAC challenge over it (serve.go) — a claim row with no
// process behind it can never do that. The next process to bind the port
// just overwrites it here, same as any other rebind.
func (s *Store) ClaimDashboard(ctx context.Context, nonce string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO dashboard_session (id, nonce, updated_at) VALUES (1, ?, datetime('now'))
		ON CONFLICT(id) DO UPDATE SET nonce = excluded.nonce, updated_at = excluded.updated_at`,
		nonce)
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
