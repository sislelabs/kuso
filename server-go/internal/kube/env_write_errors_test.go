package kube

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// envWrites carry a change to environments. Their error is how a caller
// learns that some env still runs the old config: logging it and going on
// left builds "done" with the worker on the old image, a base domain half
// moved and a secret that restarted nothing (C-3, C-6, C-7).
var envWrites = []string{
	"UpdateKusoEnvironmentWithRetry", "UpdateKusoEnvironmentBookkeeping", "StampKusoEnvironmentScope",
	"promoteEnvImageCAS", "propagate", "writeEnvs", "propagateChangedToEnvs", "propagateBaseDomain",
	"propagateDefaultBranch", "propagateProjectRequestLimits", "levelBaseDomain", "FollowImage",
	"followSource", "repointCrons", "promoteToCrons", "promoteToFromServiceConsumers",
	"rollbackFromServiceConsumers", "rollDependentEnvs", "RefreshEnvSecrets",
}

// swallowedEnvWrites are the env writes whose error is only logged, each
// with why nothing is lost. A new one fails TestEnvWriteErrorsReachTheCaller.
var swallowedEnvWrites = map[string]string{
	"activator/activator.go:recordActivity:UpdateKusoEnvironmentBookkeeping (only logged)":                      "a last-activity stamp; the next request writes it again",
	"projects/base_domain_owed.go:repairBaseDomains:levelBaseDomain (only logged)":                              "the repair loop: what is left stays owed on the project",
	"projects/image_promoted_at.go:HealImagePromotedAt:UpdateKusoEnvironmentWithRetry (only logged)":            "a boot heal of a display-only stamp; the next boot retries",
	"projects/ingress_auth_marker.go:HealIngressAuthMarkers:UpdateKusoEnvironmentWithRetry (only logged)":       "a boot heal; the next boot retries",
	"projects/heal_production_conn_refs.go:HealProductionConnRefs:UpdateKusoEnvironmentWithRetry (only logged)": "a boot heal; the next boot retries, and every write withholds the same",
	"projects/unset_mounts.go:renewUnsetMounts:UpdateKusoEnvironmentWithRetry (only logged)":                    "the repair loop: the next pass, 30s later, writes the same",
	"scaledown/failover.go:tick:UpdateKusoEnvironmentWithRetry (only logged)":                                   "decided from live state every tick; the next tick retries",
}

// TestEnvWriteErrorsReachTheCaller fails on an env write whose error is
// dropped, or only logged: return it, join it into what is returned, or owe
// it to a repair loop.
func TestEnvWriteErrorsReachTheCaller(t *testing.T) {
	t.Parallel()
	var found []string
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file := filepath.ToSlash(strings.TrimPrefix(path, "../"))
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, site := range swallowedIn(fn) {
				found = append(found, fmt.Sprintf("%s:%s:%s", file, fn.Name.Name, site))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	for _, site := range found {
		if swallowedEnvWrites[site] == "" {
			t.Errorf("%s: the error of an environment write is dropped or only logged", site)
		}
	}
	for site := range swallowedEnvWrites {
		if !slices.Contains(found, site) {
			t.Errorf("%s is listed in swallowedEnvWrites but no longer swallows; remove it", site)
		}
	}
}

// swallowedIn names the env writes in fn whose error goes nowhere.
func swallowedIn(fn *ast.FuncDecl) []string {
	var out []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ExprStmt:
			if name := envWriteCall(n.X); name != "" {
				out = append(out, name+" (result dropped)")
			}
		case *ast.AssignStmt:
			if name := envWriteCall(n.Rhs...); name != "" && allBlank(n.Lhs) {
				out = append(out, name+" (assigned to _)")
			}
		case *ast.BlockStmt:
			for i, st := range n.List {
				as, ok := st.(*ast.AssignStmt)
				if !ok || i+1 >= len(n.List) {
					continue
				}
				if ifs, ok := n.List[i+1].(*ast.IfStmt); ok && ifs.Init == nil {
					if name := swallowingIf(as, ifs); name != "" && !usedLater(as, n.List[i+2:]) {
						out = append(out, name)
					}
				}
			}
		case *ast.IfStmt:
			if as, ok := n.Init.(*ast.AssignStmt); ok {
				if name := swallowingIf(as, n); name != "" {
					out = append(out, name)
				}
			}
		}
		return true
	})
	return out
}

// swallowingIf: as assigns an env write's error, and ifs, testing it, only
// logs it.
func swallowingIf(as *ast.AssignStmt, ifs *ast.IfStmt) string {
	name := envWriteCall(as.Rhs...)
	if name == "" {
		return ""
	}
	errVar := ""
	if id, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident); ok && id.Name != "_" {
		errVar = id.Name
	}
	if errVar == "" || !testsNotNil(ifs.Cond, errVar) {
		return ""
	}
	handled := false
	ast.Inspect(ifs.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ReturnStmt:
			handled = true
		case *ast.CallExpr:
			if isLogCall(n) {
				return false
			}
			// Owed to a repair loop.
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "owe") {
				handled = true
			}
		case *ast.Ident:
			if n.Name == errVar {
				handled = true
			}
		}
		return !handled
	})
	if handled {
		return ""
	}
	return name + " (only logged)"
}

// usedLater: the error as assigns is read after the if, e.g. returned.
func usedLater(as *ast.AssignStmt, rest []ast.Stmt) bool {
	id, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident)
	if !ok {
		return false
	}
	for _, st := range rest {
		if mentions(st, id.Name) {
			return true
		}
	}
	return false
}

func envWriteCall(exprs ...ast.Expr) string {
	for _, e := range exprs {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			continue
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fn.Sel.Name
			if (name == "Patch" || name == "Update") && mentions(fn.X, "GVREnvironments") {
				return "env " + name
			}
		case *ast.Ident:
			name = fn.Name
		}
		if slices.Contains(envWrites, name) {
			return name
		}
	}
	return ""
}

func mentions(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}

func allBlank(lhs []ast.Expr) bool {
	for _, e := range lhs {
		if id, ok := e.(*ast.Ident); !ok || id.Name != "_" {
			return false
		}
	}
	return true
}

func testsNotNil(cond ast.Expr, errVar string) bool {
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if ok && b.Op == token.NEQ {
			if id, ok := b.X.(*ast.Ident); ok && id.Name == errVar {
				if nl, ok := b.Y.(*ast.Ident); ok && nl.Name == "nil" {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func isLogCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch strings.TrimSuffix(sel.Sel.Name, "Context") {
	case "Warn", "Error", "Info", "Debug", "Printf", "Logf", "Log":
		return true
	}
	return false
}
