package projects

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// CON-4: another user's change made while a batch runs is not the batch's to
// undo.
func TestVarHistoryGroupLeavesOthersChangesOut(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t, kube.KusoServiceSpec{}, managedSecret("alpha", "web", map[string]string{"A_KEY": "old", "B_KEY": "old", "C_KEY": "old"}))
	revs := captureRevisions(s)
	ctx := context.Background()
	bctx, done := s.groupVarCaptures(ctx, "kuso", "alpha", "web")
	for _, e := range []struct {
		ctx       context.Context
		name, val string
	}{{bctx, "A_KEY", "1"}, {ctx, "B_KEY", "theirs"}, {bctx, "C_KEY", "1"}, {bctx, "A_KEY", "2"}} {
		if _, err := s.SetEnvValue(e.ctx, "alpha", "web", e.name, e.val); err != nil {
			t.Fatal(err)
		}
	}
	done()
	first := (*revs)[0]
	plan, err := s.PlanVarUndo(ctx, "alpha", "web", "", []VarRevision{{Summary: first.summary, Snapshot: first.snapshot}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Names(), []string{"A_KEY", "C_KEY"}) {
		t.Fatalf("undo of the batch touches %v", plan.Names())
	}
	if err := s.ApplyVarUndo(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if got := secretValues(t, s); got["A_KEY"] != "old" || got["B_KEY"] != "theirs" || got["C_KEY"] != "old" {
		t.Errorf("after undo: %v", got)
	}
}

// A capture outside the service lock records whatever else moved meanwhile.
func TestVarCapturesHoldTheServiceLock(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset, seen := token.NewFileSet(), 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "var_history.go" {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			locked := false
			ast.Inspect(fn, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "lockService", "lockServiceHeld":
					locked = true
				case "captureServiceVars", "captureEnvVars", "captureVars":
					seen++
					if !locked {
						t.Errorf("%s: %s captures variables outside the service lock", fset.Position(sel.Pos()), fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	if seen < 5 {
		t.Errorf("found %d capture calls; the guard no longer sees them", seen)
	}
}
