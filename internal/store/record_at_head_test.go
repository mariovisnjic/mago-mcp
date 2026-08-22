package store

import (
	"context"
	"testing"
)

// This file exercises recordAtHead, task 162's proposed replacement for the
// INSERT → LastInsertId → SELECT created_at tail shared verbatim by
// RecordDrift (drift.go:49-63), RecordVerify (verify.go:61-75),
// RecordPremortem (premortem.go:94-108) and the end of RecordConsolidation
// (consolidation.go:88-102). It targets brief_addenda — an existing table
// with the same task_id FK + auto created_at shape as the four real
// callers' tables — through the store's already-open *sql.Tx, rather than
// standing up a throwaway table.
//
// recordAtHead does not exist yet — this file does not compile until the
// green stage adds it.
func TestRecordAtHeadReturnsIDAndCreatedAt(t *testing.T) {
	st := newStore(t) // helpers_test.go: open store only, no task
	ctx := context.Background()
	task, err := st.CreateTask(ctx, "record at head", "", "", "", "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	id, createdAt, err := recordAtHead(ctx, tx, "brief_addenda",
		`INSERT INTO brief_addenda (task_id, seq, text) VALUES (?, ?, ?)`,
		task.ID, 1, "hello from recordAtHead")
	if err != nil {
		t.Fatalf("recordAtHead: %v", err)
	}
	if id <= 0 {
		t.Errorf("id = %d, want a positive auto-assigned row id", id)
	}
	if createdAt == "" {
		t.Error("createdAt is empty, want a real read-back timestamp")
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	addenda, err := st.BriefAddenda(ctx, task.ID)
	if err != nil {
		t.Fatalf("BriefAddenda: %v", err)
	}
	if len(addenda) != 1 {
		t.Fatalf("BriefAddenda = %v, want 1 row", addenda)
	}
	if addenda[0].Seq != 1 || addenda[0].Text != "hello from recordAtHead" {
		t.Errorf("addenda[0] = %+v, want Seq=1 Text=%q", addenda[0], "hello from recordAtHead")
	}
	if addenda[0].CreatedAt != createdAt {
		t.Errorf("addenda[0].CreatedAt = %q, want the exact value recordAtHead read back (%q) — "+
			"one observation, not two", addenda[0].CreatedAt, createdAt)
	}
}

// TestRecordAtHeadPropagatesExecError proves a failing INSERT (here, a
// foreign-key violation: no task 999999 exists, and every real handle in
// this package opens with foreign_keys(ON)) comes back as a real error with
// the zero id/createdAt, rather than a silently-succeeding no-op.
func TestRecordAtHeadPropagatesExecError(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()

	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()

	id, createdAt, err := recordAtHead(ctx, tx, "brief_addenda",
		`INSERT INTO brief_addenda (task_id, seq, text) VALUES (?, ?, ?)`,
		int64(999999), 1, "orphaned")
	if err == nil {
		t.Fatal("recordAtHead with a nonexistent task_id (FK violation) returned nil error")
	}
	if id != 0 {
		t.Errorf("id = %d on an Exec failure, want 0", id)
	}
	if createdAt != "" {
		t.Errorf("createdAt = %q on an Exec failure, want empty", createdAt)
	}
}

// TestRecordAtHeadPropagatesReadBackError forces the SELECT created_at half
// of recordAtHead to fail WITHOUT any fault-injection seam: the INSERT is
// aimed (correctly) at the real brief_addenda table via insertSQL, but the
// table name passed for the read-back names a table that doesn't exist, so
// the row is really written and then the read-back genuinely fails — a
// deterministic way to reach that branch with no mock and no timing
// dependency.
func TestRecordAtHeadPropagatesReadBackError(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	task, err := st.CreateTask(ctx, "record at head readback error", "", "", "", "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()

	_, createdAt, err := recordAtHead(ctx, tx, "not_a_real_table_xyz",
		`INSERT INTO brief_addenda (task_id, seq, text) VALUES (?, ?, ?)`,
		task.ID, 1, "insert lands, readback table is wrong")
	if err == nil {
		t.Fatal("recordAtHead with a nonexistent read-back table returned nil error, want the read-back's own error")
	}
	if createdAt != "" {
		t.Errorf("createdAt = %q on a read-back failure, want empty", createdAt)
	}
}
