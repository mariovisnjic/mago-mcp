package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// These tests define task 86's mutation-run record: its own table, mirroring
// the store idioms findings.go + verify.go already settle. A mutation run is a
// recorded OBSERVATION about test strength (like a verify run), keyed on the
// ROUND it was observed in (unlike verify, which is head-pinned) — so the
// regression question "which mutations changed verdict between rounds?" is a
// query. No gate consults it (criterion 3), so it borrows verify's recording
// posture and findings' storage posture: Valid/IsValid vocab mirroring a CHECK,
// a manifest twin with no Freshness, RecordMutationRun with no status guard.

// mutationHostStore opens a store with one task (id 1) for the FK — a mutation
// run REFERENCES tasks(id), and nothing else about the task's state matters:
// RecordMutationRun mirrors RecordFinding/CloseDispatch and takes a task in any
// status.
func mutationHostStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.CreateTask(context.Background(), "mutation host", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	return st
}

// TestMutationVerdictsMirrorTheCheck is C1's characterization half: the Go
// vocabulary and the table's CHECK are the same set, proven from both sides —
// the shape TestVerifyTierCheckConstraint has for tiers. Every legal verdict is
// IsValid and inserts through RecordMutationRun; an off-list value is neither,
// and the CHECK refuses it straight past the app layer. The first insert also
// pins the full round-trip: every column criterion 1 names is written and read
// back.
func TestMutationVerdictsMirrorTheCheck(t *testing.T) {
	st := mutationHostStore(t)
	ctx := context.Background()

	first, err := st.RecordMutationRun(ctx, 1, 2, "M5",
		"internal/store/findings.go:294", "deleted the required-round guard", "caught",
		"FAIL: TestRequiredItemsAreCheckableOffByTheNextRound")
	if err != nil {
		t.Fatalf("RecordMutationRun: %v", err)
	}
	if first.TaskID != 1 || first.Round != 2 || first.Mutant != "M5" ||
		first.Location != "internal/store/findings.go:294" ||
		first.Edit != "deleted the required-round guard" || first.Verdict != "caught" ||
		first.Evidence != "FAIL: TestRequiredItemsAreCheckableOffByTheNextRound" {
		t.Errorf("recorded run = %+v, want every column read back verbatim (criterion 1: the task, the round, "+
			"the mutant, the location, the edit, the verdict and the observed evidence)", first)
	}
	if first.ID == 0 || first.CreatedAt == "" {
		t.Errorf("recorded run has id=%d created_at=%q, want a non-zero id and a stored timestamp",
			first.ID, first.CreatedAt)
	}

	// Each legal verdict is IsValid and inserts.
	for _, v := range ValidMutationVerdicts {
		if !IsValidMutationVerdict(v) {
			t.Errorf("IsValidMutationVerdict(%q) = false, want true — the vocabulary mirrors the CHECK", v)
		}
		if _, err := st.RecordMutationRun(ctx, 1, 1, "M-"+v, "loc", "edit", v, "ev: "+v); err != nil {
			t.Fatalf("RecordMutationRun(verdict=%q): %v — every legal verdict must insert", v, err)
		}
	}

	// Off-list values are neither IsValid ...
	for _, v := range []string{"", "killed", "pass", "CAUGHT", "survive", "timedout"} {
		if IsValidMutationVerdict(v) {
			t.Errorf("IsValidMutationVerdict(%q) = true, want false", v)
		}
	}
	// ... nor accepted by the CHECK, straight past the app layer (the
	// TestVerifyTierCheckConstraint pattern).
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO mutation_runs (task_id, round, mutant, location, edit, verdict, evidence)
		 VALUES (1, 1, 'M', 'l', 'e', 'bogus', 'ev')`); err == nil {
		t.Fatalf("insert with an unknown verdict should be refused by the CHECK constraint")
	}
	// round > 0 is a CHECK too — round is the regression axis, provenance that
	// cannot be 0.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO mutation_runs (task_id, round, mutant, location, edit, verdict, evidence)
		 VALUES (1, 0, 'M', 'l', 'e', 'caught', 'ev')`); err == nil {
		t.Fatalf("insert with round 0 should be refused by the CHECK (round > 0)")
	}
}

// TestNoTriggerReferencesMutationRuns is C3's schema assertion: criterion 3
// forbids gating on a mutation run, so 0023 adds NO trigger and no existing
// trigger may name the table — the posture 0020_findings.sql:29-33 states for
// findings. The table has to exist first, or the negative below holds
// vacuously.
func TestNoTriggerReferencesMutationRuns(t *testing.T) {
	st := mutationHostStore(t)
	ctx := context.Background()

	var name string
	if err := st.db.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'mutation_runs'`).Scan(&name); err != nil {
		t.Fatalf("mutation_runs table not in the schema: %v — 0023 must CREATE it, or the no-trigger "+
			"assertion below holds for the wrong reason", err)
	}

	rows, err := st.db.QueryContext(ctx,
		`SELECT name, COALESCE(sql, '') FROM sqlite_master WHERE type = 'trigger'`)
	if err != nil {
		t.Fatalf("read triggers: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var trig, sql string
		if err := rows.Scan(&trig, &sql); err != nil {
			t.Fatalf("scan trigger: %v", err)
		}
		if strings.Contains(sql, "mutation_runs") {
			t.Errorf("trigger %q references mutation_runs:\n%s\n"+
				"criterion 3 forbids gating on a mutation run — a survivor records evidence and must never abort "+
				"a write, so no trigger anywhere may name the table (0020_findings.sql:29-33 is the precedent)", trig, sql)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate triggers: %v", err)
	}
}
