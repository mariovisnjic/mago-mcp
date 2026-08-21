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

// TestRefuterMigrationWidensSeatChecks — task 114's migration boundary is
// FIXED at 0024_refuter_seat.sql (the lead's numbering decision; task 93
// takes 0025). Three CHECKs enumerate the seat vocabulary and SQLite cannot
// ALTER a CHECK, so 0024 must rebuild review_reports (0004:20),
// review_scope_checkers (0008:23) and findings (0020:73) per the 0005/0015
// table-rebuild precedent — dropping and verbatim-recreating the four
// implicated triggers around the swap (review_reports_need_drift_pass is ON
// the rebuilt table; review_decisions_fresh_reports,
// review_consolidations_fresh_reports and review_decisions_need_consolidation
// SELECT from it, and ALTER TABLE RENAME reparses their bodies).
//
// The test builds a pre-0024 database the way production got there — the real
// migration files applied in order, stopping before 0024 — seeds real-shaped
// rows, then Opens it (which applies 0024 once it exists) and proves:
//   - RED today: refuter values are accepted by all three widened CHECKs;
//   - GREEN PINS: seeded rows survive the rebuild, and the implicated
//     triggers exist and still fire afterwards (the 0005/0015 hazards).
func TestRefuterMigrationWidensSeatChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-0024.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

	// The pre-0024 schema exactly as production has it: the real migration
	// files, applied in order, stopping before 0024 (today that is all of
	// them; once 0024 lands this builds the world it migrates FROM).
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0024" {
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

	// A green task mid-review with its full audit trail: a lane, a stage head,
	// a passing drift check (the review_reports trigger's precondition), the
	// three lens reports, a recorded full-roster scope, and one finding.
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO tasks (subject, status, stage, branch, worktree_path) VALUES ('pre-0024', 'in_progress', 'green', 'mago/1-pre', '/tmp/lane-pre')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (1, 'red', 'green', 'ok pre-0024')`)
	mustExec(`INSERT INTO drift_checks (task_id, stage_log_id, verdict, report) VALUES (1, 1, 'pass', 'no drift')`)
	for _, c := range []string{"security", "validity", "coverage"} {
		mustExec(`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (1, 1, ?, 'pass', 'no findings', 1)`, c)
	}
	mustExec(`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared) VALUES (1, 1, 'full', 'seeded pre-0024', '9	9	internal/store/store.go')`)
	for _, c := range []string{"security", "validity", "coverage"} {
		mustExec(`INSERT INTO review_scope_checkers (scope_id, checker) VALUES (1, ?)`, c)
	}
	mustExec(`INSERT INTO findings (task_id, round, seat, title, narrative, citation, class) VALUES (1, 1, 'coverage', 'seeded note', 'X happens, then Y breaks', 'store.go:1', 'latent-note')`)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies 0024 — the rebuild under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-0024 db: %v", err)
	}
	defer st.Close()

	// RED today — the three widened CHECKs. The drift pass seeded above
	// satisfies review_reports_need_drift_pass, so the CHECK is the only
	// obstacle on the first insert.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id)
		 VALUES (1, 1, 'refuter', 'fail', 'concrete failure: X at store.go:42, then Y breaks', 1)`); err != nil {
		t.Errorf("review_reports refuses checker='refuter': %v — 0024 must widen the 0004 CHECK", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_scope_checkers (scope_id, checker) VALUES (1, 'refuter')`); err != nil {
		t.Errorf("review_scope_checkers refuses checker='refuter': %v — 0024 must widen the 0008 CHECK", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO findings (task_id, round, seat, title, narrative, citation, class)
		 VALUES (1, 1, 'refuter', 'refuter note', 'X happens, then Y breaks', 'store.go:2', 'latent-note')`); err != nil {
		t.Errorf("findings refuses seat='refuter': %v — 0024 must widen the 0020 CHECK", err)
	}

	// GREEN PIN — grandfathering: the seeded rows survive the rebuilds with
	// their values intact (the 0005 precedent's INSERT...SELECT contract).
	for table, want := range map[string]int{
		"review_reports WHERE task_id = 1 AND checker IN ('security','validity','coverage')":         3,
		"review_scope_checkers WHERE scope_id = 1 AND checker IN ('security','validity','coverage')": 3,
		"findings WHERE task_id = 1 AND seat = 'coverage'":                                           1,
	} {
		var n int
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != want {
			t.Errorf("%s: %d rows after migration, want %d — the rebuild must keep seeded rows", table, n, want)
		}
	}

	// GREEN PIN — trigger survival, structural: DROP TABLE silently takes the
	// ON-trigger with it, and the RENAME reparse forces the three SELECTing
	// triggers to be dropped and recreated; all four must exist afterwards.
	var triggers int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name IN (
			'review_reports_need_drift_pass',
			'review_decisions_fresh_reports',
			'review_consolidations_fresh_reports',
			'review_decisions_need_consolidation')`).Scan(&triggers); err != nil {
		t.Fatalf("count triggers: %v", err)
	}
	if triggers != 4 {
		t.Errorf("%d of the 4 implicated triggers exist after migration, want all 4 — "+
			"the rebuild must recreate what the swap drops", triggers)
	}

	// GREEN PIN — trigger survival, behavioral: a report for a task with NO
	// drift pass must still be refused by review_reports_need_drift_pass.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO tasks (subject, status, stage) VALUES ('no drift yet', 'in_progress', 'green')`); err != nil {
		t.Fatalf("seed task 2: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (2, 'red', 'green', 'ok')`); err != nil {
		t.Fatalf("seed task 2 stage_log: %v", err)
	}
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id)
		 VALUES (2, 1, 'security', 'pass', 'no findings', 2)`)
	if err == nil || !strings.Contains(err.Error(), "drift gate") {
		t.Errorf("report without a drift pass after migration: err = %v, want the drift-gate refusal — "+
			"review_reports_need_drift_pass must still fire on the rebuilt table", err)
	}
}
