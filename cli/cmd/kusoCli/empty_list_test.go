package kusoCli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// With kuso's database down the server answers a build list with 200 [] and
// X-Kuso-Db: unavailable. The CLI said "no builds yet — try kuso build
// trigger" about a service that was serving a build.
func TestEmptyListDuringDBOutageHasNoHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Kuso-Db", "unavailable")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	var warn bytes.Buffer
	api = &kusoApi.KusoClient{Warnings: &warn}
	t.Cleanup(func() { api = nil })
	api.Init(srv.URL, "t")
	if _, err := api.GetProjects(); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { printBuildTable(nil) })
	if strings.Contains(out, "no builds yet") || !strings.Contains(out, "database is unavailable") {
		t.Fatalf("empty build list during an outage printed %q", out)
	}
	if !strings.Contains(warn.String(), kusoApi.DBUnavailableWarning) {
		t.Fatalf("no outage warning: %q", warn.String())
	}

	api = &kusoApi.KusoClient{}
	if out := captureStdout(t, func() { printBuildTable(nil) }); !strings.Contains(out, "no builds yet") {
		t.Fatalf("healthy empty list lost its hint: %q", out)
	}
}

// Every "no … yet" empty-state line goes through emptyList, so none of them
// can tell someone to create what an outage merely hid.
func TestEmptyStateHintsGoThroughEmptyList(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		// Pod metrics come from metrics-server, not the database.
		if strings.HasSuffix(f, "_test.go") || f == "service_metrics.go" {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !strings.HasPrefix(sel.Sel.Name, "Print") && !strings.HasPrefix(sel.Sel.Name, "Fprint") {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "fmt" {
				return true
			}
			for _, a := range call.Args {
				lit, ok := a.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, _ := strconv.Unquote(lit.Value)
				if strings.HasPrefix(s, "no ") && strings.Contains(s, " yet") {
					t.Errorf("%s: empty-state hint %q printed directly; use emptyList", fset.Position(call.Pos()), s)
				}
			}
			return true
		})
	}
}
