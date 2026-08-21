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

// Task 148 (review_close round metadata), migration 0029. Two nullable-by-value
// context columns on review_decisions: `termination_rule` (the severity floor
// the rest of the chain judges new findings against) and `round_commit` (the
// lane commit capturing the round's code state, recorded by the LEAD — mago
// never runs git and never verifies it).
//
// The row shape the green stage must produce:
//
//	review_decisions (id, task_id, round, decision, notes, stage_log_id,
//	                  created_at, termination_rule, round_commit)
//
// Both TEXT NOT NULL DEFAULT empty-string rather than 0027's nullable-no-default.
// 0027 needed NULL because for a COUNT, 0 and "not reported" are different
// measurements that its totals block sums and counts separately. Here empty and
// absent are ONE statement — there is no "reported empty rule" — and the sticky
// read is literally a `WHERE <col> <> empty`, which is exactly the WHERE
// 0021_round_delta's header says one absent-value keeps from disagreeing.
//
// PURELY ADDITIVE. Six triggers read this table, and a rebuild would silently
// drop every one of them; the non-rebuild is therefore half of what this test
// pins, on the precedent of 0026's and 0024's own migration tests.
//
// Pattern: premortem_migration_test.go / design_migration_test.go — build the
// pre-migration database from the real migration files, seed real-shaped rows,
// then Open() and assert. The `< "0029"` boundary self-adapts once 0029 lands.
func TestRoundMetadataMigrationAddsColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre0029.db")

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
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0029" {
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

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	// A green task with a lane, one closed round, and the whole chain of rows
	// the five review_decisions triggers demand — drift first (a raw report
	// insert fires review_reports_need_drift_pass exactly as the app path does),
	// then all four seats, then the consolidation whose watermark is the actual
	// MAX(review_reports.id), then the decision. 'revise' rather than 'ship' so
	// review_decisions_need_verify (0019) stays out of the fixture.
	mustExec(`INSERT INTO tasks (subject, status, stage, branch, worktree_path)
	          VALUES ('pre-0029 lane', 'in_progress', 'green', 'mago/1-pre', '/tmp/lane-1')`)
	mustExec(`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (1, 'red', 'green', 'passing')`)
	mustExec(`INSERT INTO drift_checks (task_id, stage_log_id, verdict, report) VALUES (1, 1, 'pass', 'no drift')`)
	for _, c := range ValidCheckers {
		mustExec(`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id)
		          VALUES (1, 1, ?, 'pass', 'no findings', 1)`, c)
	}
	mustExec(`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head)
	          VALUES (1, 1, 'revise', 'screened', 1,
	                  (SELECT MAX(id) FROM review_reports WHERE task_id = 1 AND round = 1 AND stage_log_id = 1))`)
	mustExec(`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id)
	          VALUES (1, 1, 'revise', 'pre-0029 round', 1)`)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies 0029 — the migration under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-0029 db: %v", err)
	}
	defer st.Close()

	// --- the columns themselves -------------------------------------------
	type colInfo struct {
		typ      string
		notNull  int
		dfltNull bool
		dflt     string
	}
	cols := map[string]colInfo{}
	rows, err := st.db.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value FROM pragma_table_info('review_decisions')`)
	if err != nil {
		t.Fatalf("pragma_table_info: %v", err)
	}
	for rows.Next() {
		var name, typ string
		var notNull int
		var dflt sql.NullString
		if err := rows.Scan(&name, &typ, &notNull, &dflt); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols[name] = colInfo{typ: typ, notNull: notNull, dfltNull: !dflt.Valid, dflt: dflt.String}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	rows.Close()

	names := make([]string, 0, len(cols))
	for n := range cols {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, col := range []string{"termination_rule", "round_commit"} {
		info, ok := cols[col]
		if !ok {
			t.Errorf("migration 0029 did not add review_decisions.%s (columns: %v)", col, names)
			continue
		}
		if !strings.EqualFold(info.typ, "TEXT") {
			t.Errorf("review_decisions.%s is %s, want TEXT — both fields are free/opaque text the server "+
				"records verbatim and never parses", col, info.typ)
		}
		if info.notNull != 1 {
			t.Errorf("review_decisions.%s is nullable, want NOT NULL — empty and absent are ONE statement "+
				"here (unlike 0027's counts), so the sticky `WHERE %s <> ''` read never has two ways to "+
				"say 'not declared'", col, col)
		}
		if info.dfltNull || strings.Trim(info.dflt, "'") != "" {
			t.Errorf("review_decisions.%s default = %q (null=%v), want '' — pre-existing rows and every "+
				"omitting close must land on the same value with no backfill", col, info.dflt, info.dfltNull)
		}
	}

	// Whether the value read-backs below can run at all. Recorded rather than
	// fatal, so the trigger-survival and no-gate halves — which are independent
	// of the columns and are the other thing a rebuild would break — still run
	// and report in the same failure, instead of hiding behind a missing column.
	haveCols := true
	for _, col := range []string{"termination_rule", "round_commit"} {
		if _, ok := cols[col]; !ok {
			haveCols = false
		}
	}

	// --- a column-absent INSERT still works -------------------------------
	// Every raw-SQL writer in the suite names the OLD column list, and the app
	// path's own omitting close is the same statement. Round 2 at the same head,
	// with the consolidation re-signed over the unchanged pile.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id)
		 SELECT 1, 2, checker, 'pass', 'round 2', 1 FROM review_scope_checkers WHERE 0
		 UNION ALL SELECT 1, 2, 'security', 'pass', 'round 2', 1
		 UNION ALL SELECT 1, 2, 'validity', 'pass', 'round 2', 1
		 UNION ALL SELECT 1, 2, 'coverage', 'pass', 'round 2', 1
		 UNION ALL SELECT 1, 2, 'refuter',  'pass', 'round 2', 1`); err != nil {
		t.Fatalf("seed round-2 reports: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head)
		 VALUES (1, 2, 'revise', 'screened', 1,
		         (SELECT MAX(id) FROM review_reports WHERE task_id = 1 AND round = 2 AND stage_log_id = 1))`); err != nil {
		t.Fatalf("seed round-2 consolidation: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id)
		 VALUES (1, 2, 'revise', 'column-absent insert', 1)`); err != nil {
		t.Fatalf("a column-absent INSERT into review_decisions was refused after 0029: %v — the new "+
			"columns are OPTIONAL context, so every existing writer keeps working unchanged", err)
	}
	// --- pre-existing AND column-absent rows read as unset ----------------
	// Both rows were written without ever naming the new columns — the first
	// before 0029 existed, the second after it landed. Migration-safe means both
	// read as the SAME "not declared" value, with no backfill and no fabrication.
	if haveCols {
		for _, round := range []int{1, 2} {
			var rule, commit string
			if err := st.db.QueryRowContext(ctx,
				`SELECT termination_rule, round_commit FROM review_decisions WHERE task_id = 1 AND round = ?`,
				round).Scan(&rule, &commit); err != nil {
				t.Errorf("read back the round-%d decision: %v", round, err)
				continue
			}
			if rule != "" || commit != "" {
				t.Errorf("the round-%d decision (written without naming either column) reads "+
					"termination_rule=%q round_commit=%q, want both empty — absent columns read as unset",
					round, rule, commit)
			}
		}
	}

	// --- no rebuild: all SIX triggers on this table survive ----------------
	objectSQL := func(name string) string {
		t.Helper()
		var body sql.NullString
		if err := st.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE name = ?`, name).Scan(&body); err != nil {
			return ""
		}
		return body.String
	}
	for _, trig := range []string{
		"tasks_review_gate",                   // 0004 / recreated 0005 — the completion gate
		"review_decisions_fresh_reports",      // 0004 -> 0008 -> 0015 -> 0024
		"review_decisions_need_consolidation", // 0009 -> 0024
		"review_decisions_need_drift_pass",    // 0011
		"review_decisions_need_verify",        // 0019
		"review_decisions_current_round",      // 0012
	} {
		if objectSQL(trig) == "" {
			t.Errorf("trigger %s vanished — 0029 must be a plain ALTER TABLE ADD COLUMN, not a rebuild; "+
				"DROP TABLE silently drops every trigger on the table (0005's own header says so)", trig)
		}
	}
	// And the table itself was not re-created with a different shape.
	if ddl := objectSQL("review_decisions"); !strings.Contains(ddl, "'ship'") || !strings.Contains(ddl, "'revise'") {
		t.Errorf("review_decisions lost its decision CHECK — 0029 must not rebuild the table:\n%s", ddl)
	}

	// --- and nothing gates on either column -------------------------------
	// The migration adds no trigger of its own, and no existing trigger may
	// grow a clause naming either column: both are context, like findings
	// (0020) — an unrecorded rule never blocks a close, a ship or a completion.
	var guarded int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger'
		  AND (sql LIKE '%termination_rule%' OR sql LIKE '%round_commit%')`).Scan(&guarded); err != nil {
		t.Fatalf("scan triggers: %v", err)
	}
	if guarded != 0 {
		t.Errorf("%d trigger(s) reference the new columns — neither field may gate anything mechanically. "+
			"They are a RECORD, and a gate over one would be a second review_close(revise)", guarded)
	}
}
