package github

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
	"kuso/server/internal/spec"
)

func TestApplyConfigFromRepo_SkipsWhenNoFile(t *testing.T) {
	t.Parallel()
	// fetch returns (nil, false, nil) for every path → not found.
	called := false
	fetch := func(ctx context.Context, owner, repo, ref, path string) ([]byte, bool, error) {
		return nil, false, nil
	}
	apply := func(ctx context.Context, _ *spec.File) error { called = true; return nil }
	err := applyConfigFromRepo(context.Background(), fetch, apply, "o", "r", "sha", "proj")
	if err != nil {
		t.Fatalf("missing file must not error: %v", err)
	}
	if called {
		t.Fatal("apply must not run when kuso.yaml is absent")
	}
}

func TestApplyConfigFromRepo_RejectsProjectMismatch(t *testing.T) {
	t.Parallel()
	fetch := func(ctx context.Context, owner, repo, ref, path string) ([]byte, bool, error) {
		return []byte("project: other\n"), true, nil
	}
	applied := false
	apply := func(ctx context.Context, _ *spec.File) error { applied = true; return nil }
	err := applyConfigFromRepo(context.Background(), fetch, apply, "o", "r", "sha", "proj")
	if err == nil {
		t.Fatal("project mismatch must return an error")
	}
	if applied {
		t.Fatal("apply must not run on project mismatch")
	}
}

func TestApplyConfigFromRepo_AppliesMatchingFile(t *testing.T) {
	t.Parallel()
	fetch := func(ctx context.Context, owner, repo, ref, path string) ([]byte, bool, error) {
		return []byte("project: proj\n"), true, nil
	}
	var got string
	apply := func(ctx context.Context, f *spec.File) error { got = f.Project; return nil }
	if err := applyConfigFromRepo(context.Background(), fetch, apply, "o", "r", "sha", "proj"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got != "proj" {
		t.Fatalf("apply was not called with the parsed file: got %q", got)
	}
}

func TestApplyConfigFromRepo_FallsBackToKusoYml(t *testing.T) {
	t.Parallel()
	// kuso.yaml absent, kuso.yml present → fetch is tried for both
	// paths and the .yml content is applied.
	var paths []string
	fetch := func(ctx context.Context, owner, repo, ref, path string) ([]byte, bool, error) {
		paths = append(paths, path)
		if path == "kuso.yml" {
			return []byte("project: proj\n"), true, nil
		}
		return nil, false, nil
	}
	applied := false
	apply := func(ctx context.Context, _ *spec.File) error { applied = true; return nil }
	if err := applyConfigFromRepo(context.Background(), fetch, apply, "o", "r", "sha", "proj"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !applied {
		t.Fatal("apply must run when kuso.yml is present")
	}
	if len(paths) != 2 || paths[0] != "kuso.yaml" || paths[1] != "kuso.yml" {
		t.Fatalf("expected fetch to try kuso.yaml then kuso.yml, got %v", paths)
	}
}

// SEC-2: a pushed kuso.yaml may only point services at repos the project
// already builds from (or the pushed repo); anything else would get an
// arbitrary App-visible repo cloned into a build the pusher controls.
func TestCheckConfigRepoBinding(t *testing.T) {
	t.Parallel()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/org/app"}}}
	svc := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"repo": map[string]any{"url": "https://github.com/org/Worker.git"}},
	}}
	bound := configBoundRepos(proj, []unstructured.Unstructured{svc}, "org/site")

	for _, repo := range []string{"", "https://github.com/org/app", "https://github.com/org/worker", "https://github.com/org/site", "https://github.com/org/app#apps/web"} {
		f := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api", Repo: repo}}}
		if err := checkConfigRepoBinding(f, bound); err != nil {
			t.Errorf("repo %q refused: %v", repo, err)
		}
	}
	// SEC-1 (2026-11-12): other hosts are held to the same binding.
	for _, repo := range []string{"https://gitlab.com/x/y", "https://attacker.example/org/site"} {
		f := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api", Repo: repo}}}
		if err := checkConfigRepoBinding(f, bound); !errors.Is(err, ErrConfigRepoNotBound) {
			t.Errorf("repo %q: err = %v, want ErrConfigRepoNotBound", repo, err)
		}
	}
	f := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api"}, {Name: "x", Repo: "https://github.com/org/private-b"}}}
	if err := checkConfigRepoBinding(f, bound); !errors.Is(err, ErrConfigRepoNotBound) {
		t.Fatalf("unbound repo: err = %v, want ErrConfigRepoNotBound", err)
	}
}

