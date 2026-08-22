package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestPerfIndicesMigrationAddsIndices pins task 153's additive migration: nine
// CREATE INDEX statements over the task_id-keyed history tables that every gate
// expression and every dashboard poll scans in full today. The task's design
// evidence ran EXPLAIN QUERY PLAN against a copy of the live store (11 MB, ~600
// stage_log rows) and found every one of these nine tables producing a bare
// "SEARCH <table>" or "SCAN <table>" — no "USING INDEX" clause anywhere except
// the two pre-existing UNIQUE indices (brief_addenda, review_reports) — on the
// exact expression repeated ~11 times across the trigger bodies and the Go call
// sites: `SELECT COALESCE(MAX(id),0) FROM stage_log WHERE task_id=?` and its
// siblings on drift_checks/verify_runs/premortems/review_scopes/dispatches/
// findings/review_decisions/review_consolidations.
//
// Additive only — nine bare CREATE INDEX statements, no ALTER, no rebuild — so
// none of 0005's rebuild hazards apply. That is asserted here too, not just
// claimed: a full round-trip through AdvanceStage/RecordDrift/RecordVerify/
// RecordReview/RecordConsolidation/CloseReview/UpdateTask(completed) proves
// every trigger this migration's neighborhood touches (tasks_review_gate,
// tasks_completion_drift_gate, tasks_completion_verify_gate,
// review_decisions_fresh_reports, review_decisions_need_consolidation,
// review_decisions_need_drift_pass, review_decisions_need_verify,
// review_decisions_current_round) is still armed post-migration, plus the
// negative case (a never-shipped task must still be refused completion).
func TestPerfIndicesMigrationAddsIndices(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-perf-indices.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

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
		// idx_stage_log_task_id appears in no other migration, so it identifies
		// this task's file without naming its number.
		if strings.Contains(string(body), "idx_stage_log_task_id") {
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

	// The nine tables the migration indexes, and the index name each gets.
	wantIndex := map[string]string{
		"stage_log":             "idx_stage_log_task_id",
		"findings":              "idx_findings_task_id",
		"review_scopes":         "idx_review_scopes_task_id",
		"drift_checks":          "idx_drift_checks_task_id",
		"verify_runs":           "idx_verify_runs_task_id",
		"premortems":            "idx_premortems_task_id",
		"dispatches":            "idx_dispatches_task_id",
		"review_decisions":      "idx_review_decisions_task_id",
		"review_consolidations": "idx_review_consolidations_task_id",
	}

	indexNames := func(q interface {
		Query(query string, args ...any) (*sql.Rows, error)
	}, table string) map[string]bool {
		t.Helper()
		rows, err := q.Query(`SELECT name FROM pragma_index_list(?)`, table)
		if err != nil {
			t.Fatalf("pragma_index_list(%s): %v", table, err)
		}
		defer rows.Close()
		names := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan index_list(%s): %v", table, err)
			}
			names[name] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("index_list(%s) rows: %v", table, err)
		}
		return names
	}

	// indexColumns returns an index's key columns in left-to-right order —
	// the CHECK indexNames() above cannot do: a same-named index with a
	// reordered or truncated column list satisfies indexNames() (the name
	// exists) while silently failing to serve the query it was created for.
	// Seven of the nine indices here are COMPOSITE and order-sensitive: id
	// (or stage_log_id then id) has to be the TRAILING column for MAX(id)/
	// ORDER BY id to be satisfied from the index alone, and task_id (then
	// stage_log_id) has to LEAD for the equality-prefix search the WHERE
	// clause performs. pragma_index_info — NOT pragma_index_xinfo — lists
	// exactly the columns that are part of the index's key, in seqno order;
	// pragma_index_xinfo additionally appends the table's rowid as a
	// trailing row whose `name` is NULL, which breaks a plain
	// `var name string; rows.Scan(&name)` with a NULL-into-non-pointer
	// scan error, so index_info is the one to use here.
	indexColumns := func(q interface {
		Query(query string, args ...any) (*sql.Rows, error)
	}, indexName string) []string {
		t.Helper()
		rows, err := q.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, indexName)
		if err != nil {
			t.Fatalf("pragma_index_info(%s): %v", indexName, err)
		}
		defer rows.Close()
		var cols []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan index_info(%s): %v", indexName, err)
			}
			cols = append(cols, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("index_info(%s) rows: %v", indexName, err)
		}
		return cols
	}

	// Pre-migration baseline: none of the nine indices exist on the raw,
	// not-yet-fully-migrated db. This holds on any pre-0032 store, so it
	// passes whether or not 0032 itself exists yet — it only guards against
	// seed contamination, not against the migration being present.
	for table, idx := range wantIndex {
		if indexNames(db, table)[idx] {
			t.Fatalf("%s already has index %s before migration 0032 ran — seed contamination", table, idx)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies every migration not yet recorded — 0032 among them, once it
	// exists — the migration under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-perf-indices db: %v", err)
	}
	defer st.Close()

	if len(skipped) == 0 {
		t.Fatalf("no migration adds the nine perf indices yet (applied all of %v). Task 153's design calls for "+
			"an additive 0032_perf_indices.sql with nine CREATE INDEX statements over stage_log/findings/"+
			"review_scopes/drift_checks/verify_runs/premortems/dispatches/review_decisions/review_consolidations "+
			"— see the task's design evidence for the exact statements and the EXPLAIN QUERY PLAN before/after "+
			"that justifies them", files)
	}
	if len(skipped) != 1 {
		t.Fatalf("expected exactly one migration file to add the perf indices, found %v", skipped)
	}

	for table, idx := range wantIndex {
		if !indexNames(st.db, table)[idx] {
			t.Errorf("%s has no index %s after migration 0032 — want the additive CREATE INDEX from task 153's design", table, idx)
		}
	}

	// The name existing is not enough: round 1's review (validity, reproduced
	// by mutation) found a gap here — a same-named index with a reordered or
	// truncated column list passes every assertion above while silently
	// failing to serve the query it was created for. Seven of the nine
	// indices are composite; the other two (idx_findings_task_id,
	// idx_dispatches_task_id) are single-column, where the name check above
	// already fully pins the shape.
	wantColumns := map[string][]string{
		"idx_stage_log_task_id":             {"task_id", "id"},
		"idx_review_scopes_task_id":         {"task_id", "id"},
		"idx_drift_checks_task_id":          {"task_id", "stage_log_id", "id"},
		"idx_verify_runs_task_id":           {"task_id", "stage_log_id", "id"},
		"idx_premortems_task_id":            {"task_id", "stage_log_id", "id"},
		"idx_review_decisions_task_id":      {"task_id", "id"},
		"idx_review_consolidations_task_id": {"task_id", "id"},
	}
	for idx, want := range wantColumns {
		got := indexColumns(st.db, idx)
		if !slices.Equal(got, want) {
			t.Errorf("index %s has columns %v, want %v in this exact order — a reordered or truncated composite "+
				"index satisfies the name-only check above but cannot serve the MAX(id)/ORDER BY id/equality-"+
				"prefix query it exists for (task 153's design)", idx, got, want)
		}
	}

	// Nothing else changed: prove the migration is additive-only by round-
	// tripping a task through every gate its neighborhood touches. If 0032
	// had (wrongly) rebuilt any of these tables the way 0005/0015/0024 do for
	// a CHECK change, this is exactly the kind of round-trip that would catch
	// a silently-dropped trigger the way TestDesignMigrationGrandfathersExistingData's
	// tail catches it for tasks_review_gate.
	fresh, err := st.CreateTask(ctx, "post-0032 round trip", "criteria: nothing", "", "", "")
	if err != nil {
		t.Fatalf("create task post-migration: %v", err)
	}
	if _, err := st.StartLane(ctx, fresh.ID, "mago/fresh-0032", filepath.Join(t.TempDir(), "lane-fresh"), ""); err != nil {
		t.Fatalf("start lane post-migration: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, fresh.ID, "design", "investigation"); err != nil {
		t.Fatalf("plan -> design post-migration: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, fresh.ID, "red", "failing test output"); err != nil {
		t.Fatalf("design -> red post-migration: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, fresh.ID, "green", "passing test output"); err != nil {
		t.Fatalf("red -> green post-migration: %v", err)
	}
	if _, err := st.RecordDrift(ctx, fresh.ID, "pass", "no drift"); err != nil {
		t.Fatalf("record drift post-migration: %v — review_reports_need_drift_pass must still be satisfiable", err)
	}
	if _, err := st.RecordVerify(ctx, fresh.ID, "static", "ran it", "none", "pass"); err != nil {
		t.Fatalf("record verify post-migration: %v", err)
	}
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, fresh.ID, c, "pass", "no findings"); err != nil {
			t.Fatalf("record review %s post-migration: %v — review_reports_need_drift_pass must still be armed", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, fresh.ID, "ship", "clean round"); err != nil {
		t.Fatalf("record consolidation post-migration: %v — review_consolidations_fresh_reports must still be armed", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, fresh.ID, "ship", "", RoundMeta{}); err != nil {
		t.Fatalf("close review (ship) post-migration: %v — every review_decisions trigger must still be armed", err)
	}
	status := "completed"
	if _, err := st.UpdateTask(ctx, fresh.ID, nil, &status, nil, nil); err != nil {
		t.Fatalf("complete task post-migration: %v — tasks_review_gate must still accept a legitimate ship", err)
	}

	// The negative case: a never-shipped task must still be REFUSED completion
	// — proves tasks_review_gate (and its drift/verify siblings) are still
	// armed, not merely bypassed by coincidence in the happy path above.
	bare, err := st.CreateTask(ctx, "never shipped", "", "", "", "")
	if err != nil {
		t.Fatalf("create bare task: %v", err)
	}
	if _, err := st.StartLane(ctx, bare.ID, "mago/bare-0032", filepath.Join(t.TempDir(), "lane-bare"), ""); err != nil {
		t.Fatalf("start bare lane: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, bare.ID, "design", "investigation"); err != nil {
		t.Fatalf("bare plan -> design: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, bare.ID, "red", "FAIL"); err != nil {
		t.Fatalf("bare design -> red: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, bare.ID, "green", "PASS"); err != nil {
		t.Fatalf("bare red -> green: %v", err)
	}
	// Any of tasks_review_gate / tasks_completion_drift_gate /
	// tasks_completion_verify_gate refusing is proof the trigger set survived
	// — this negative case does not pin WHICH one fires first (that ordering
	// is untouched by an index-only migration and is not this task's concern),
	// only that completion is refused at all.
	bareStatus := "completed"
	if _, err := st.UpdateTask(ctx, bare.ID, nil, &bareStatus, nil, nil); err == nil || !strings.Contains(err.Error(), "gate") {
		t.Errorf("completing a never-shipped task after migration 0032: err = %v, want a gate refusal — "+
			"an additive migration must not have silently disarmed tasks_review_gate/its drift/verify siblings", err)
	}
}
