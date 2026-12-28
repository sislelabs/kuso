package kusoCli

import (
	"bytes"
	"encoding/json"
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

// A script iterates over what a list prints, so an empty one is [] (or {}
// where it is keyed by service), never null or a sentence.
func TestEmptyListsAreJSON(t *testing.T) {
	for _, c := range []struct {
		args       []string
		body, want string
	}{
		{[]string{"domains", "list", "p", "web"}, `{"spec":{}}`, "[]"},
		{[]string{"domains", "list", "p", "web", "--env", "staging"}, `[{"metadata":{"name":"p-web-staging","labels":{"kuso.sislelabs.com/env":"staging"}},"spec":{"service":"p-web-staging","host":"h"}}]`, "[]"},
		{[]string{"env", "list", "p"}, `[]`, "{}"},
	} {
		scriptedServer(t, []scriptedResp{{200, c.body}})
		var err error
		out := captureStdout(t, func() { _, err = runRoot(t, append(c.args, "-o", "json")...) })
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("%v printed %q (err %v), want %s", c.args, out, err, c.want)
		}
	}
}

func TestTrashPurgeJSON(t *testing.T) {
	scriptedServer(t, []scriptedResp{{200, `{}`}})
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "trash", "purge", "p", "service/web", "--yes", "-o", "json") })
	var got commandResult
	if jerr := json.Unmarshal([]byte(out), &got); err != nil || jerr != nil || !got.OK {
		t.Errorf("trash purge -o json printed %q (err %v)", out, err)
	}
}

// The JSON error of a deprecated spelling follows on stderr.
func TestDeprecatedEnvironmentNoteStaysOutOfJSON(t *testing.T) {
	for _, args := range [][]string{{"env-group", "list", "p"}, {"project", "env", "delete", "p", "x", "--yes"}} {
		for _, format := range []string{"json", "table"} {
			scriptedServer(t, []scriptedResp{{404, `{"error":"not found"}`}})
			_, stderr, _ := grabOutput(func() error {
				_, err := runRoot(t, append(append([]string{}, args...), "-o", format)...)
				return err
			})
			if noted := strings.Contains(stderr, "note: "); noted != (format == "table") {
				t.Errorf("%v -o %s wrote %q to stderr", args, format, stderr)
			}
		}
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
