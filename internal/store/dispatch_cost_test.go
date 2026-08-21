package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// These tests pin the store half of task 147: the dispatch row gains two
// nullable telemetry columns (tokens, duration_ms) written once, at the close,
// so a retro can answer "which seat earns its keep" from the store instead of
// from a session transcript.
//
// Written before the implementation, per the workflow. At the red stage they
// compiled against inert stubs (the struct fields and CloseDispatch's two new
// arguments existed and went nowhere) so that every assertion failed on the
// MISSING behaviour rather than on a compile error — a compile boundary would
// have proven the symbols absent and nothing about what they must do. Those
// stubs are gone; what follows now runs against the real columns.
//
// The one property that outranks the rest: NULL means NOT REPORTED and 0 means a
// genuine zero, and no read may conflate them. Acceptance criterion 2 (the sum
// covers only the rows that carried a value, and the reply says how many did
// not) is unimplementable the moment that distinction is lost.

// costPtr is an *int64 literal — the "reported" side of the absent-vs-zero
// distinction. costPtr(0) is a reported zero; a bare nil is an absence.
func costPtr(n int64) *int64 { return &n }

// TestCloseDispatchRecordsCost — acceptance criterion 1, store side: a close
// carrying both values stores them, and ListDispatches reads them back
// unchanged. Nothing is derived, rounded or normalised on the way through.
func TestCloseDispatchRecordsCost(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "review:refuter", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, costPtr(12345), costPtr(600000)); err != nil {
		t.Fatalf("close dispatch with cost: %v", err)
	}

	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListDispatches = %v, want 1 row", got)
	}
	d := got[0]
	if d.Tokens == nil || *d.Tokens != 12345 {
		t.Errorf("tokens = %v, want 12345 — the close recorded a value and the read must return it; "+
			"a nil here means the column does not exist or ListDispatches does not select it", d.Tokens)
	}
	if d.DurationMS == nil || *d.DurationMS != 600000 {
		t.Errorf("duration_ms = %v, want 600000", d.DurationMS)
	}
}

// TestCloseDispatchAbsentCostStaysNull — the other half of criterion 1: a close
// that reports nothing leaves both columns NULL. This is what makes
// tokens_missing countable at all; a close that quietly wrote 0 would make every
// unreported dispatch look like a free one.
func TestCloseDispatchAbsentCostStaysNull(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "investigate", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, nil, nil); err != nil {
		t.Fatalf("close dispatch without cost: %v", err)
	}

	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListDispatches = %v, want 1 row", got)
	}
	if got[0].Tokens != nil {
		t.Errorf("tokens = %v after a close that reported none, want nil — an unreported cost must not "+
			"materialise as a number", got[0].Tokens)
	}
	if got[0].DurationMS != nil {
		t.Errorf("duration_ms = %v after a close that reported none, want nil", got[0].DurationMS)
	}
}

