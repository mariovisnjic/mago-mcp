package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Task 146's migration, pinned on the model of TestRiskClassMigrationIsAdditive
// (risk_class_migration_test.go): review_scopes gains two audit columns —
// optional_roster (TEXT, NOT NULL, empty default: the seats tagged optional at
// the derivation, ValidCheckers order, space-joined) and forced_full (INTEGER,
// NOT NULL, default 0: whether the caller forced the tier off) — with NO
// backfill, NO table rebuild, and NO trigger work.
//
// The no-trigger-work half is the design's chosen approach made assertable:
// review_scope_checkers keeps storing ONLY the required seats — the single
// table every gate and both fresh_reports triggers read (0021_round_delta.sql's
// stated invariant) — so the enforcement surface does not change shape at all,
// and the optional tags live beside the declaration on review_scopes the way
// `why` does. A migration that instead grew a tier column on
// review_scope_checkers would have to drop and recreate both fresh_reports
// triggers (the 0024 hazard list); this test refuses that shape.
func TestOptionalRosterMigrationIsAdditive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-optional-roster.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

	// Recreate the schema as production has it just BEFORE this task: the real
	// migration files, in order, stopping before the one that introduces
	// optional_roster. Selected by CONTENT rather than by number, so the test
	// does not have to guess which slot the implementation picks.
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
		if strings.Contains(string(body), "optional_roster") {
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

	// A scope row written before the columns existed, with its recorded roster:
	// the small class's three seats in review_scope_checkers. Both must come out
	// of the migration untouched — the row unset, the checkers intact.
	if _, err := db.Exec(`INSERT INTO tasks (subject) VALUES ('pre-optional scope')`); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared)
		 VALUES (1, 0, 'small', '1 file, 4 changed lines', '3` + "\t" + `1` + "\t" + `internal/store/store.go')`); err != nil {
		t.Fatalf("seed review_scopes: %v", err)
	}
	for _, c := range []string{"security", "validity", "refuter"} {
		if _, err := db.Exec(`INSERT INTO review_scope_checkers (scope_id, checker) VALUES (1, ?)`, c); err != nil {
			t.Fatalf("seed checker %s: %v", c, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies the remaining migration — the one under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-optional-roster db: %v", err)
	}
	defer st.Close()

	if len(skipped) == 0 {
		t.Errorf("no migration introduces review_scopes.optional_roster yet (applied all of %v). "+
			"Criterion 1 tags seats optional on round >= 2 and the tags are recorded beside the "+
			"declaration, so there is nowhere to store them", files)
	}

	// --- the columns' declared shapes -------------------------------------
	type column struct {
		typ     string
		notNull bool
		dflt    sql.NullString
	}
	cols := map[string]column{}
	rows, err := st.db.Query(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('review_scopes')`)
	if err != nil {
		t.Fatalf("pragma_table_info(review_scopes): %v", err)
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

	opt, present := cols["optional_roster"]
	if !present {
		names := make([]string, 0, len(cols))
		for n := range cols {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Fatalf("review_scopes has no optional_roster column after migrating (columns: %v). The design's "+
			"ruling is `ALTER TABLE review_scopes ADD COLUMN optional_roster TEXT NOT NULL DEFAULT ''` "+
			"(plus forced_full INTEGER NOT NULL DEFAULT 0), the 0021/0029 add-column shape: no rebuild, "+
			"no trigger work", names)
	}
	if !strings.EqualFold(opt.typ, "TEXT") {
		t.Errorf("review_scopes.optional_roster type = %q, want TEXT", opt.typ)
	}
	if !opt.notNull {
		t.Errorf("review_scopes.optional_roster is nullable — NOT NULL DEFAULT '' keeps \"none\" ONE value " +
			"('') instead of two (NULL and ''), per 0020_findings.sql:44-46 and the 0029 header")
	}
	if !opt.dflt.Valid || strings.Trim(opt.dflt.String, "'\"") != "" {
		t.Errorf("review_scopes.optional_roster default = %v, want ''", opt.dflt)
	}

	forced, present := cols["forced_full"]
	if !present {
		t.Fatalf("review_scopes has no forced_full column after migrating — the escape hatch's audit " +
			"trail: the roster is STORED per round (0008's rule), so whether it was forced must be too")
	}
	if !strings.EqualFold(forced.typ, "INTEGER") {
		t.Errorf("review_scopes.forced_full type = %q, want INTEGER", forced.typ)
	}
	if !forced.notNull || !forced.dflt.Valid || strings.Trim(forced.dflt.String, "'\"") != "0" {
		t.Errorf("review_scopes.forced_full: notnull=%v default=%v, want NOT NULL DEFAULT 0", forced.notNull, forced.dflt)
	}

	// --- the pre-existing row is unset and its recorded roster intact ------
	var optVal string
	var forcedVal int
	var class, declared string
	if err := st.db.QueryRow(
		`SELECT optional_roster, forced_full, class, declared FROM review_scopes WHERE id = 1`,
	).Scan(&optVal, &forcedVal, &class, &declared); err != nil {
		t.Fatalf("read back the seeded scope: %v", err)
	}
	if optVal != "" || forcedVal != 0 {
		t.Errorf("seeded scope reads optional_roster=%q forced_full=%d, want \"\" and 0 — a pre-migration "+
			"round tagged nothing optional and forced nothing", optVal, forcedVal)
	}
	if class != "small" || !strings.Contains(declared, "internal/store/store.go") {
		t.Errorf("seeded scope changed: class=%q declared=%q — this is an ALTER TABLE ADD COLUMN, not a rebuild", class, declared)
	}
	var checkers int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM review_scope_checkers WHERE scope_id = 1`).Scan(&checkers); err != nil {
		t.Fatalf("count seeded checkers: %v", err)
	}
	if checkers != 3 {
		t.Errorf("seeded review_scope_checkers rows = %d, want 3 — the recorded roster must survive the migration", checkers)
	}

	// --- a column-absent INSERT still works --------------------------------
	if _, err := st.db.Exec(
		`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared)
		 VALUES (1, 0, 'docs-only', 'written by a caller that never heard of optional_roster', '2` + "\t" + `1` + "\t" + `README.md')`); err != nil {
		t.Fatalf("INSERT naming neither new column: %v — no existing writer may have to learn about them", err)
	}
	var fresh string
	var freshForced int
	if err := st.db.QueryRow(`SELECT optional_roster, forced_full FROM review_scopes WHERE id = 2`).Scan(&fresh, &freshForced); err != nil {
		t.Fatalf("read back the column-absent insert: %v", err)
	}
	if fresh != "" || freshForced != 0 {
		t.Errorf("a column-absent INSERT landed optional_roster=%q forced_full=%d, want \"\" and 0", fresh, freshForced)
	}

	// --- forced_full admits only 0/1 ---------------------------------------
	if _, err := st.db.Exec(
		`INSERT INTO review_scopes (task_id, stage_log_id, class, why, declared, forced_full)
		 VALUES (1, 0, 'small', 'bad flag', 'x', 2)`); err == nil {
		t.Error("forced_full accepted 2 — it is a flag, and the DB is the ultimate gate (store.go:36-43)")
	}

	// --- review_scope_checkers did NOT grow a tier column ------------------
	// The chosen approach stores only REQUIRED seats there, so the gates and
	// both fresh_reports triggers keep reading the same shape. A tier column
	// here is the rejected alternative — it would mean the triggers were
	// rebuilt to filter it, which is exactly the churn the design refused.
	ckCols := []string{}
	crows, err := st.db.Query(`SELECT name FROM pragma_table_info('review_scope_checkers')`)
	if err != nil {
		t.Fatalf("pragma_table_info(review_scope_checkers): %v", err)
	}
	for crows.Next() {
		var n string
		if err := crows.Scan(&n); err != nil {
			t.Fatalf("scan checker column: %v", err)
		}
		ckCols = append(ckCols, n)
	}
	if err := crows.Err(); err != nil {
		t.Fatalf("checker columns: %v", err)
	}
	sort.Strings(ckCols)
	if !strings.EqualFold(strings.Join(ckCols, ","), "checker,scope_id") {
		t.Errorf("review_scope_checkers columns = %v, want exactly [checker scope_id] — the required set "+
			"stays the one table every gate reads (0021_round_delta.sql:22-24); optionality is recorded on "+
			"review_scopes, not here", ckCols)
	}

	// --- the four review triggers survive untouched ------------------------
	wantTriggers := []string{
		"review_consolidations_fresh_reports", // 0015 -> 0024
		"review_decisions_fresh_reports",      // 0004 -> 0008 -> 0015 -> 0024
		"review_decisions_need_consolidation", // 0009 -> 0024
		"review_reports_need_drift_pass",      // 0006 -> 0024
	}
	trows, err := st.db.Query(
		`SELECT name FROM sqlite_master WHERE type = 'trigger' AND name IN (?, ?, ?, ?) ORDER BY name`,
		wantTriggers[0], wantTriggers[1], wantTriggers[2], wantTriggers[3])
	if err != nil {
		t.Fatalf("read review triggers: %v", err)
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
	if len(got) != len(wantTriggers) {
		t.Errorf("review triggers after migrating = %v, want all of %v — an ADD COLUMN migration drops "+
			"nothing; a missing trigger means the migration rebuilt a table and forgot the 0024 recreation "+
			"list", got, wantTriggers)
	}
}
