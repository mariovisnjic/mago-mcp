package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// This file is task 162's (store-authoring-collapse) shared test-fixture
// infrastructure: the base store constructor every fixture in this package
// eventually calls, the parameterized task fixture family that replaces four
// near-identical hand-rolled constructors, and the migration-preamble
// collapse the 8 migration test files' ~40-60 line hand-copied boilerplate
// shared. Nothing here changes what any existing test asserts — every symbol
// is either a straight extraction of a body that was already duplicated, or a
// generalisation proven byte-for-byte equivalent to what it replaces by the
// tests in fixture_family_test.go / apply_through_test.go.

// newStore opens a fresh OpenForTest store at a t.TempDir() path and
// registers its cleanup — the "open a store, nothing else" constructor every
// other fixture in this file (and, before this task, newNameStore and
// newRepoStore independently) built by hand.
func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// taskFixtureOpts parameterizes newTaskFixture: Subject names the task
// ("" defaults to a generic subject), RiskClass classifies it at create
// ("" is unset, like every task before migration 0028), StopAt says how far
// to build the task ("created" — CreateTask only, no lane, no stage advance;
// "lane" — StartLane too, still at 'plan'; "green" — advanced through
// design/red/green and given a drift check), and Drift is the verdict that
// drift check records when StopAt is "green" ("" defaults to "pass").
//
// StopAt and RiskClass are INDEPENDENT, deliberately: a risk-classed task
// built with StopAt:"lane" stops at 'lane' exactly like an unclassed one —
// classedTask (riskclass_test.go) exists specifically to test the
// design-advance gate BEFORE any advance, and a StopAt silently inferred from
// RiskClass being set would make that fixture unbuildable through this
// family. TestNewTaskFixtureStopAtLaneMatchesClassedTaskExactly pins this.
type taskFixtureOpts struct {
	Subject   string
	RiskClass string
	StopAt    string
	Drift     string
}

// newTaskFixture opens a store (via newStore) and builds ONE task (id 1) to
// the point opts.StopAt names, returning the store and a background context.
// It is the base every one of scopedGreenTask, classedTask, dispatchTaskStore
// and mutationHostStore is now implemented in terms of — each was, before
// this task, a hand-rolled copy of some prefix of this same sequence
// (CreateTask -> StartLane -> design/red/green -> RecordDrift).
func newTaskFixture(t *testing.T, opts taskFixtureOpts) (*Store, context.Context) {
	t.Helper()
	st := newStore(t)
	ctx := context.Background()

	subject := opts.Subject
	if subject == "" {
		subject = "fixture task"
	}
	if _, err := st.CreateTask(ctx, subject, "", "", "", opts.RiskClass); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if opts.StopAt == "" || opts.StopAt == "created" {
		return st, ctx
	}

	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	if opts.StopAt == "lane" {
		return st, ctx
	}

	for _, stage := range []string{"design", "red", "green"} {
		if _, err := st.AdvanceStage(ctx, 1, stage, "evidence: "+stage); err != nil {
			t.Fatalf("advance %s: %v", stage, err)
		}
	}
	driftVerdict := opts.Drift
	if driftVerdict == "" {
		driftVerdict = "pass"
	}
	if _, err := st.RecordDrift(ctx, 1, driftVerdict, "no drift"); err != nil {
		t.Fatalf("record drift: %v", err)
	}
	return st, ctx
}

// applyThrough opens a fresh sqlite file at filepath.Join(t.TempDir(), dbName)
// and applies every embedded migration (migrationsFS, the same set migrate()
// applies in production) in filename order, up to but NOT including the
// first file for which stop(name, body) returns true — then closes its own
// handle and returns the path.
//
// It is the shared body of the ~40-60 line hand-copied preamble each of the 8
// migration test files carried: read the migrations dir, bootstrap
// schema_migrations, apply files in order, record each one — parameterized
// only by WHERE to stop, so a name-bound test (e.g.
// `name >= "0028_risk_class.sql"`) and a content-bound one (e.g.
// `strings.Contains(body, "risk_class")`) share one implementation. Reading
// migrationsFS rather than the filesystem means this runs the same regardless
// of the test binary's working directory.
//
// The returned path is ready for a raw *sql.DB to seed pre-migration rows
// (as every migration test does), or for OpenForTest to complete the rest.
func applyThrough(t *testing.T, dbName string, stop func(name, body string) bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), dbName)

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db at %s: %v", path, err)
	}
	defer db.Close()

	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}

	for _, name := range files {
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if stop(name, string(body)) {
			break
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}

	return path
}

