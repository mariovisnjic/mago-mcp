package store

import (
	"context"
	"database/sql"
)

// recordAtHead runs insertSQL (an INSERT against table, with args bound
// positionally) and reads back its created_at, both against tx, returning the
// new row's id and created_at. It is the shared INSERT -> LastInsertId ->
// SELECT created_at tail that RecordDrift, RecordVerify, RecordPremortem and
// the end of RecordConsolidation each restated: every one of those tables
// carries an auto-assigned id and a created_at default, and this is the one
// body that writes the row and reads its timestamp back inside the caller's
// own transaction — so a caller commits (or rolls back) both together.
//
// On any failure — the INSERT itself, reading back LastInsertId, or the
// created_at SELECT — it returns the zero id ("" createdAt) and the error,
// never a partially-populated pair: a caller that gets an error must not also
// get an id or a timestamp it can mistake for a durable write.
func recordAtHead(ctx context.Context, tx *sql.Tx, table, insertSQL string, args ...any) (id int64, createdAt string, err error) {
	res, err := tx.ExecContext(ctx, insertSQL, args...)
	if err != nil {
		return 0, "", err
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, "", err
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM `+table+` WHERE id = ?`, id).Scan(&createdAt); err != nil {
		return 0, "", err
	}
	return id, createdAt, nil
}