// SEC-1 (2026-11-10): a push may change how a service runs only when the
// pushed repo builds that service; an image service, or a service on
// another repo, needs `kuso apply` by a project admin.
func TestCheckConfigExecChanges(t *testing.T) {
	t.Parallel()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/org/app"}}}
	worker := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "p-worker"},
		"spec":     map[string]any{"repo": map[string]any{"url": "https://github.com/org/worker"}},
	}}
	tool := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "p-tool"},
		"spec":     map[string]any{"runtime": "image"},
	}}
	svcs := []unstructured.Unstructured{worker, tool}
	f := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api"}, {Name: "worker"}, {Name: "tool"}}}
	plan := func(names ...string) *spec.Plan {
		p := &spec.Plan{}
		for _, n := range names {
			p.ExecChanges = append(p.ExecChanges, spec.ExecChange{Resource: "service:" + n, Fields: []string{"command"}})
		}
		return p
	}

	if err := checkConfigExecChanges(plan("api"), f, proj, svcs, "org/app"); err != nil {
		t.Errorf("own-repo command change refused: %v", err)
	}
	if err := checkConfigExecChanges(plan(), f, proj, svcs, "org/app"); err != nil {
		t.Errorf("no exec changes refused: %v", err)
	}
	for _, name := range []string{"worker", "tool"} {
		if err := checkConfigExecChanges(plan(name), f, proj, svcs, "org/app"); !errors.Is(err, ErrConfigExecNotAllowed) {
			t.Errorf("%s: err = %v, want ErrConfigExecNotAllowed", name, err)
		}
	}
	// SEC-1 (2026-11-12): a push can't repoint another repo's service at
	// the pushed repo (or a lookalike on another host) and then count it
	// as built by the push.
	for _, to := range []string{"https://github.com/org/app", "https://attacker.example/org/app"} {
		ff := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api"}, {Name: "worker", Repo: to}, {Name: "tool"}}}
		if err := checkConfigExecChanges(plan("worker"), ff, proj, svcs, "org/app"); !errors.Is(err, ErrConfigExecNotAllowed) {
			t.Errorf("repoint worker to %s: err = %v, want ErrConfigExecNotAllowed", to, err)
		}
	}
	ff := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "fresh", Repo: "https://attacker.example/org/app"}}}
	if err := checkConfigExecChanges(plan("fresh"), ff, proj, svcs, "org/app"); !errors.Is(err, ErrConfigExecNotAllowed) {
		t.Errorf("new service on lookalike host: err = %v, want ErrConfigExecNotAllowed", err)
	}

	// SEC-3: env changes count on services the pushed repo doesn't build,
	// and no push may wire an existing addon into a service that doesn't
	// use it yet.
	api := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "p-api"},
		"spec":     map[string]any{"subscribedAddons": []any{"cache"}},
	}}
	envSvcs := []unstructured.Unstructured{worker, tool, api}
	envPlan := func(svc, to string, newAddons ...string) *spec.Plan {
		return &spec.Plan{AddonsToCreate: newAddons, Changes: []spec.ResourceChange{{
			Resource: "service:" + svc, Fields: []spec.FieldChange{{Field: "env.X", From: "(unset)", To: to}},
		}}}
	}
	for _, c := range []struct {
		name    string
		plan    *spec.Plan
		refused bool
	}{
		{"own-repo literal", envPlan("api", "(value)"), false},
		{"other-repo literal", envPlan("worker", "(value)"), true},
		{"image service removal", envPlan("tool", "(removed)"), true},
		{"ref to subscribed addon", envPlan("api", "${{ cache.URL }}"), false},
		{"ref to unsubscribed addon", envPlan("api", "${{ db.DATABASE_URL }}"), true},
		{"ref to addon this push creates", envPlan("api", "${{ db.DATABASE_URL }}", "db"), false},
		{"new service with env, other repo", &spec.Plan{ServicesToCreate: []string{"side"}}, true},
		{"subscribe to an existing addon", &spec.Plan{ServicesToUpdate: []string{"api"}}, true},
		{"subscribe to the addon it has", &spec.Plan{ServicesToUpdate: []string{"api"}}, false},
		{"environment override, own repo", &spec.Plan{EnvironmentsToUpdate: []string{"staging"}, Changes: []spec.ResourceChange{{
			Resource: "environment:staging", Fields: []spec.FieldChange{{Field: "api.env.A"}}}}}, false},
		{"environment override, other repo", &spec.Plan{EnvironmentsToCreate: []string{"staging"}}, true},
		{"environment override wires an addon", &spec.Plan{EnvironmentsToCreate: []string{"staging"}}, true},
		{"unchanged environment override, other repo", &spec.Plan{EnvironmentsToUpdate: []string{"staging"}}, false},
	} {
		ff := f
		if list, ok := map[string][]string{"subscribe to an existing addon": {"cache", "db"}, "subscribe to the addon it has": {"cache"}}[c.name]; ok {
			ff = &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "api", Addons: &list}}}
		}
		if env, ok := map[string]map[string]spec.EnvironmentServiceSpec{
			"environment override, own repo":             {"api": {Env: map[string]spec.EnvValue{"A": {Value: "1"}}}},
			"environment override, other repo":           {"worker": {Env: map[string]spec.EnvValue{"A": {Value: "1"}}}},
			"unchanged environment override, other repo": {"worker": {Env: map[string]spec.EnvValue{"A": {Value: "1"}}}},
			"environment override wires an addon":        {"api": {Env: map[string]spec.EnvValue{"A": {Value: "${{ db.DATABASE_URL }}"}}}},
		}[c.name]; ok {
			ff = &spec.File{Project: "p", Services: f.Services, Environments: map[string]spec.EnvironmentSpec{"staging": {Services: env}}}
		}
		if c.name == "new service with env, other repo" {
			ff = &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: "side", Repo: "https://github.com/org/worker",
				Env: map[string]spec.EnvValue{"A": {Value: "1"}}}}}
		}
		err := checkConfigExecChanges(c.plan, ff, proj, envSvcs, "org/app")
		if got := errors.Is(err, ErrConfigExecNotAllowed); got != c.refused {
			t.Errorf("%s: err = %v, want refused=%v", c.name, err, c.refused)
		}
	}
}