// TestCloseDispatchZeroTokensIsRecordedNotAbsent is the single most important
// test in this task. tokens=0 and "no tokens reported" are DIFFERENT facts and
// the whole design rests on telling them apart: the totals block sums the
// reported rows and counts the unreported ones, so a zero read as an absence
// silently shrinks the denominator, and an absence read as a zero silently
// inflates the "we measured this" claim. Both directions are asserted here, on
// two rows of the same task, because either one alone passes under the wrong
// implementation (an int64-with-zero-default column passes the first; a
// pointer that never stores passes the second).
func TestCloseDispatchZeroTokensIsRecordedNotAbsent(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	reportedZero, err := st.OpenDispatch(ctx, 1, "seat-that-cost-nothing", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	notReported, err := st.OpenDispatch(ctx, 1, "seat-that-did-not-say", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}

	// A genuine zero: the harness reported, and the number it reported was 0.
	if err := st.CloseDispatch(ctx, reportedZero, costPtr(0), costPtr(0)); err != nil {
		t.Fatalf("close with a reported zero: %v", err)
	}
	// An absence: the harness reported nothing at all.
	if err := st.CloseDispatch(ctx, notReported, nil, nil); err != nil {
		t.Fatalf("close with no report: %v", err)
	}

	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	byID := map[int64]Dispatch{}
	for _, d := range got {
		byID[d.ID] = d
	}

	z, ok := byID[reportedZero]
	if !ok {
		t.Fatalf("dispatch %d missing from the read", reportedZero)
	}
	if z.Tokens == nil {
		t.Errorf("tokens = nil for a dispatch closed with tokens=0, want a non-nil 0. "+
			"A REPORTED ZERO IS NOT AN ABSENCE: it means the seat cost nothing and we know that, "+
			"and the totals block must count it as one of the rows it summed, not as one of the "+
			"rows that lacked a value (dispatch %d)", reportedZero)
	} else if *z.Tokens != 0 {
		t.Errorf("tokens = %d for a dispatch closed with tokens=0, want 0", *z.Tokens)
	}
	if z.DurationMS == nil || *z.DurationMS != 0 {
		t.Errorf("duration_ms = %v for a dispatch closed with duration_ms=0, want a non-nil 0", z.DurationMS)
	}

	a, ok := byID[notReported]
	if !ok {
		t.Fatalf("dispatch %d missing from the read", notReported)
	}
	if a.Tokens != nil {
		t.Errorf("tokens = %v for a dispatch closed WITHOUT tokens, want nil. "+
			"AN ABSENCE IS NOT A ZERO: reading it as 0 makes an unmeasured seat look free and "+
			"removes it from the tokens_missing count criterion 2 requires (dispatch %d)",
			a.Tokens, notReported)
	}
	if a.DurationMS != nil {
		t.Errorf("duration_ms = %v for a dispatch closed WITHOUT duration_ms, want nil", a.DurationMS)
	}
}

// TestCloseDispatchStaysOnceOnly — the close keeps its existing contract while
// gaining cost: the ended_at IS NULL guard still makes a second close a
// not-found, so the new arguments cannot become a back door for amending a
// recorded value. The first close's numbers must survive the attempt.
func TestCloseDispatchStaysOnceOnly(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "review:validity", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, costPtr(500), costPtr(1000)); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, costPtr(999999), costPtr(999999)); !errors.Is(err, ErrNotFound) {
		t.Errorf("second close: err = %v, want ErrNotFound — a closed dispatch is closed, and the cost "+
			"arguments must not turn the close into an upsert that can be re-run and double-counted", err)
	}

	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListDispatches = %v, want 1 row", got)
	}
	if got[0].Tokens == nil || *got[0].Tokens != 500 {
		t.Errorf("tokens = %v after a refused second close, want the first close's 500 intact", got[0].Tokens)
	}
	if got[0].DurationMS == nil || *got[0].DurationMS != 1000 {
		t.Errorf("duration_ms = %v after a refused second close, want the first close's 1000 intact", got[0].DurationMS)
	}
}

// TestRunningDispatchNeverCarriesCost — the close is the ONLY writer, so an open
// row is NULL on both columns by construction. That invariant is what lets the
// totals block explain a running-scoped read honestly ("these have not closed
// yet") instead of reporting it as missing data.
func TestRunningDispatchNeverCarriesCost(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "review:coverage", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}

	running, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchRunning})
	if err != nil {
		t.Fatalf("list running: %v", err)
	}
	if len(running) != 1 {
		t.Fatalf("running set = %v, want 1 row", running)
	}
	if running[0].Tokens != nil || running[0].DurationMS != nil {
		t.Errorf("an OPEN dispatch carries tokens=%v duration_ms=%v, want nil on both — OpenDispatch must "+
			"never write a cost; only the close reports one", running[0].Tokens, running[0].DurationMS)
	}

	// And the same row does carry one once it closes.
	if err := st.CloseDispatch(ctx, id, costPtr(77), costPtr(88)); err != nil {
		t.Fatalf("close dispatch: %v", err)
	}
	closed, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(closed) != 1 || closed[0].Tokens == nil || *closed[0].Tokens != 77 {
		t.Errorf("tokens after the close = %v, want 77 — the close is the writer",
			func() any {
				if len(closed) == 1 {
					return closed[0].Tokens
				}
				return closed
			}())
	}
}

