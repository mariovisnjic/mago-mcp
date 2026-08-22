package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Task 94's guard on the advisory-ReadOnly trap. Written before the
// implementation, per the workflow.
//
// WHY THIS IS A SOURCE-LEVEL TEST AND NOT A BEHAVIOURAL ONE.
//
// sql.TxOptions{ReadOnly: true} is purely ADVISORY with modernc.org/sqlite.
// Verified live during the investigation, every step returning nil:
//
//	BeginTx(ReadOnly:true) err: nil / SELECT inside err: nil /
//	INSERT inside err: nil / Commit err: nil
//	-> rows actually written inside the 'read-only' tx: 1
//
// The driver's only use of the flag is to SKIP the IMMEDIATE keyword
// (tx.go:23). Nothing stops a write. So if a future change adds a write inside
// one of the read-only functions, that function silently reverts to the
// deferred read-then-write shape this task exists to remove — with no compile
// error, no runtime error, and no behavioural test that could notice. A
// behavioural test cannot pin this invariant, because the runtime does not
// enforce it. Reading the source does.

// readOnlyTxFuncs are the nine functions that must hold a READ-ONLY
// transaction (task 94 added the original eight; task 86 added the two
// mutation_runs section readers; task 157 added task_list's own bounded/paged
// reader — eleven in total. Task 165 then deleted two of task 94's original
// eight, ReviewLogManifest and ReportsHeadAt, as dead surface with no caller
// left outside their own tests, leaving nine). Keyed by NAME, deliberately not
// by file:line: the fix edits every one of these lines (and anchors.go gains a
// "database/sql" import that shifts the rest of its file), so a line-keyed
// assertion would break on the very change it is meant to check.
var readOnlyTxFuncs = []string{
	"ReadAnchors",              // anchors.go   — the task_read hot path
	"ListFindings",             // findings.go
	"ListFindingsManifest",     // manifest.go
	"ListMutationRunsManifest", // manifest.go  — task 86's mutation_runs section (manifest)
	"ShipCurrent",              // review.go
	"ReviewLog",                // review.go    — on the dashboard's 2s poll path
	"RequiredRosterCurrent",    // scope.go     — on the dashboard's 2s poll path
	"ListMutationRuns",         // mutation.go  — task 86's mutation_runs section (verbatim)
	"ListTasksFiltered",        // store.go     — task 157's bounded/paged task_list read
}

// writeSQL matches a SQL statement that MUTATES. The patterns are anchored on
// statement shape rather than the bare keyword so that prose in a string
// literal ("no updates pending") cannot masquerade as a write. Every form the
// package actually uses is covered — including `INSERT ... ON CONFLICT DO
// UPDATE SET` (caught by INSERT INTO) and `UPDATE tasks SET ` + a joined
// clause list (the literal still carries "UPDATE tasks SET").
var writeSQL = regexp.MustCompile(`INSERT\s+INTO|UPDATE\s+\w+\s+SET|DELETE\s+FROM`)

// storeFuncs parses the package's own non-test sources and returns its
// top-level functions and methods by name.
func storeFuncs(t *testing.T) (*token.FileSet, map[string]*ast.FuncDecl) {
	t.Helper()

	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parse package source: %v", err)
	}
	pkg, ok := pkgs["store"]
	if !ok {
		t.Fatalf("package store not found in parsed dir; got %v", slices.Sorted(maps.Keys(pkgs)))
	}

	funcs := map[string]*ast.FuncDecl{}
	for _, file := range pkg.Files {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			funcs[fd.Name.Name] = fd
		}
	}
	if len(funcs) == 0 {
		t.Fatal("parsed no functions — the detector would be vacuous")
	}
	return fset, funcs
}

// beginTxReadOnly reports whether fd contains a BeginTx call whose options
// argument is &sql.TxOptions{... ReadOnly: true ...}, and whether it contains a
// BeginTx call at all.
func beginTxReadOnly(fd *ast.FuncDecl) (hasBeginTx, readOnly bool) {
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "BeginTx" || len(call.Args) < 2 {
			return true
		}
		hasBeginTx = true

		// &sql.TxOptions{...}
		unary, ok := call.Args[1].(*ast.UnaryExpr)
		if !ok || unary.Op != token.AND {
			return true
		}
		lit, ok := unary.X.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || key.Name != "ReadOnly" {
				continue
			}
			if val, ok := kv.Value.(*ast.Ident); ok && val.Name == "true" {
				readOnly = true
			}
		}
		return true
	})
	return hasBeginTx, readOnly
}