func TestConfigPruneAllowed(t *testing.T) {
	t.Parallel()
	if configPruneAllowed(&kube.KusoProject{}) {
		t.Error("prune must be off when configAsCode is unset")
	}
	on := &kube.KusoProject{Spec: kube.KusoProjectSpec{ConfigAsCode: &kube.KusoConfigAsCode{Enabled: true, AllowPrune: true}}}
	if !configPruneAllowed(on) {
		t.Error("allowPrune not honoured")
	}
}

// A push to a service's own repo may drop shared secret keys, not take ones
// the service doesn't get yet: its code would then print them.
func TestCheckConfigExecChanges_SharedKeys(t *testing.T) {
	t.Parallel()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/org/app"}}}
	svc := func(name string, sp map[string]any) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "p-" + name}, "spec": sp}}
	}
	svcs := []unstructured.Unstructured{svc("some", map[string]any{"sharedEnvKeys": []any{"A", "B"}}), svc("all", map[string]any{})}
	for _, c := range []struct {
		name   string
		create bool
		keys   []string
		ok     bool
	}{
		{"some", false, []string{"A"}, true},
		{"some", false, []string{"A", "STRIPE_KEY"}, false},
		{"all", false, []string{"STRIPE_KEY"}, true},
		{"fresh", true, []string{"STRIPE_KEY"}, false},
		{"fresh", true, []string{}, true},
	} {
		f := &spec.File{Project: "p", Services: []spec.ServiceSpec{{Name: c.name, SharedEnvKeys: &c.keys}}}
		plan := &spec.Plan{ServicesToUpdate: []string{c.name}}
		if c.create {
			plan = &spec.Plan{ServicesToCreate: []string{c.name}}
		}
		err := checkConfigExecChanges(plan, f, proj, svcs, "org/app")
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, ErrConfigExecNotAllowed) {
			t.Errorf("%s %v: err = %v, want ok %v", c.name, c.keys, err, c.ok)
		}
	}
}

// Even with every service built from the pushed repo, a push can't do what
// the API keeps for admins: a public port, a quota, a new pooler host.
func TestCheckConfigExecChanges_AdminSettings(t *testing.T) {
	t.Parallel()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/org/app"}}}
	change := func(res, field string) []spec.ExecChange {
		return []spec.ExecChange{{Resource: res, Fields: []string{field}}}
	}
	for name, plan := range map[string]*spec.Plan{
		"public port": {AdminChanges: change("addon:db", "publicTCP")},
		"quota":       {AdminChanges: change("project:p", "quota")},
		"pooler host": {ExecChanges: change("addon:db", "pooler.host")},
	} {
		if err := checkConfigExecChanges(plan, &spec.File{Project: "p"}, proj, nil, "org/app"); !errors.Is(err, ErrConfigExecNotAllowed) {
			t.Errorf("%s: err = %v, want ErrConfigExecNotAllowed", name, err)
		}
	}
}
