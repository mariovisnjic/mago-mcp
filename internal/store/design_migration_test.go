package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestDesignMigrationGrandfathersExistingData: adding 'design' to the stage
// CHECK (0005) rebuilds the tasks table, and on a live store that rebuild
// happens with stage_log and review rows already referencing tasks — plus a
// trigger (tasks_review_gate) that DROP TABLE silently takes with it. Build a
// pre-0005 database the way production got there — apply 0001..0004 verbatim,
// insert real-shaped rows — then Open it and prove the rebuild keeps the rows,
// survives the foreign keys, and re-arms the review gate.
func TestDesignMigrationGrandfathersExistingData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

	// Recreate the pre-design schema exactly as production has it: the real
	// migration files, applied in order, stopping before 0005.
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0005" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range files {
		body, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}

	// A shipped task with its full audit trail, and one still in flight at red.
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO tasks (subject, status, stage) VALUES ('shipped', 'completed', 'green')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (1, 'plan', 'red', 'FAIL: old')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (1, 'red', 'green', 'ok old')`)
	for _, c := range []string{"security", "validity", "coverage"} {
		mustExec(`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (1, 1, ?, 'pass', 'no findings', 2)`, c)
	}
	mustExec(`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', 2)`)
	mustExec(`INSERT INTO tasks (subject, status, stage, branch, worktree_path) VALUES ('in flight', 'in_progress', 'red', 'mago/2-in-flight', '/tmp/lane-2')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (2, 'plan', 'red', 'FAIL: current')`)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies 0005 — the rebuild under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-design db: %v", err)
	}
	defer st.Close()

	// Grandfathered rows keep their stage and status.
	shipped, err := st.GetTask(ctx, 1)
	if err != nil || shipped.Status != "completed" || shipped.Stage != "green" {
		t.Errorf("shipped task after migration = %+v, %v; want completed/green", shipped, err)
	}
	inflight, err := st.GetTask(ctx, 2)
	if err != nil || inflight.Status != "in_progress" || inflight.Stage != "red" {
		t.Errorf("in-flight task after migration = %+v, %v; want in_progress/red", inflight, err)
	}

	// The new stage is live: a fresh task moves plan -> design.
	fresh, err := st.CreateTask(ctx, "post-migration", "", "", "", "")
	if err != nil {
		t.Fatalf("create fresh task: %v", err)
	}
	if _, err := st.StartLane(ctx, fresh.ID, "mago/fresh-lane", "/tmp/lane-fresh", ""); err != nil {
		t.Fatalf("start fresh lane: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, fresh.ID, "design", "investigation"); err != nil {
		t.Errorf("plan -> design on migrated db: %v", err)
	}

	// The review gate survived the rebuild: completing the in-flight task
	// (green but never shipped) must still be refused by the trigger. Give
	// it a passing drift check first so the newer completion drift gate
	// (task 24) isn't the operative refusal — the review gate is what this
	// asserts.
	if _, err := st.AdvanceStage(ctx, 2, "green", "ok now"); err != nil {
		t.Fatalf("red -> green on migrated task: %v", err)
	}
	if _, err := st.RecordDrift(ctx, 2, "pass", "no drift"); err != nil {
		t.Fatalf("record drift on migrated task: %v", err)
	}
	// A passing verify so the verify gate (0019) isn't the operative refusal —
	// the review gate is what this asserts.
	if _, err := st.RecordVerify(ctx, 2, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify on migrated task: %v", err)
	}
	status := "completed"
	if _, err := st.UpdateTask(ctx, 2, nil, &status, nil, nil); err == nil || !strings.Contains(err.Error(), "review gate") {
		t.Errorf("completion without a ship after migration: err = %v, want the review-gate refusal", err)
	}
}