// migrationsMatching returns the sorted names of every embedded migration
// file for which match(name, body) returns true. It is NOT part of
// applyThrough's own job (which only needs to know WHERE to stop) — it is
// what the four content-bound migration tests use, independently, to prove
// (and count) which migration actually introduces the feature under test, the
// same "RED today, GREEN once implemented" sanity check their preambles ran
// by hand before this task collapsed the apply loop into applyThrough.
func migrationsMatching(t *testing.T, match func(name, body string) bool) []string {
	t.Helper()
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if match(e.Name(), string(body)) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// --- the genuinely distinct higher-order fixtures (criterion 2) -----------
//
// These build on scopedGreenTask (scope_test.go, itself now implemented in
// terms of newTaskFixture) rather than newTaskFixture directly: each adds a
// review-round shape newTaskFixture's linear StopAt progression has no slot
// for, which is exactly why they are "genuinely distinct" rather than folded
// into the family above. Moved here UNCHANGED except for that underlying
// call, per the design evidence.

// revisedTask returns a task standing at green whose round 1 just closed
// 'revise' — the exact between-rounds state the pre-mortem gate arms in. The
// head has NOT moved: a revise close writes no stage_log row, which is what
// makes the window head-stable. (premortem_gate_test.go)
func revisedTask(t *testing.T) (*Store, context.Context) {
	t.Helper()
	st := scopedGreenTask(t)
	ctx := context.Background()
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round as revise: %v", err)
	}
	return st, ctx
}

// twiceRevisedAtOneHead is the fixture task 142 round 2's tests turn on:
// round 1 closes revise, its pre-mortem lands, and then round 2 ALSO closes
// revise without any stage move — the shape a revise whose fix needed no code
// change produces. Returns the head both revises share. (premortem_round_test.go)
func twiceRevisedAtOneHead(t *testing.T) (*Store, context.Context, int64) {
	t.Helper()
	st, ctx := revisedTask(t) // round 1 closed revise
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	insertPremortem(t, st, ctx, "fail") // round 1's pre-mortem: round 2, this head

	// Round 2 runs and closes revise at the SAME head — no advance, because the
	// fix it asked for needed no code change.
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round 2 as revise: %v", err)
	}

	after, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if after != head {
		t.Fatalf("the head moved across two revise closes (%d -> %d) — this fixture exists because it does "+
			"NOT, and with a moved head every assertion in this file tests the already-covered case", head, after)
	}
	var decisions int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM review_decisions WHERE task_id = 1`).Scan(&decisions); err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	if decisions != 2 {
		t.Fatalf("review_decisions = %d, want 2 — the fixture needs two revise closes on the record", decisions)
	}
	return st, ctx, head
}

// revisedWithPremortem is the collision fixture: round 1 closed revise, and
// one pre-mortem sits at (round 2, head H) — the same key round 2's roster
// reports use, since nothing has advanced. (premortem_isolation_test.go)
func revisedWithPremortem(t *testing.T, verdict string) (*Store, context.Context) {
	t.Helper()
	st, ctx := revisedTask(t)
	insertPremortem(t, st, ctx, verdict)
	return st, ctx
}

// revisedRoundCoverageFailed builds a task whose round 1 is fully satisfied
// and closed REVISE, with COVERAGE returning fail — the state that must carry
// the coverage seat forward into round 2 (criterion 11). Sibling of
// revisedRound (round_guard_test.go), which closes all-pass. (scope_delta_test.go)
func revisedRoundCoverageFailed(t *testing.T) *Store {
	t.Helper()
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	if _, _, err := st.RecordReview(ctx, 1, "security", "pass", "no findings"); err != nil {
		t.Fatalf("security report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "validity", "pass", "no findings"); err != nil {
		t.Fatalf("validity report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "fail", "criterion 3 uncovered"); err != nil {
		t.Fatalf("coverage report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "refuter", "pass", "tried and could not"); err != nil {
		t.Fatalf("refuter report: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "coverage failed — fix and re-review"); err != nil {
		t.Fatalf("consolidation: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "close criterion 3", RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
	return st
}
