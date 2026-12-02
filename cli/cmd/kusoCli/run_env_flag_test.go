package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func resetRunFlags(t *testing.T) {
	t.Cleanup(func() {
		runSetEnvFlags, runEnvName, runListEnv, runAllowProdData = nil, "", "", false
		for _, n := range []string{"set-env", "env", "allow-production-data"} {
			runCmd.Flags().Lookup(n).Changed = false
		}
		runListCmd.Flags().Lookup("env").Changed = false
	})
}

func TestRunSetEnvFlagParsing(t *testing.T) {
	resetRunFlags(t)
	if err := runCmd.Flags().Parse([]string{"-e", "A=1", "--set-env", "B=2", "--env", "staging"}); err != nil {
		t.Fatal(err)
	}
	got, err := parseRunEnvFlags(runSetEnvFlags)
	if err != nil {
		t.Fatal(err)
	}
	want := []kusoApi.RunEnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}}
	if !reflect.DeepEqual(got, want) || runEnvName != "staging" {
		t.Errorf("got %+v in %q, want %+v in staging", got, runEnvName, want)
	}
}

func TestRunSetEnvRejectsBarePair(t *testing.T) {
	if _, err := parseRunEnvFlags([]string{"staging"}); err == nil {
		t.Error("want KEY=VALUE error for a bare word")
	}
}

// --env must never end up as a production run: not on a server that doesn't
// know it, and not with the old KEY=VALUE meaning.
func TestRunEnvNamesAnEnvironment(t *testing.T) {
	resetRunFlags(t)
	var got []string
	old := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/projects/shop/services" {
			_, _ = io.WriteString(w, `[]`) // the env copy lookup
			return
		}
		got = append(got, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if old && strings.Contains(r.URL.Path, "/envs/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no API route POST /x"}`)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"name":"r1"}}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	run := func(args ...string) error {
		got = nil
		runEnvName, runSetEnvFlags = "", nil
		_, err := runRoot(t, append([]string{"run"}, args...)...)
		return err
	}
	if err := run("shop", "api", "--env", "staging", "--", "seed"); err != nil || len(got) != 1 || got[0] != "POST /api/projects/shop/services/api/envs/staging/runs" {
		t.Errorf("--env staging: %v %v", got, err)
	}
	if err := run("list", "shop", "api", "--env", "staging"); err != nil || len(got) != 1 || got[0] != "GET /api/projects/shop/services/api/envs/staging/runs" {
		t.Errorf("list --env staging: %v %v", got, err)
	}
	if err := run("shop", "api", "--env", "FOO=bar", "--", "seed"); err == nil || len(got) != 0 || !strings.Contains(err.Error(), "--set-env FOO=bar") {
		t.Errorf("--env FOO=bar: %v %v", got, err)
	}
	old = true
	if err := run("shop", "api", "--env", "staging", "--", "seed"); err == nil || len(got) != 1 || !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("old server: %v %v", got, err)
	}
}
