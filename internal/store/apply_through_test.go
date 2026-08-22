package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// This file exercises applyThrough, task 162's proposed replacement for the
// ~40-60 line hand-copied preamble duplicated across 8 migration test files
// (design_migration_test.go, refuter_migration_test.go,
// premortem_migration_test.go, round_metadata_migration_test.go — the
// name-bound dialect — and risk_class_migration_test.go,
// perf_indices_migration_test.go, repo_path_migration_test.go,
// optional_roster_migration_test.go — the content-bound dialect). Both
// dialects are exercised here as different closures over the SAME
// applyThrough signature, `func(name, body string) bool`, proving the
// collapse doesn't force one dialect on files that deliberately chose the
// other (risk_class_migration_test.go:63-64 explains why it chose content
// over name).
//
// applyThrough does not exist yet — this file does not compile until the
// green stage adds it.

// hasRiskClassColumn reports whether the tasks table at path has a
// risk_class column — the migration-0028 marker this file's tests use to
// prove applyThrough actually stopped where it was told to.
func hasRiskClassColumn(t *testing.T, path string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db at %s: %v", path, err)
	}
	defer db.Close()

	rows, err := db.Query(`PRAGMA table_info(tasks)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info(tasks): %v", err)
	}
	defer rows.Close()

	found := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info row: %v", err)
		}
		if name == "risk_class" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	return found
}

func TestApplyThroughNameBoundStopsBeforeNamedMigration(t *testing.T) {
	path := applyThrough(t, "name-bound.db", func(name, _ string) bool {
		return name >= "0028_risk_class.sql"
	})

	if hasRiskClassColumn(t, path) {
		t.Fatal("applyThrough with a name-bound stop at 0028_risk_class.sql left risk_class on tasks — " +
			"the stop file, and everything after it, must not have been applied")
	}

	// Confirm applyThrough did apply something before the boundary, not
	// nothing at all — schema_migrations and tasks must both already exist.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if n == 0 {
		t.Error("schema_migrations is empty after applyThrough — want every migration BEFORE the stop applied")
	}
	var unwanted int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version >= '0028_risk_class.sql'`).Scan(&unwanted); err != nil {
		t.Fatalf("count post-boundary schema_migrations: %v", err)
	}
	if unwanted != 0 {
		t.Errorf("schema_migrations contains %d version(s) at or after the stop, want 0", unwanted)
	}
}

func TestApplyThroughContentBoundStopsAtFirstMatchingMigration(t *testing.T) {
	path := applyThrough(t, "content-bound.db", func(_, body string) bool {
		return strings.Contains(body, "risk_class")
	})

	if hasRiskClassColumn(t, path) {
		t.Fatal("applyThrough with a content-bound stop on \"risk_class\" left risk_class on tasks — " +
			"the first migration whose BODY mentions it, and everything after, must not have been applied")
	}
}

// TestApplyThroughThenOpenForTestCompletesTheRest is the real integration
// point every one of the 8 existing preambles relies on: partial raw apply
// via applyThrough, then OpenForTest(path) (an EXISTING symbol) finishes the
// rest through the real migrate() — proving the two-phase handoff this task
// depends on actually works, not just that applyThrough stops where told.
func TestApplyThroughThenOpenForTestCompletesTheRest(t *testing.T) {
	path := applyThrough(t, "handoff.db", func(name, _ string) bool {
		return name >= "0028_risk_class.sql"
	})
	// Precondition: risk_class is ABSENT here, and present after OpenForTest below.
	if hasRiskClassColumn(t, path) {
		t.Fatal("precondition failed: risk_class already present before OpenForTest — applyThrough over-applied")
	}

	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("OpenForTest on an applyThrough-seeded db: %v", err)
	}
	defer st.Close()

	if !hasRiskClassColumn(t, path) {
		t.Fatal("risk_class still absent after OpenForTest — migrate() did not complete the boundary migration")
	}

	ctx := context.Background()
	task, err := st.CreateTask(ctx, "post-migration", "", "", "", "concurrent")
	if err != nil {
		t.Fatalf("CreateTask with a risk class on the migrated store: %v", err)
	}
	if task.RiskClass != "concurrent" {
		t.Errorf("RiskClass = %q, want %q", task.RiskClass, "concurrent")
	}
}
