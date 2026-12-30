package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// copyProject is a fake kuso server for one project with a service and its
// staging copy (the env group's clone, <svc>-staging).
type copyProject struct {
	project, service string
	mu               sync.Mutex
	paths            []string
}

func (f *copyProject) copyName() string { return f.service + "-staging" }

func (f *copyProject) services() []map[string]any {
	p := f.project
	return []map[string]any{
		{"metadata": map[string]any{"name": p + "-" + f.service, "labels": map[string]any{
			"kuso.sislelabs.com/project": p, "kuso.sislelabs.com/service": f.service}}},
		{"metadata": map[string]any{"name": p + "-" + f.copyName(),
			"labels":      map[string]any{"kuso.sislelabs.com/project": p, "kuso.sislelabs.com/service": f.copyName(), "kuso.sislelabs.com/env": "staging"},
			"annotations": map[string]any{"kuso.sislelabs.com/env-group-source-service": p + "-" + f.service}}},
	}
}

func (f *copyProject) envs() []map[string]any {
	p := f.project
	env := func(svc, group string, ann map[string]any) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": p + "-" + svc + "-production", "annotations": ann,
				"labels": map[string]any{"kuso.sislelabs.com/project": p, "kuso.sislelabs.com/service": svc, "kuso.sislelabs.com/env": group}},
			"spec":   map[string]any{"service": p + "-" + svc, "kind": "production", "runtime": "dockerfile"},
			"status": map[string]any{"state": "running"},
		}
	}
	return []map[string]any{
		env(f.service, "production", nil),
		env(f.copyName(), "staging", map[string]any{"kuso.sislelabs.com/env-group-source-service": p + "-" + f.service}),
	}
}

