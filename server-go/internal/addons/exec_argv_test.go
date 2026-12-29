package addons

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// argvValues are the values that may go into the argv of a command run in a
// pod or by kuso-server, by the function that builds it, and why each is no
// secret. Pass a secret with execInPodStdin or in the environment.
var argvValues = map[string]string{
	"addons/browser_role.go:ensurePGRole: dbName":                        "database name",
	"addons/browser_role.go:ensurePGRole: psqlUser":                      "role name",
	"addons/collation.go:staleCollations: user":                          "role name",
	"addons/db_rotate.go:alterMySQLPassword: l.user":                     "user name",
	"addons/db_rotate.go:alterPostgresPassword: psqlUser":                "role name",
	"addons/db_rotate.go:setDBPassword: user":                            "user name",
	"addons/drill.go:PrepareHADrill: database":                           "database name",
	"addons/drill.go:PrepareHADrill: scratch":                            "database name",
	"addons/drill.go:PrepareHADrill: strconv.FormatInt(volumeBytes, 10)": "size",
	"addons/drill.go:PrepareHADrill: strings.Join(dead, \" \")":          "database names",
	"addons/pitr.go:haHasVector: db":                                     "database name",
	"addons/upgrade.go:PrepareHATarget: user":                            "role name",
	"addons/upgrade.go:PrepareHATarget: srcDB":                           "database name",
	"addons/upgrade.go:PrepareHATarget: dstDB":                           "database name",
	"addons/upgrade.go:PrepareHATarget: exts":                            "extension names",
	"addons/harden_role.go:run: db":                                      "database name",
	"addons/harden_role.go:run: user":                                    "role name",
	"addons/pitr.go:CleanupPITR: user":                                   "role name",
	"addons/recover_secrets.go:fromPodEnv: e.Name":                       "name of the variable",
	"addons/upgrade.go:SetReadOnly: db":                                  "database name",
	"addons/upgrade.go:SetReadOnly: mode":                                "on or off",
	"addons/upgrade.go:SetReadOnly: user":                                "role name",
	"addons/repair.go:streamExec: argv":                                  "checked where it is called",
	"http/handlers/exec_ws.go:execInPod: req.Command":                    "the caller's own command",
	"http/handlers/sandboxes.go:execInPod: command":                      "the caller's own command",
	"http/handlers/pgclient.go:pgCommand: args":                          "fixed flags",
	"http/handlers/pgclient.go:pgCommand: bin":                           "path of the client",
	"http/handlers/pgclient.go:pgCommand: conn":                          "connection string without its password",
}

