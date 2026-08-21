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

// tasksTriggers are the triggers standing on the tasks table before this task,
// and every one of them must still stand after the risk_class column lands.
//
// FIVE, not four. 0020_findings.sql:35-38 says "tasks keeps its four triggers"
// — that comment predates 0026_premortem.sql:103, which added the fifth. The
// count is written out here because it is exactly the fact the NEXT author needs:
// 0005_design.sql:14-15 records that DROP TABLE silently drops a table's
// triggers, so a migration that rebuilds tasks instead of adding a column loses
// all five without a word, and only 0005's own manual recreation put
// tasks_review_gate back. Adding a column with ALTER TABLE ADD COLUMN keeps them;
// this test is what says so out loud.
var tasksTriggers = []string{
	"tasks_completion_drift_gate",  // 0013
	"tasks_completion_verify_gate", // 0019
	"tasks_red_needs_premortem",    // 0026 — the fifth, added after 0020's comment
	"tasks_review_gate",            // 0004, recreated verbatim by 0005
	"tasks_stage_needs_lane",       // 0007
}

// TestRiskClassMigrationIsAdditive pins task 145's migration on the model of
// TestRepoPathMigrationBackfillsFromWorktreePath (repo_path_migration_test.go):
// tasks gains risk_class TEXT NOT NULL DEFAULT "", with NO backfill, NO rebuild
// and NO trigger.
//
// Four properties, each a way the migration can be wrong:
//
//   - EXISTING ROWS READ "". Every task created before this migration is
//     unclassed, and unclassed gates nothing. NOT NULL DEFAULT "" rather than
//     nullable, per 0020_findings.sql:44-46: "unknown" stays ONE value instead of
//     two (NULL and ""), which a `WHERE risk_class = ?` would otherwise disagree
//     about.
//   - A COLUMN-ABSENT INSERT STILL WORKS. Every INSERT in this repo names its
//     columns (store.go:655 and eleven test fixtures), so none of them has to
//     learn about risk_class to keep working. That is the whole of
//     "migration-safe", and it is asserted rather than assumed.
//   - THE CHECK REFUSES AN UNKNOWN VALUE. The DB is the ultimate gate
//     (store.go:36-43); the Go mirror only makes the refusal friendly.
//   - ALL FIVE TRIGGERS SURVIVE. The behavioural form of "this is an ADD COLUMN,
//     not a rebuild" — and the assertion the next author needs, because a rebuild
//     that forgets to recreate them is silent (0005_design.sql:14-15).
func TestRiskClassMigrationIsAdditive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-risk-class.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

	// Recreate the schema as production has it just BEFORE this task: the real
	// migration files, in order, stopping before the one that introduces
	// risk_class. Selected by CONTENT rather than by number, so the test does not
	// have to guess which slot the implementation picks.
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files, skipped []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(body), "risk_class") {
			skipped = append(skipped, e.Name())
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	sort.Strings(skipped)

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

	// Two rows written before risk_class existed: one mid-flight with a lane, one
	// never started. Both must come out unclassed and otherwise untouched.
	seed := []struct{ subject, status, stage, branch, worktree string }{
		{"remove with delete", "in_progress", "green", "mago/139-gui-remove", "/a/b/go-torrent.worktrees/139-gui-remove"},
		{"never started", "pending", "plan", "", ""},
	}
	for _, s := range seed {
		if _, err := db.Exec(
			`INSERT INTO tasks (subject, status, stage, branch, worktree_path) VALUES (?, ?, ?, ?, ?)`,
			s.subject, s.status, s.stage, s.branch, s.worktree); err != nil {
			t.Fatalf("seed %q: %v", s.subject, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies the remaining migration — the one under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-risk-class db: %v", err)
	}
	defer st.Close()

	if len(skipped) == 0 {
		t.Errorf("no migration introduces tasks.risk_class yet (applied all of %v). Criterion 1 "+
			"round-trips risk_class through create/update/read/list, and there is nowhere to store it", files)
	}

	// --- the column's declared shape -------------------------------------
	type column struct {
		typ     string
		notNull bool
		dflt    sql.NullString
	}
	cols := map[string]column{}
	rows, err := st.db.Query(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('tasks')`)
	if err != nil {
		t.Fatalf("pragma_table_info(tasks): %v", err)
	}
	for rows.Next() {
		var name, typ string
		var notNull int
		var dflt sql.NullString
		if err := rows.Scan(&name, &typ, &notNull, &dflt); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols[name] = column{typ, notNull == 1, dflt}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	col, present := cols["risk_class"]
	if !present {
		names := make([]string, 0, len(cols))
		for n := range cols {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Fatalf("tasks has no risk_class column after migrating (columns: %v). The design's ruling is "+
			"`ALTER TABLE tasks ADD COLUMN risk_class TEXT NOT NULL DEFAULT '' CHECK (risk_class IN "+
			"('', 'concurrent', 'destructive', 'pure'))` with no backfill — 0010_name.sql:9 and "+
			"0020_findings.sql:47 are the precedents for adding to a populated tasks with no rebuild", names)
	}
	if !strings.EqualFold(col.typ, "TEXT") {
		t.Errorf("tasks.risk_class type = %q, want TEXT", col.typ)
	}
	if !col.notNull {
		t.Errorf("tasks.risk_class is nullable — NOT NULL DEFAULT '' is what makes \"unset\" ONE value ('') " +
			"instead of two (NULL and ''), which a WHERE risk_class = ? query would then disagree about " +
			"(0020_findings.sql:44-46)")
	}
	if !col.dflt.Valid || strings.Trim(col.dflt.String, "'\"") != "" {
		t.Errorf("tasks.risk_class default = %v, want '' — a populated table needs a default to take the "+
			"new column, and '' is the value every pre-existing task keeps", col.dflt)
	}

	// --- existing rows are unclassed and otherwise untouched --------------
	for i, s := range seed {
		id := int64(i + 1)
		var risk, subject, status, stage, branch, worktree string
		if err := st.db.QueryRow(
			`SELECT risk_class, subject, status, stage, branch, worktree_path FROM tasks WHERE id = ?`, id,
		).Scan(&risk, &subject, &status, &stage, &branch, &worktree); err != nil {
			t.Fatalf("read back task %d: %v", id, err)
		}
		if risk != "" {
			t.Errorf("task %d (%s) risk_class = %q, want \"\" — a pre-migration task was never classified, "+
				"and guessing a class for it would arm a gate nobody asked for", id, s.subject, risk)
		}
		if subject != s.subject || status != s.status || stage != s.stage || branch != s.branch || worktree != s.worktree {
			t.Errorf("task %d changed: got (%q,%q,%q,%q,%q), want (%q,%q,%q,%q,%q) — this is an "+
				"ALTER TABLE ADD COLUMN, not a rebuild", id,
				subject, status, stage, branch, worktree,
				s.subject, s.status, s.stage, s.branch, s.worktree)
		}
	}

	// --- a column-absent INSERT still works ------------------------------
	if _, err := st.db.Exec(`INSERT INTO tasks (subject) VALUES ('written by a caller that never heard of risk_class')`); err != nil {
		t.Fatalf("INSERT naming no risk_class: %v — every INSERT in this repo names its columns "+
			"(store.go:655 plus eleven test fixtures); none of them may have to learn about the new one", err)
	}
	var fresh string
	if err := st.db.QueryRow(`SELECT risk_class FROM tasks WHERE id = 3`).Scan(&fresh); err != nil {
		t.Fatalf("read back the column-absent insert: %v", err)
	}
	if fresh != "" {
		t.Errorf("a column-absent INSERT landed risk_class = %q, want \"\"", fresh)
	}

	// --- the CHECK refuses an unknown value ------------------------------
	if _, err := st.db.Exec(`INSERT INTO tasks (subject, risk_class) VALUES ('bad class', 'spicy')`); err == nil {
		t.Error("the risk_class CHECK accepted 'spicy' — the DB is the ultimate gate (store.go:36-43); " +
			"the Go mirror only makes the refusal friendly")
	}
	for _, legal := range []string{"", "concurrent", "destructive", "pure"} {
		if _, err := st.db.Exec(`INSERT INTO tasks (subject, risk_class) VALUES (?, ?)`, "legal "+legal, legal); err != nil {
			t.Errorf("the risk_class CHECK refused the legal value %q: %v", legal, err)
		}
	}

	// --- all five triggers survive ---------------------------------------
	trows, err := st.db.Query(
		`SELECT name FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'tasks' ORDER BY name`)
	if err != nil {
		t.Fatalf("read triggers on tasks: %v", err)
	}
	defer trows.Close()
	var got []string
	for trows.Next() {
		var n string
		if err := trows.Scan(&n); err != nil {
			t.Fatalf("scan trigger name: %v", err)
		}
		got = append(got, n)
	}
	if err := trows.Err(); err != nil {
		t.Fatalf("trigger rows: %v", err)
	}
	have := map[string]bool{}
	for _, n := range got {
		have[n] = true
	}
	for _, want := range tasksTriggers {
		if !have[want] {
			t.Errorf("trigger %q is gone after the risk_class migration (triggers now: %v). "+
				"DROP TABLE silently drops a table's triggers (0005_design.sql:14-15), so this is the "+
				"behavioural signal that the migration rebuilt tasks instead of adding a column — "+
				"and losing tasks_review_gate or tasks_stage_needs_lane un-gates the whole protocol",
				want, got)
		}
	}

	// The store still works end to end afterwards: a fresh task takes a class and
	// reads it back, which is the migration's whole point.
	ctx := context.Background()
	classed, err := st.CreateTask(ctx, "post-migration", "", "", "", "concurrent")
	if err != nil {
		t.Fatalf("create a classed task after migrating: %v", err)
	}
	if classed.RiskClass != "concurrent" {
		t.Errorf("post-migration task risk_class = %q, want %q", classed.RiskClass, "concurrent")
	}
}