func (f *copyProject) serve(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		path := r.URL.Path
		if r.Method == http.MethodDelete {
			path = r.URL.RequestURI()
		}
		f.paths = append(f.paths, r.Method+" "+path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		base := "/api/projects/" + f.project
		var body any = map[string]any{}
		if strings.HasSuffix(r.URL.Path, "/deploy-checks") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case r.URL.Path == base:
			body = map[string]any{"project": map[string]any{"metadata": map[string]any{"name": f.project}},
				"services": f.services(), "environments": f.envs()}
		case r.URL.Path == base+"/addons" || r.URL.Path == base+"/env-groups" || strings.HasSuffix(r.URL.Path, "/summary"):
			body = []any{}
		case r.URL.Path == base+"/services":
			body = f.services()
		case r.URL.Path == base+"/envs":
			body = f.envs()
		case strings.HasSuffix(r.URL.Path, "/builds") && r.Method == http.MethodPost:
			body = map[string]any{"id": "b1", "branch": "staging", "status": "pending"}
		case strings.HasSuffix(r.URL.Path, "/builds"):
			body = []map[string]any{{"id": "b1", "branch": "staging", "status": "succeeded", "liveEnvs": f.liveEnvs(r.URL.Path)}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
}

// liveEnvs is the env group a build of the service in path runs on.
func (f *copyProject) liveEnvs(path string) []string {
	if strings.Contains(path, "/services/"+f.copyName()+"/") {
		return []string{"staging"}
	}
	return []string{"production"}
}

// hit reports whether a request went to a path under the service named.
func (f *copyProject) hit(svc string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if strings.Contains(p, "/services/"+svc+"/") || strings.HasSuffix(p, "/services/"+svc) {
			return true
		}
	}
	return false
}

// Every command that waits for a deploy works on a staging copy, whether it
// is named as <svc> --env staging or by the copy's own name.
func TestWaitingCommandsOnAStagingCopy(t *testing.T) {
	for _, proj := range []struct{ project, service string }{{"shop", "web"}, {"simp-todo", "simp-todo"}} {
		svc, cp := proj.service, proj.service+"-staging"
		cases := [][]string{
			{"build", "trigger", "{p}", cp, "--follow"},
			{"build", "trigger", "{p}", svc, "--env", "staging", "--follow"},
			{"build", "wait", "{p}", cp},
			{"build", "wait", "{p}", svc, "--env", "staging"},
			{"rollout", "wait", "{p}", cp},
			{"rollout", "wait", "{p}", svc, "--env", "staging"},
			{"service", "restart", "{p}", cp, "--wait"},
			{"service", "restart", "{p}", svc, "--env", "staging", "--wait"},
			{"service", "start", "{p}", cp, "--wait"},
			{"service", "start", "{p}", svc, "--env", "staging", "--wait"},
			{"env", "set", "{p}", cp, "A=1", "--wait"},
			{"env", "set", "{p}", svc, "A=1", "--env", "staging", "--wait"},
			{"env", "unset", "{p}", svc, "A", "--env", "staging", "--wait", "--yes"},
			{"service", "set", "{p}", cp, "--port", "8080", "--wait"},
			{"service", "set", "{p}", svc, "--env", "staging", "--port", "8080", "--wait"},
			{"service", "file", "rm", "{p}", svc, "/a", "--env", "staging", "--wait", "--yes"},
		}
		for _, args := range cases {
			name := proj.project + " " + strings.Join(args, " ")
			t.Run(name, func(t *testing.T) {
				fakeClock(t)
				f := &copyProject{project: proj.project, service: proj.service}
				f.serve(t)
				for i := range args {
					args[i] = strings.ReplaceAll(args[i], "{p}", proj.project)
				}
				var err error
				out := captureStdout(t, func() { _, err = runRoot(t, args...) })
				if err != nil {
					t.Fatalf("err = %v\n%s", err, out)
				}
				// rollout wait reads only the project's env list.
				if args[0] != "rollout" && !f.hit(cp) {
					t.Errorf("no request reached the copy %s: %v", cp, f.paths)
				}
				if f.hit(svc) {
					t.Errorf("a request reached production's %s: %v", svc, f.paths)
				}
				if strings.Contains(out, fmt.Sprintf("%s (", cp)) {
					t.Errorf("output names the copy %s instead of %s (staging):\n%s", cp, svc, out)
				}
			})
		}
	}
}

// Every command that takes a service takes --env and goes through the copy
// resolution, so the next command added can't miss it.
func TestEveryServiceCommandResolvesEnvCopies(t *testing.T) {
	enforceArgContracts(rootCmd)
	n := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		fields := strings.Fields(c.Use)
		if c.Runnable() && len(fields) >= 3 && fields[1] == "<project>" && (fields[2] == "<service>" || fields[2] == "[service]") &&
			!slices.ContainsFunc(envCopySkip, func(p string) bool { return c.CommandPath() == p || strings.HasPrefix(c.CommandPath(), p+" ") }) {
			n++
			if c.Annotations[envCopyWrapped] == "" {
				t.Errorf("%s does not resolve env copies", c.CommandPath())
			}
			if c.Flags().Lookup("env") == nil {
				t.Errorf("%s has no --env", c.CommandPath())
			}
		}
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(rootCmd)
	if n < 80 {
		t.Fatalf("only %d service commands found; the Use parsing broke", n)
	}
}

func TestResolveServiceEnv(t *testing.T) {
	f := &copyProject{project: "shop", service: "web"}
	f.serve(t)
	for _, tc := range []struct {
		svc, env   string
		hasEnvFlag bool
		want, err  string
	}{
		{"web", "staging", true, "web-staging", ""},
		{"shop-web", "staging", false, "web-staging", ""},
		{"web-staging", "", true, "web-staging", ""},
		{"web-staging", "staging", false, "web-staging", ""},
		{"web-staging", "qa", true, "", "web-staging is the staging environment of web"},
		{"web-staging", "production", true, "", "web-staging is the staging environment of web"},
		{"web-staging", "production", false, "", "web-staging is the staging environment of web"},
		// A service with a dash that isn't a copy, on a whole-service command.
		{"web", "", false, "", ""},
		{"api-worker", "", false, "", ""},
		{"web", "qa", false, "", "web has no qa copy"},
		// A per-service environment of web: the server resolves it.
		{"web", "qa", true, "", ""},
		{"api", "staging", false, "", ""},
	} {
		got, err := resolveServiceEnv("shop", tc.svc, tc.env, tc.hasEnvFlag)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s --env %s: err = %v, want %q", tc.svc, tc.env, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s --env %s: %v", tc.svc, tc.env, err)
			continue
		}
		name := ""
		if got != nil {
			name = got.name
		}
		if name != tc.want {
			t.Errorf("%s --env %s: %q, want %q", tc.svc, tc.env, name, tc.want)
		}
	}
}

