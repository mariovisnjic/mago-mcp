package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Task 162's design evidence unifies the package's two commit-error idioms
// (populated-value-plus-`return x, tx.Commit()` vs. an explicit
// `if err := tx.Commit(); err != nil { return <zero>, err }`) on the latter,
// specifically because a raw commit failure is an infrastructure failure —
// nothing the transaction wrote is durable — and handing the caller a
// plausible-looking populated value alongside that error is a footgun the
// zero-value idiom closes structurally.
//
// There is no runtime fault-injection seam for tx.Commit() itself in this
// package today (the existing failNextReadBack/readBackFault seam in
// store.go only overlays the in-transaction READ-BACK step, never the commit
// call — see its doc comment), and adding one would mean editing store.go, a
// production file, which the red stage must not touch. Forcing a REAL commit
// failure without a seam (killing the underlying connection mid-transaction,
// racing the WAL, etc.) is exactly the kind of fragile, timing-dependent hack
// this task's own conventions warn against.
//
// So this is a STRUCTURAL pin instead of a behavioral one: it parses the
// real source of the two named writers and asserts their terminal
// commit-and-return shape, via go/ast rather than a string/regexp match (so
// it survives reformatting and comment edits, and only cares about the
// statement shape). It fails today for the right, obvious reason — both
// functions currently end with idiom A — and will pass once the green stage
// converts their commit lines to idiom B, without touching any other
// early-return in either function (see the design evidence: CloseReview's
// non-commit early returns intentionally leak a populated `round`/`missing`
// on some domain-gate refusals, e.g. review.go's ErrReviewIncomplete path,
// and that is untouched by this idiom unification).
func commitIdiom(t *testing.T, file, funcName string) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	return commitIdiomInFile(t, f, file, funcName)
}

// commitIdiomFromSource is commitIdiom's sibling for a literal fixture
// snippet rather than an on-disk file: parser.ParseFile parses `src`
// directly whenever it is non-nil (a string, []byte, or io.Reader all
// work), using `name` only to label positions in error messages — it never
// touches disk. This is what lets
// TestCommitIdiomHelperRecognizesTodaysIdiomA pin the recognizer against a
// synthetic idiom-A snippet instead of a live production function.
func commitIdiomFromSource(t *testing.T, src, funcName string) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", src, 0)
	if err != nil {
		t.Fatalf("parse fixture (%s): %v", funcName, err)
	}
	return commitIdiomInFile(t, f, "fixture.go", funcName)
}

// commitIdiomInFile is the shared shape-recognizer behind both commitIdiom
// (on-disk file) and commitIdiomFromSource (literal fixture): given an
// already-parsed file, find funcName and classify its terminal
// commit-and-return shape.
func commitIdiomInFile(t *testing.T, f *ast.File, file, funcName string) string {
	t.Helper()
	var fn *ast.FuncDecl
	for _, decl := range f.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Name.Name == funcName {
			fn = fd
			break
		}
	}
	if fn == nil {
		t.Fatalf("%s: function %s not found", file, funcName)
	}
	body := fn.Body.List
	if len(body) == 0 {
		return ""
	}

	last, ok := body[len(body)-1].(*ast.ReturnStmt)
	if !ok || len(last.Results) == 0 {
		return ""
	}

	// Idiom A: the terminal return's LAST result expression is itself a
	// call to `<x>.Commit()` — `return <values...>, tx.Commit()`.
	if isCommitCall(last.Results[len(last.Results)-1]) {
		return "A"
	}

	// Idiom B: the terminal return's last result is a bare `nil`, and the
	// statement immediately before it is `if <name> := <x>.Commit(); <name>
	// != nil { ... }`.
	lastIdent, ok := last.Results[len(last.Results)-1].(*ast.Ident)
	if !ok || lastIdent.Name != "nil" {
		return ""
	}
	if len(body) < 2 {
		return ""
	}
	ifStmt, ok := body[len(body)-2].(*ast.IfStmt)
	if !ok || ifStmt.Init == nil {
		return ""
	}
	assign, ok := ifStmt.Init.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return ""
	}
	if !isCommitCall(assign.Rhs[0]) {
		return ""
	}
	return "B"
}

// isCommitCall reports whether expr is a zero-argument call to a method
// named Commit on some receiver (`tx.Commit()`, `someTx.Commit()`, ...) —
// deliberately matching on the METHOD NAME rather than a specific receiver
// identifier, since every writer in this package names its transaction `tx`
// but nothing requires that.
func isCommitCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Commit"
}

