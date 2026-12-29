package backuphealth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// shouldEmit is only half the fix: the decision is correct, but it can
// only suppress a restart re-fire if lastState is SEEDED from the
// previous process. Removing the loadState call compiles and leaves
// every decision test green while restoring the original bug, so
// assert on the call graph too.
func TestRunSeedsStateFromPersistedAnnotation(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "backuphealth.go", nil, 0)
	if err != nil {
		t.Fatalf("parse backuphealth.go: %v", err)
	}

	var run, tick *ast.FuncDecl
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "Run":
			run = fn
		case "tick":
			tick = fn
		}
	}
	if run == nil {
		t.Fatal("Run not found — renamed? update this guard")
	}

	calls := func(fn *ast.FuncDecl, name string) bool {
		if fn == nil {
			return false
		}
		found := false
		ast.Inspect(fn, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
					found = true
				}
			}
			return true
		})
		return found
	}

	if !calls(run, "loadState") {
		t.Error("Run never calls loadState — lastState starts empty on every " +
			"restart, so an unchanged failure re-fires on every deploy")
	}
	// saveState lives in tick (where the state actually changes), not Run.
	if !calls(run, "saveState") && !calls(tick, "saveState") {
		t.Error("nothing calls saveState — the state is never persisted, so " +
			"loadState always returns empty and the fix is inert")
	}
}