// Where a user looks at a project, staging is an environment of web, not a
// second service called web-staging.
func TestCopiesShowAsEnvironmentsOfTheirService(t *testing.T) {
	for _, tc := range []struct {
		args          []string
		want, notWant []string
	}{
		{[]string{"status", "shop"}, []string{"service web ", "  staging  ", "last build (staging):"}, []string{"web-staging"}},
		{[]string{"get", "services", "shop"}, []string{"staging: Live"}, []string{"web-staging"}},
		{[]string{"build", "list", "shop", "web"}, []string{"staging environment:"}, nil},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			f := &copyProject{project: "shop", service: "web"}
			f.serve(t)
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, tc.args...) })
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(out, w) {
					t.Errorf("output has %q:\n%s", w, out)
				}
			}
		})
	}
}

// A copy named as itself acts in its own environment, not in production.
func TestCopyNamedAsItselfDefaultsToItsEnvironment(t *testing.T) {
	f := &copyProject{project: "shop", service: "web"}
	f.serve(t)
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "build", "rollback", "shop", "web-staging", "--previous", "--yes") })
	if err == nil || strings.Contains(err.Error(), "production") {
		t.Errorf("rollback --previous of the copy looked at production: %v", err)
	}
	out := captureStdout(t, func() { _, err = runRoot(t, "service", "restart", "shop", "web-staging") })
	if err != nil || !strings.Contains(out, "shop/web (staging)") {
		t.Errorf("restart: %v\n%s", err, out)
	}
}

// Deleting web takes its staging environment along, so it needs
// --with-environments.
func TestServiceDeleteNamesItsEnvironments(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		deletes string
		out     string
	}{
		{[]string{"service", "delete", "shop", "web", "--yes"}, "", "deletes it from the staging environment"},
		{[]string{"service", "delete", "shop", "web", "--yes", "--with-environments"}, "/api/projects/shop/services/web?withEnvironments=true", "shop/web and its staging environment deleted"},
		{[]string{"service", "delete", "shop", "web-staging", "--yes"}, "/api/projects/shop/services/web-staging", "deleted the staging environment of shop/web"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Cleanup(func() { serviceDeleteYes, serviceDeleteWithEnvs = false, false })
			f := &copyProject{project: "shop", service: "web"}
			f.serve(t)
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, tc.args...) })
			if refused := tc.deletes == ""; (err != nil) != refused {
				t.Fatal(err)
			} else if refused {
				out = err.Error()
			}
			var deleted []string
			for _, p := range f.paths {
				if d, ok := strings.CutPrefix(p, "DELETE "); ok {
					deleted = append(deleted, d)
				}
			}
			if strings.Join(deleted, " ") != tc.deletes {
				t.Errorf("deleted %v, want %s", deleted, tc.deletes)
			}
			if !strings.Contains(out, tc.out) {
				t.Errorf("output lacks %q:\n%s", tc.out, out)
			}
		})
	}
}

// A server before v0.61 deletes the copies along, so a delete that can't see
// them isn't sent.
func TestServiceDeleteNeedsTheListOfCopies(t *testing.T) {
	t.Cleanup(func() { serviceDeleteYes, api = false, nil })
	deleted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deleted = deleted || r.Method == http.MethodDelete
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "")
	if _, err := runRoot(t, "service", "delete", "shop", "web", "--yes"); err == nil || deleted || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Fatalf("deleted=%v, err = %v", deleted, err)
	}
}