// TestDispatchCostCheckRefusesNegative — the DB-level backstop. The tool screens
// a negative before it writes (that refusal is pinned in tests/), and the CHECK
// is the layer that holds when something reaches the column another way. Zero
// and NULL must both stay legal: they are the two meaningful values.
func TestDispatchCostCheckRefusesNegative(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "seat", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}

	// Legal values first, so a failure here reports "the column is missing"
	// rather than being mistaken for a working constraint.
	for _, legal := range []string{
		`UPDATE dispatches SET tokens = 0, duration_ms = 0 WHERE id = ?`,
		`UPDATE dispatches SET tokens = NULL, duration_ms = NULL WHERE id = ?`,
		`UPDATE dispatches SET tokens = 9223372036854775807 WHERE id = ?`,
	} {
		if _, err := st.db.ExecContext(ctx, legal, id); err != nil {
			t.Fatalf("%s: %v — tokens/duration_ms must exist as nullable INTEGER columns "+
				"(migration 0027) and must accept 0, NULL and a large count", legal, err)
		}
	}

	for _, col := range []string{"tokens", "duration_ms"} {
		_, err := st.db.ExecContext(ctx, `UPDATE dispatches SET `+col+` = -1 WHERE id = ?`, id)
		if err == nil {
			t.Errorf("UPDATE %s = -1 succeeded — a count cannot be negative, and the column needs a "+
				"CHECK (%s IS NULL OR %s >= 0) backstop under the tool's own screen", col, col, col)
			continue
		}
		if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
			t.Errorf("UPDATE %s = -1 failed with %v, want a CHECK constraint failure — a different error "+
				"means the write was refused for the wrong reason (a missing column, say), not by the backstop",
				col, err)
		}
	}
}

// TestListDispatchesStateModelSurvivesCostColumns — the three states stay derived
// from (ended_at, handle) and nothing else. Adding two columns to the table must
// not disturb the partition the dashboard renders, so this re-asserts it with
// costs present on the closed rows.
func TestListDispatchesStateModelSurvivesCostColumns(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	running, err := st.OpenDispatch(ctx, 1, "running-seat", "h-running")
	if err != nil {
		t.Fatalf("open running: %v", err)
	}
	parked, err := st.OpenDispatch(ctx, 1, "parked-seat", "h-parked")
	if err != nil {
		t.Fatalf("open parked: %v", err)
	}
	if err := st.CloseDispatch(ctx, parked, costPtr(10), costPtr(20)); err != nil {
		t.Fatalf("close parked: %v", err)
	}
	forgotten, err := st.OpenDispatch(ctx, 1, "forgotten-seat", "")
	if err != nil {
		t.Fatalf("open forgotten: %v", err)
	}
	if err := st.CloseDispatch(ctx, forgotten, costPtr(30), nil); err != nil {
		t.Fatalf("close forgotten: %v", err)
	}

	ids := func(ds []Dispatch) []int64 {
		out := []int64{}
		for _, d := range ds {
			out = append(out, d.ID)
		}
		return out
	}

	gotRunning, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchRunning})
	if err != nil {
		t.Fatalf("list running: %v", err)
	}
	if got := ids(gotRunning); len(got) != 1 || got[0] != running {
		t.Errorf("running set = %v, want just %d — a cost column must not enter the state derivation", got, running)
	}
	gotParked, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchParked})
	if err != nil {
		t.Fatalf("list parked: %v", err)
	}
	if got := ids(gotParked); len(got) != 1 || got[0] != parked {
		t.Errorf("parked set = %v, want just %d", got, parked)
	}
	gotAll, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: DispatchAll})
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if got := ids(gotAll); len(got) != 3 {
		t.Errorf("all set = %v, want all three", got)
	}
	// The forgotten row reported tokens but not duration: the two columns are
	// independent, and one being absent must not blank the other.
	for _, d := range gotAll {
		if d.ID != forgotten {
			continue
		}
		if d.Tokens == nil || *d.Tokens != 30 {
			t.Errorf("forgotten row tokens = %v, want 30", d.Tokens)
		}
		if d.DurationMS != nil {
			t.Errorf("forgotten row duration_ms = %v, want nil — it was closed reporting tokens only", d.DurationMS)
		}
	}
}

