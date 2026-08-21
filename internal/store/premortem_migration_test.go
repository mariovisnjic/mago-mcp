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

// Task 142 (revise-premortem-gate), migration 0026. Unlike 0024's refuter
// widening, this migration is PURELY ADDITIVE: a new `premortems` table plus one
// trigger ON tasks. Nothing is rebuilt, so review_reports keeps its four-name
// checker CHECK and its four review triggers survive untouched — that
// non-rebuild is half of what this test pins, because Addendum 1 §1 makes
// "premortem is not a roster checker" a structural guarantee rather than a
// convention.
//
// The row shape the rest of the suite writes by raw SQL, and the contract the
// green stage must satisfy:
//
//	premortems (id, task_id, round, verdict, sketch, report, stage_log_id, created_at)
//
// `sketch` is a SEPARATE column from `report` on purpose: the sketch is the
// proposed fix as pseudocode (the artifact whose absence caused task 139's
// round-3 and round-4 regressions) and the report is the attack on it. One
// merged body would make the sketch unenforceable.
//
// Pattern: design_migration_test.go — build the pre-migration database from the
// real migration files, seed real-shaped rows, then Open() and assert. The
// `< "0026"` boundary self-adapts once 0026 lands and correctly excludes task
// 147's 0027.
func TestPremortemMigrationAddsTableAndTrigger(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre0026.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0026" {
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

	// A green task with a lane and one recorded checker report. The drift row
	// goes in first because review_reports_need_drift_pass (0024:110) fires on
	// a raw insert exactly as it does on the app path.
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO tasks (subject, status, stage, branch, worktree_path)
	          VALUES ('pre-0026 lane', 'in_progress', 'green', 'mago/1-pre', '/tmp/lane-1')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (1, 'red', 'green', 'passing')`)
	mustExec(`INSERT INTO drift_checks (task_id, stage_log_id, verdict, report) VALUES (1, 1, 'pass', 'no drift')`)
	mustExec(`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id)
	          VALUES (1, 1, 'security', 'pass', 'no findings', 1)`)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies 0026 — the migration under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-0026 db: %v", err)
	}
	defer st.Close()

	objectSQL := func(name string) string {
		t.Helper()
		var body sql.NullString
		err := st.db.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE name = ?`, name).Scan(&body)
		if err != nil {
			return ""
		}
		return body.String
	}

	// The new table.
	if objectSQL("premortems") == "" {
		t.Error("migration 0026 did not create the premortems table")
	}
	for _, col := range []string{"task_id", "round", "verdict", "sketch", "report", "stage_log_id", "created_at"} {
		if !strings.Contains(objectSQL("premortems"), col) {
			t.Errorf("premortems is missing the %q column — the red suite writes this exact shape", col)
		}
	}

	// The backstop trigger, on tasks per the 0007 lane-gate precedent.
	if body := objectSQL("tasks_red_needs_premortem"); body == "" {
		t.Error("migration 0026 did not create the tasks_red_needs_premortem backstop trigger")
	} else if !strings.Contains(body, "premortems") {
		t.Errorf("tasks_red_needs_premortem does not consult premortems:\n%s", body)
	}

	// GREEN PIN — no rebuild happened. review_reports keeps exactly the four
	// roster names (Addendum 1 §1: premortem is NOT a widened checker), and the
	// four review triggers a rebuild would have silently dropped are still here.
	reportsDDL := objectSQL("review_reports")
	if strings.Contains(reportsDDL, "premortem") {
		t.Errorf("review_reports.checker must NOT gain 'premortem' — separation, not widening:\n%s", reportsDDL)
	}
	for _, seat := range []string{"security", "validity", "coverage", "refuter"} {
		if !strings.Contains(reportsDDL, seat) {
			t.Errorf("review_reports.checker lost %q — 0026 must not rebuild the table", seat)
		}
	}
	for _, trig := range []string{
		"review_reports_need_drift_pass",
		"review_decisions_fresh_reports",
		"review_consolidations_fresh_reports",
		"review_decisions_need_consolidation",
	} {
		if objectSQL(trig) == "" {
			t.Errorf("trigger %s vanished — 0026 must be additive, not a rebuild", trig)
		}
	}

	// GREEN PIN — grandfathered rows survive with their values intact.
	task, err := st.GetTask(ctx, 1)
	if err != nil || task.Stage != "green" || task.Status != "in_progress" {
		t.Errorf("seeded task after migration = %+v, %v; want in_progress/green", task, err)
	}
	reports, _, err := st.ReviewLog(ctx, 1)
	if err != nil {
		t.Fatalf("review log: %v", err)
	}
	if len(reports) != 1 || reports[0].Checker != "security" {
		t.Errorf("seeded review report did not survive 0026: %+v", reports)
	}
}