func TestCommitIdiomCanonicalizesOnExplicitZeroValueCheck(t *testing.T) {
	// "At least 2 of the 7 idiom-A sites" per the red-stage brief: the
	// simplest one-value writer (RecordDrift) and the widest, most divergent
	// one (CloseReview, 5 return values) — the two ends of the range the
	// unification has to cover uniformly.
	cases := []struct {
		file, fn string
	}{
		{"drift.go", "RecordDrift"},
		{"review.go", "CloseReview"},
	}
	for _, c := range cases {
		t.Run(c.fn, func(t *testing.T) {
			got := commitIdiom(t, c.file, c.fn)
			if got != "B" {
				t.Errorf("%s (%s): terminal commit shape = %q, want %q — an explicit "+
					"`if err := tx.Commit(); err != nil { return <zero-values>, err }` "+
					"before the final `return <values>, nil`, task 162's canonical idiom",
					c.fn, c.file, got, "B")
			}
		})
	}
}

// TestCommitIdiomHelperRecognizesTodaysIdiomA is a control on the recognizer
// itself: it must correctly read a genuinely idiom-A function as "A",
// proving commitIdiom is actually discriminating the two shapes rather than
// defaulting to "" for both (which would make
// TestCommitIdiomCanonicalizesOnExplicitZeroValueCheck pass for a reason
// unrelated to the idiom it claims to check — an always-"" recognizer makes
// every `got != "B"` comparison in that test trivially fail too, but for the
// wrong diagnostic reason, and a future recognizer bug that instead makes it
// default to "B" would sail through undetected without this control).
//
// This control originally pinned two LIVE production functions
// (RecordDrift, CloseReview) that were idiom A when the red stage wrote it.
// Task 162's green stage converted every idiom-A writer in the package
// (including both of those) to idiom B — that conversion is the task's
// whole point (acceptance criterion 1: "one commit idiom package-wide") —
// so there is no longer a live idiom-A function anywhere in this package to
// parse. Pinning a recognizer-correctness control to "some function in this
// package must stay idiom A forever" would fight the task's own goal.
//
// So this control targets synthetic fixture source instead of live
// production code: two literal Go snippets, parsed with go/parser exactly
// like commitIdiom parses a real file, each reproducing a REAL pre-fix
// idiom-A shape from this package's own history (RecordDrift's simplest
// single-result shape, and CloseReview's widest five-result one — the same
// two ends of the range TestCommitIdiomCanonicalizesOnExplicitZeroValueCheck
// exercises) so the fixture text is not an invented shape but a faithful
// copy of what idiom A actually looked like here. This decouples the
// control from whatever the codebase happens to contain at any given
// moment, which is the more robust design regardless of this task: the
// control is testing the RECOGNIZER, not the package's current contents.
func TestCommitIdiomHelperRecognizesTodaysIdiomA(t *testing.T) {
	cases := []struct {
		name, fn, src string
	}{
		{
			name: "single-value/RecordDrift-shape",
			fn:   "recordDriftFixture",
			// RecordDrift's real terminal shape before task 162's green
			// stage (see git diff main -- internal/store/drift.go): a
			// populated value returned alongside the commit call itself.
			src: `package fixture

func recordDriftFixture() (int, error) {
	dc := 5
	return dc, tx.Commit()
}
`,
		},
		{
			name: "five-value/CloseReview-shape",
			fn:   "closeReviewFixture",
			// CloseReview's real terminal shape before task 162's green
			// stage (see git diff main -- internal/store/review.go): the
			// widest writer in the package, five return values, still with
			// the commit call as the last result expression.
			src: `package fixture

func closeReviewFixture() (int, []string, string, int, error) {
	return round, nil, proposal, active, tx.Commit()
}
`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := commitIdiomFromSource(t, c.src, c.fn); got != "A" {
				t.Errorf("%s: commitIdiom = %q, want %q on a synthetic idiom-A fixture — "+
					"the recognizer is not correctly discriminating idiom A", c.fn, got, "A")
			}
		})
	}
}

// TestCommitIdiomHelperRecognizesIdiomBOnAnUnrelatedWriter is a second control:
// an existing idiom-B writer (never touched by this task's unification, since
// it's already canonical) must read as "B" today, proving the recognizer's
// idiom-B branch is not vacuously unreachable.
func TestCommitIdiomHelperRecognizesIdiomBOnAnUnrelatedWriter(t *testing.T) {
	if got := commitIdiom(t, "store.go", "CreateTask"); got != "B" {
		t.Errorf("CreateTask (store.go): commitIdiom = %q, want %q on the CURRENT source", got, "B")
	}
}