// Every command the server runs, in a pod or itself: argv shows in the API
// server's audit log and in process lists. A new command, or a new value in
// an old one, fails here until argvValues says why it is no secret.
func TestExecArgv_HoldsNoSecrets(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	fset := token.NewFileSet()
	pkgs := map[string][]*ast.File{}
	names := map[*ast.File]string{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testsh" {
			return fs.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		pkgs[filepath.Dir(path)] = append(pkgs[filepath.Dir(path)], f)
		names[f] = filepath.ToSlash(strings.TrimPrefix(path, "../"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, files := range pkgs {
		consts := constNames(files)
		for _, f := range files {
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				var argv []ast.Expr
				ast.Inspect(fn, func(n ast.Node) bool {
					if a, ok := execArgv(n); ok {
						calls++
						argv = append(argv, a...)
					}
					return true
				})
				for _, e := range argvParts(fn, argv, consts) {
					var src strings.Builder
					if err := printer.Fprint(&src, fset, e); err != nil {
						t.Fatal(err)
					}
					key := fmt.Sprintf("%s:%s: %s", names[f], fn.Name.Name, src.String())
					seen[key] = true
					if argvValues[key] == "" {
						t.Errorf("%s: %q goes into a command's argv; if it is no secret, say so in argvValues", fset.Position(e.Pos()), key)
					}
				}
			}
		}
	}
	if calls < 15 {
		t.Errorf("found %d commands; the search is broken", calls)
	}
	for key := range argvValues {
		if !seen[key] {
			t.Errorf("%s is in no argv any more; drop it from argvValues", key)
		}
	}
}

// execArgv returns the expressions n runs as a command, if it runs one.
func execArgv(n ast.Node) ([]ast.Expr, bool) {
	switch n := n.(type) {
	case *ast.CallExpr:
		sel, ok := n.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		switch name := sel.Sel.Name; {
		case strings.HasPrefix(name, "execInPod") && len(n.Args) >= 5:
			if name == "execInPodStdin" {
				return n.Args[4:5], true
			}
			return n.Args[4:], true
		case name == "Command" || name == "CommandContext":
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "exec" {
				if name == "CommandContext" {
					return n.Args[1:], true
				}
				return n.Args, true
			}
		}
	case *ast.CompositeLit:
		if sel, ok := n.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "PodExecOptions" {
			for _, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok && fmt.Sprint(kv.Key) == "Command" {
					return []ast.Expr{kv.Value}, true
				}
			}
		}
	}
	return nil, false
}

// argvParts resolves argv to the parts that aren't constant, following the
// function's own variables.
func argvParts(fn *ast.FuncDecl, argv []ast.Expr, consts map[string]bool) []ast.Expr {
	assigned := map[string][]ast.Expr{}
	ast.Inspect(fn, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
			for i, l := range as.Lhs {
				if id, ok := l.(*ast.Ident); ok && carriesArgv(as.Rhs[i]) {
					assigned[id.Name] = append(assigned[id.Name], as.Rhs[i])
				}
			}
		}
		return true
	})
	var out []ast.Expr
	done := map[string]bool{}
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.BasicLit:
		case *ast.ParenExpr:
			walk(e.X)
		case *ast.BinaryExpr:
			walk(e.X)
			walk(e.Y)
		case *ast.CompositeLit:
			for _, el := range e.Elts {
				walk(el)
			}
		case *ast.FuncLit:
			ast.Inspect(e, func(n ast.Node) bool {
				if r, ok := n.(*ast.ReturnStmt); ok {
					for _, x := range r.Results {
						walk(x)
					}
				}
				return true
			})
		case *ast.CallExpr:
			switch name := fmt.Sprint(e.Fun); {
			case name == "append", name == "&{slices Clone}":
				for _, x := range e.Args {
					walk(x)
				}
			case len(assigned[name]) > 0:
				walk(e.Fun)
			default:
				out = append(out, e)
			}
		case *ast.Ident:
			if consts[e.Name] || done[e.Name] {
				return
			}
			if rhs := assigned[e.Name]; len(rhs) > 0 {
				done[e.Name] = true
				for _, x := range rhs {
					walk(x)
				}
				return
			}
			out = append(out, e)
		default:
			out = append(out, e)
		}
	}
	for _, e := range argv {
		walk(e)
	}
	return out
}

// carriesArgv: e builds a list of arguments, or a function that does.
func carriesArgv(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.CompositeLit:
		_, ok := e.Type.(*ast.ArrayType)
		return ok
	case *ast.FuncLit:
		return e.Type.Results != nil && len(e.Type.Results.List) == 1 && slices.ContainsFunc(e.Type.Results.List, func(f *ast.Field) bool {
			_, ok := f.Type.(*ast.ArrayType)
			return ok
		})
	case *ast.CallExpr:
		return fmt.Sprint(e.Fun) == "append"
	}
	return false
}

func constNames(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, s := range g.Specs {
					for _, n := range s.(*ast.ValueSpec).Names {
						out[n.Name] = true
					}
				}
			}
		}
	}
	return out
}

func secretValues(t *testing.T, cs kubernetes.Interface) []string {
	t.Helper()
	list, err := cs.CoreV1().Secrets(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range list.Items {
		for k, v := range s.Data {
			if k = strings.ToUpper(k); strings.Contains(k, "PASS") || strings.Contains(k, "URL") || k == strings.ToUpper(credKeyNew) || k == strings.ToUpper(credKeyOld) {
				out = append(out, string(v))
			}
		}
	}
	return out
}

func noSecretsInArgv(t *testing.T, cs kubernetes.Interface, argv []string) {
	t.Helper()
	for _, v := range secretValues(t, cs) {
		if v != "" && slices.ContainsFunc(argv, func(a string) bool { return a == v || len(v) > 5 && strings.Contains(a, v) }) {
			t.Errorf("a password is in argv: %q", argv)
		}
	}
}
