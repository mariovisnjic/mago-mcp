package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// This file pins the suite's parallelism durably (task 150, criterion 1):
// every Test* in this package opens with t.Parallel(), so the wall-time win
// holds as new test files land — a serial test added later fails HERE the day
// it lands, not months on when someone re-measures the suite. The check is
// deliberately dumb — literally the first statement of the body — which keeps
// the rule greppable and the AST walk trivial; nothing in this package needs
// serial work before the call, so the strictness costs nothing.

// parallelExclusions names the Test functions allowed to stay serial, each
// mapped to the reason it cannot call t.Parallel(). It ships EMPTY: the task's
// investigation walked the shared-state matrix and found no cell that needs
// serial execution — every test owns its TempDir store and in-memory transport
// — so an entry here must bring a stated reason into the map, where this test
// verifies it names a real Test function and is not blank.
var parallelExclusions = map[string]string{}

// TestEveryTestIsParallel walks the package's own *_test.go sources and fails
// once, naming how many Test* functions do not open with t.Parallel() (and the
// first few offenders), so the failure stays readable at any count.
func TestEveryTestIsParallel(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	seen := map[string]bool{} // every Test* name found, for exclusion-list hygiene
	var offenders []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			param := soleTestingTParam(fn)
			if param == "" {
				continue // not the standard signature: helpers, a future TestMain
			}
			seen[fn.Name.Name] = true
			if _, excused := parallelExclusions[fn.Name.Name]; excused {
				continue
			}
			if !opensWithParallel(fn, param) {
				offenders = append(offenders, fn.Name.Name)
			}
		}
	}

	// Exclusion-list hygiene: an entry must excuse a Test that exists and must
	// state its reason — a stale or bare entry is a hole in the rule, not an
	// exemption from it.
	for name, reason := range parallelExclusions {
		if !seen[name] {
			t.Errorf("parallelExclusions[%q]: no such Test function in this package", name)
		}
		if strings.TrimSpace(reason) == "" {
			t.Errorf("parallelExclusions[%q]: the reason is blank; state why it must stay serial", name)
		}
	}

	if len(offenders) > 0 {
		shown := offenders
		if len(shown) > 10 {
			shown = shown[:10]
		}
		t.Errorf("%d Test function(s) do not open with t.Parallel() (first %d: %s) — make t.Parallel() the body's first statement, or add the name to parallelExclusions with the reason it must stay serial",
			len(offenders), len(shown), strings.Join(shown, ", "))
	}
}

// soleTestingTParam returns the name of fn's single *testing.T parameter, or
// "" when fn does not have the standard Test signature.
func soleTestingTParam(fn *ast.FuncDecl) string {
	params := fn.Type.Params
	if params == nil || len(params.List) != 1 || len(params.List[0].Names) != 1 {
		return ""
	}
	star, ok := params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "testing" || sel.Sel.Name != "T" {
		return ""
	}
	return params.List[0].Names[0].Name
}

// opensWithParallel reports whether fn's body opens with exactly
// <param>.Parallel().
func opensWithParallel(fn *ast.FuncDecl, param string) bool {
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	expr, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	recv, ok := sel.X.(*ast.Ident)
	return ok && recv.Name == param && sel.Sel.Name == "Parallel"
}
