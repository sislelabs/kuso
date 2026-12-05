package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// S2: staging's database is its own addon (db-staging); `kuso db … --env
// staging` must reach it without the user naming the copy.
func TestDBCommandsResolveTheEnvironmentsCopy(t *testing.T) {
	addon := func(name, env, source string) map[string]any {
		meta := map[string]any{"name": "shop-" + name, "labels": map[string]any{"kuso.sislelabs.com/project": "shop", "kuso.sislelabs.com/env": env}}
		if source != "" {
			meta["annotations"] = map[string]any{"kuso.sislelabs.com/env-group-source-addon": "shop-" + source}
		}
		return map[string]any{"metadata": meta, "spec": map[string]any{"kind": "postgres"}}
	}
	env := func(group string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": "shop-web-" + group, "labels": map[string]any{"kuso.sislelabs.com/env": group}}}
	}
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body any = map[string]any{"columns": []string{"ok"}, "rows": [][]any{{1}}}
		switch {
		case r.URL.Path == "/api/projects/shop/addons":
			// data-staging is a project addon that merely has the copy's
			// name shape; the recorded source wins over it.
			body = []any{addon("db", "", ""), addon("data", "", ""), addon("data-staging", "", ""),
				addon("box", "staging", "data"), addon("db-staging", "staging", "db"), addon("cache", "", "")}
		case r.URL.Path == "/api/projects/shop/envs":
			body = []any{env("production"), env("staging"), env("qa")}
		case strings.HasSuffix(r.URL.Path, "/sql/tables"):
			body = []any{}
		}
		hits = append(hits, r.Method+" "+r.URL.Path)
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"db", "sql", "shop", "db", "SELECT 1", "--env", "staging"}, "POST /api/projects/shop/addons/db-staging/sql/query"},
		{[]string{"db", "tables", "shop", "db", "--env", "staging"}, "GET /api/projects/shop/addons/db-staging/sql/tables"},
		{[]string{"db", "tables", "shop", "data", "--env", "staging"}, "GET /api/projects/shop/addons/box/sql/tables"},
		{[]string{"db", "tables", "shop", "db", "--env", "production"}, "GET /api/projects/shop/addons/db/sql/tables"},
		{[]string{"db", "tables", "shop", "cache", "--env", "qa"}, "GET /api/projects/shop/addons/cache/sql/tables"},
		{[]string{"db", "tables", "shop", "db-staging", "--env", "staging"}, "GET /api/projects/shop/addons/db-staging/sql/tables"},
		{[]string{"db", "tables", "shop", "nope", "--env", "staging"}, "GET /api/projects/shop/addons/nope/sql/tables"},
	} {
		hits = nil
		captureStdout(t, func() {
			if _, err := runRoot(t, tc.args...); err != nil {
				t.Errorf("%v: %v", tc.args, err)
			}
		})
		if len(hits) == 0 || hits[len(hits)-1] != tc.want {
			t.Errorf("%v: requests %v, want last %q", tc.args, hits, tc.want)
		}
	}

	_, err := runRoot(t, "db", "tables", "shop", "db", "--env", "stagign")
	if err == nil || !strings.Contains(err.Error(), `no environment "stagign"`) || !strings.Contains(err.Error(), "production, staging, qa") {
		t.Errorf("unknown env: %v", err)
	}
}

// Every `kuso db` command that names an addon takes --env.
func TestEveryDBAddonCommandTakesEnv(t *testing.T) {
	enforceArgContracts(rootCmd)
	var walk func(c *cobra.Command)
	n := 0
	walk = func(c *cobra.Command) {
		f := strings.Fields(c.Use)
		if c.Runnable() && len(f) >= 3 && f[1] == "<project>" && f[2] == "<addon>" {
			n++
			if c.Flags().Lookup("env") == nil {
				t.Errorf("%s has no --env", c.CommandPath())
			}
		}
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(dbCmd)
	if n < 8 {
		t.Errorf("found %d db commands that take an addon; the walk is not reaching them", n)
	}
}