// The old environment spellings still run and name the new command, which
// takes the same arguments.
func TestOldEnvironmentSpellingsNameTheNewCommand(t *testing.T) {
	for _, old := range [][]string{
		{"env-group", "list", "shop"},
		{"env-group", "set-branch", "shop", "staging", "web", "dev"},
		{"project", "env", "delete", "shop", "shop-web-qa", "--yes"},
	} {
		f := &copyProject{project: "shop", service: "web"}
		f.serve(t)
		orig := os.Stderr
		r, w, _ := os.Pipe()
		os.Stderr = w
		var err error
		captureStdout(t, func() { _, err = runRoot(t, old...) })
		_ = w.Close()
		os.Stderr = orig
		b, _ := io.ReadAll(r)
		if err != nil {
			t.Fatalf("%v: %v", old, err)
		}
		i := slices.Index(old, "env") + 1
		if old[0] == "env-group" {
			i = 1
		}
		want := "kuso environment " + strings.Join(slices.DeleteFunc(slices.Clone(old[i:]), func(s string) bool { return s == "--yes" }), " ")
		if !strings.Contains(string(b), want) {
			t.Errorf("%v: stderr %q lacks %q", old, b, want)
		}
		if _, _, err := rootCmd.Find(strings.Fields(want)[1:]); err != nil {
			t.Errorf("%s: %v", want, err)
		}
	}
	envDeleteYes = false
}

func TestStatusJSONNamesACopysEnvironment(t *testing.T) {
	f := &copyProject{project: "shop", service: "web"}
	f.serve(t)
	t.Cleanup(func() { statusOutput = "table" })
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "status", "shop", "-o", "json") })
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services []struct {
			Name, EnvironmentOf string
		}
		Environments []struct {
			Name, ServiceName string
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err, out)
	}
	var envs []string
	for _, e := range doc.Environments {
		envs = append(envs, e.ServiceName+"/"+e.Name)
	}
	slices.Sort(envs)
	if strings.Join(envs, " ") != "web/production web/staging" {
		t.Errorf("environments %v", envs)
	}
	for _, s := range doc.Services {
		if s.Name == "web-staging" && s.EnvironmentOf != "web" {
			t.Errorf("copy has environmentOf %q", s.EnvironmentOf)
		}
	}
}

// `environment add shop web qa` makes an environment that is not a copy, and
// commands without an --env of their own refused it, the read-only ones
// with advice to change a setting.
func TestReadCommandsTakeAPerServiceEnvironment(t *testing.T) {
	enforceArgContracts(rootCmd)
	f := &copyProject{project: "shop", service: "web"}
	f.serve(t)
	t.Cleanup(func() {
		_ = buildListCmd.Flags().Set("env", "")
		_ = serviceStopCmd.Flags().Set("env", "")
	})

	if err := buildListCmd.Flags().Set("env", "qa"); err != nil {
		t.Fatal(err)
	}
	var note strings.Builder
	buildListCmd.SetErr(&note)
	t.Cleanup(func() { buildListCmd.SetErr(nil) })
	if err := buildListCmd.RunE(buildListCmd, []string{"shop", "web"}); err != nil {
		t.Errorf("build list --env qa: %v", err)
	}
	if !f.hit("web") || !strings.Contains(note.String(), "shows the whole service") {
		t.Errorf("build list --env qa must list web's builds and say --env did not narrow them; note %q", note.String())
	}

	if err := serviceStopCmd.Flags().Set("env", "qa"); err != nil {
		t.Fatal(err)
	}
	err := serviceStopCmd.RunE(serviceStopCmd, []string{"shop", "web"})
	if err == nil || !strings.Contains(err.Error(), "changes the whole service") {
		t.Errorf("service stop --env qa must still be refused, got %v", err)
	}
}