// mutatingSQL returns the write statements found in fd's own string literals.
//
// LIMITATION, stated so nobody mistakes its reach: this inspects the function's
// OWN body only. Most reads in this package happen inside in-transaction
// helpers that take a *sql.Tx, so a write introduced through a NEW helper call
// would not be seen here. It catches the overwhelmingly likely form — SQL
// written inline, the way every existing site in this package writes it.
func mutatingSQL(fd *ast.FuncDecl) []string {
	var found []string
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		if m := writeSQL.FindString(strings.ToUpper(lit.Value)); m != "" {
			found = append(found, m)
		}
		return true
	})
	return found
}

// TestReadOnlySitesDeclareReadOnly pins the first half of the invariant: all
// ten read-only transactions ask for ReadOnly: true.
//
// Under `_txlock=immediate` that flag is what keeps these transactions
// DEFERRED. Without it they take the write lock for their whole duration and
// the dashboard's poll path starves — which is what
// TestReadPathDoesNotRegress catches from the behavioural side. This test
// catches it at the declaration, per site, and names which site regressed.
func TestReadOnlySitesDeclareReadOnly(t *testing.T) {
	_, funcs := storeFuncs(t)

	for _, name := range readOnlyTxFuncs {
		fd, ok := funcs[name]
		if !ok {
			t.Errorf("%s: not found in package store — if it was renamed, update readOnlyTxFuncs", name)
			continue
		}
		hasBeginTx, readOnly := beginTxReadOnly(fd)
		if !hasBeginTx {
			t.Errorf("%s: no BeginTx call found — if it no longer opens a transaction, "+
				"remove it from readOnlyTxFuncs", name)
			continue
		}
		if !readOnly {
			t.Errorf("%s: BeginTx does not pass &sql.TxOptions{ReadOnly: true}; "+
				"under _txlock=immediate this read-only transaction would take the "+
				"write lock for its whole duration", name)
		}
	}
}

// TestReadOnlyTxContainNoWrites pins the second half: nothing that holds a
// ReadOnly transaction may write.
//
// It is deliberately stated over EVERY function in the package that passes
// ReadOnly: true, not just today's ten — an eleventh read-only site added later
// inherits the guard for free.
func TestReadOnlyTxContainNoWrites(t *testing.T) {
	_, funcs := storeFuncs(t)

	checked := 0
	for name, fd := range funcs {
		if _, readOnly := beginTxReadOnly(fd); !readOnly {
			continue
		}
		checked++
		if writes := mutatingSQL(fd); len(writes) > 0 {
			t.Errorf("%s holds a ReadOnly transaction but contains write SQL %v — "+
				"ReadOnly is ADVISORY (the driver only skips the IMMEDIATE keyword; "+
				"it does not refuse the write), so this silently reinstates the "+
				"deferred read-then-write defect. Move the write to a normal transaction",
				name, writes)
		}
	}
	// Before the fix no site passes ReadOnly, so this loop would be vacuous and
	// pass for the wrong reason. Say so out loud instead.
	if checked != len(readOnlyTxFuncs) {
		t.Errorf("checked %d functions holding a ReadOnly transaction, want %d — "+
			"the invariant is only meaningful once every read-only site declares itself",
			checked, len(readOnlyTxFuncs))
	}
}

// TestWriteSQLDetectorActuallyFires is the positive control for the two tests
// above. Both of them are "we found no writes" assertions, which a broken
// detector satisfies trivially — a typo in writeSQL, or an AST walk that stops
// early, would turn the guard into a no-op that passes forever. So prove the
// detector fires on functions that are KNOWN writers and must stay writers,
// one per statement form.
//
// The DELETE FROM form used to have a specimen here too (ReleaseDashboard,
// consolidation.go) — task 165 deleted it as dead surface (ClaimDashboard's
// claim is now sticky, never released), which was the package's only DELETE
// FROM writer. That branch of the detector is consequently unproven again
// until a real DELETE FROM writer exists to specimen it — writeSQL's pattern
// itself is untouched, so this is a coverage gap in the positive control, not
// a claim the regex stopped matching DELETE FROM.
func TestWriteSQLDetectorActuallyFires(t *testing.T) {
	_, funcs := storeFuncs(t)

	for _, c := range []struct{ name, form string }{
		{"RecordFinding", "INSERT INTO"},
		{"ResolveFinding", "UPDATE ... SET"},
	} {
		fd, ok := funcs[c.name]
		if !ok {
			t.Errorf("%s: not found in package store", c.name)
			continue
		}
		if writes := mutatingSQL(fd); len(writes) == 0 {
			t.Errorf("the write detector found no %s in %s, which is a known writer — "+
				"writeSQL or the AST walk is broken, and the read-only guards above "+
				"are silently vacuous", c.form, c.name)
		}
	}
}
