package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// AC-7: `db sql -o json` returned every cell as a string ("25", "false").
// With the server's column types the JSON carries numbers, booleans and
// nulls; text, NaN and anything untyped stay strings.
func TestTypedSQLRows(t *testing.T) {
	var data map[string]any
	body := `{
		"columns": ["n","ok","price","name","big","f","ch","chb","nan"],
		"types":   ["INT8","BOOL","NUMERIC","TEXT","INT8","FLOAT8","Nullable(UInt64)","Bool","FLOAT8"],
		"rows":  [["25","false","1.50","007","9007199254740993","2.5","","true","NaN"]],
		"nulls": [[false,false,false,false,false,false,true,false,false]],
		"truncated": false
	}`
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		t.Fatal(err)
	}
	typedSQLRows(data)
	got, err := json.Marshal(data["rows"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[[25,false,1.50,"007",9007199254740993,2.5,null,true,"NaN"]]`
	if string(got) != want {
		t.Errorf("rows = %s\nwant   %s", got, want)
	}
}

// An older server sends no types: the cells stay strings, NULLs still null.
func TestTypedSQLRowsWithoutTypes(t *testing.T) {
	var data map[string]any
	if err := json.Unmarshal([]byte(`{"columns":["n","z"],"rows":[["1",""]],"nulls":[[false,true]]}`), &data); err != nil {
		t.Fatal(err)
	}
	typedSQLRows(data)
	got, _ := json.Marshal(data["rows"])
	if string(got) != `[["1",null]]` {
		t.Errorf("rows = %s", got)
	}
}

func TestDBSQLJSONIsTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"columns":["n","b","z"],"types":["INT8","BOOL","TEXT"],"rows":[["25","false",""]],"nulls":[[false,false,true]],"truncated":false,"elapsed":"1ms"}`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil; resetCmdFlags(dbSQLCmd) })

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "db", "sql", "shop", "db", "SELECT 1", "-o", "json"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, `"rows":[[25,false,null]]`) {
		t.Errorf("json output not typed: %s", out)
	}
	resetCmdFlags(dbSQLCmd)
	table := captureStdout(t, func() {
		if _, err := runRoot(t, "db", "sql", "shop", "db", "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(table, "25") || !strings.Contains(table, "FALSE") && !strings.Contains(table, "false") {
		t.Errorf("table output changed: %s", table)
	}
}