// TestDispatchCostMigrationLeavesExistingRowsNull — acceptance criterion 3. The
// migration is additive over a POPULATED dispatches table: every pre-existing
// row must come out NULL on both columns, because none of them ever reported a
// cost, and the three states must still partition exactly as they did.
//
// The pre-migration schema is rebuilt from the real migration files selected BY
// CONTENT rather than by number, following repo_path_migration_test.go — so this
// test does not have to know that the new file is 0027, and a parallel lane
// landing its own migration first cannot break it.
func TestDispatchCostMigrationLeavesExistingRowsNull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-cost.db")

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
		// duration_ms appears in no other migration, so it identifies this task's
		// file without naming its number.
		if strings.Contains(string(body), "duration_ms") {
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

	if _, err := db.Exec(
		`INSERT INTO tasks (subject, status, stage, branch, worktree_path) VALUES ('cost', 'in_progress', 'plan', '', '')`,
	); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	// One row of each state, all predating the columns.
	seed := []struct {
		label, handle string
		closed        bool
	}{
		{label: "investigate", handle: "", closed: false},     // running
		{label: "review:security", handle: "h", closed: true}, // parked
		{label: "consolidator", handle: "", closed: true},     // forgotten
	}
	for _, s := range seed {
		var handle any
		if s.handle != "" {
			handle = s.handle
		}
		var ended any
		if s.closed {
			ended = "2026-08-19 10:00:00"
		}
		if _, err := db.Exec(
			`INSERT INTO dispatches (task_id, label, handle, ended_at) VALUES (1, ?, ?, ?)`,
			s.label, handle, ended); err != nil {
			t.Fatalf("seed dispatch %q: %v", s.label, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies the migration under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-cost db: %v", err)
	}
	defer st.Close()

	if len(skipped) == 0 {
		t.Errorf("no migration adds dispatches.tokens / dispatches.duration_ms yet (applied all of %v). "+
			"Acceptance criterion 3 needs an ADDITIVE migration — ALTER TABLE dispatches ADD COLUMN, the "+
			"house style 0022 used on this very table", files)
	}

	type column struct {
		typ     string
		notNull bool
		dflt    sql.NullString
	}
	cols := map[string]column{}
	rows, err := st.db.Query(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('dispatches')`)
	if err != nil {
		t.Fatalf("pragma_table_info(dispatches): %v", err)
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

	for _, name := range []string{"tokens", "duration_ms"} {
		col, present := cols[name]
		if !present {
			names := make([]string, 0, len(cols))
			for n := range cols {
				names = append(names, n)
			}
			sort.Strings(names)
			t.Fatalf("dispatches has no %s column after migrating (columns: %v)", name, names)
		}
		if !strings.EqualFold(col.typ, "INTEGER") {
			t.Errorf("dispatches.%s type = %q, want INTEGER — it is a count", name, col.typ)
		}
		if col.notNull {
			t.Errorf("dispatches.%s is NOT NULL — it must be nullable, because NULL is the value that "+
				"means \"not reported\" and every pre-existing row has to be able to hold it", name)
		}
		if col.dflt.Valid {
			t.Errorf("dispatches.%s has a default of %q — it must have NONE. A DEFAULT 0 would turn every "+
				"row that never reported a cost into a reported zero, which is exactly the conflation "+
				"criterion 2 forbids", name, col.dflt.String)
		}
	}

	// Every pre-existing row reads NULL on both.
	var withValues int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM dispatches WHERE tokens IS NOT NULL OR duration_ms IS NOT NULL`,
	).Scan(&withValues); err != nil {
		t.Fatalf("count populated rows: %v", err)
	}
	if withValues != 0 {
		t.Errorf("%d pre-existing dispatch row(s) came out of the migration with a cost — none of them ever "+
			"reported one, so all three must be NULL on both columns", withValues)
	}

	// And the state partition is untouched: 1 running, 1 parked, 3 total.
	ctx := context.Background()
	for _, tc := range []struct {
		state string
		want  int
	}{
		{DispatchRunning, 1},
		{DispatchParked, 1},
		{DispatchAll, 3},
	} {
		got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: tc.state})
		if err != nil {
			t.Fatalf("list %s: %v", tc.state, err)
		}
		if len(got) != tc.want {
			t.Errorf("after the migration, %s set has %d row(s), want %d — an ADD COLUMN must not disturb "+
				"the (ended_at, handle) derivation", tc.state, len(got), tc.want)
		}
	}
}
