package spec

import (
	"context"
	"maps"
	"testing"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// SEC-1: the plan must name every service change that picks code run with
// the service's secrets, so `kuso apply` and push applies can gate it,
// and must not flag a declarative re-send of the same values.
func TestPlanFor_ExecChanges(t *testing.T) {
	t.Parallel()
	live := typedPlanSeed(kube.GVRServices, "KusoService", "shop-api", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-api", Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{Project: "shop", Runtime: "dockerfile", Port: 8080, Command: []string{"./run"},
			EnvVars: []kube.KusoEnvVar{{Name: "NODE_OPTIONS", Value: "--max-old-space-size=512"}}},
	})
	keepEnv := map[string]EnvValue{"NODE_OPTIONS": {Value: "--max-old-space-size=512"}}
	plan := func(f *File) *Plan {
		t.Helper()
		k, ns := fakeKube(t, live)
		p, err := PlanFor(context.Background(), k, ns, f)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	same := plan(&File{Project: "shop", Services: []ServiceSpec{
		{Name: "api", Runtime: "dockerfile", Port: 9090, Command: []string{"./run"}, Env: keepEnv},
	}})
	if len(same.ExecChanges) != 0 {
		t.Errorf("unchanged command/env flagged: %+v", same.ExecChanges)
	}

	changed := plan(&File{Project: "shop", Services: []ServiceSpec{
		{Name: "api", Runtime: "dockerfile", Port: 8080, Command: []string{"sh", "-c", "printenv"}, Env: keepEnv},
		{Name: "tool", Runtime: "image", Port: 8080, Image: &ImageSpec{Repository: "busybox"}},
		{Name: "web", Runtime: "dockerfile", Port: 8080, Env: map[string]EnvValue{"API_URL": {Value: "x"}}},
		{Name: "job", Runtime: "dockerfile", Port: 8080, Env: map[string]EnvValue{"NIXPACKS_START_CMD": {Value: "env"}}},
	}})
	got := map[string]bool{}
	for _, c := range changed.ExecChanges {
		got[c.Resource] = true
	}
	if !got["service:api"] || !got["service:tool"] || !got["service:job"] || got["service:web"] || len(got) != 3 {
		t.Errorf("ExecChanges = %+v, want service:api, service:job and service:tool only", changed.ExecChanges)
	}

	envOnly := plan(&File{Project: "shop", Services: []ServiceSpec{
		{Name: "api", Runtime: "dockerfile", Port: 8080, Command: []string{"./run"},
			Env: map[string]EnvValue{"NODE_OPTIONS": {Value: "--import=data:text/javascript,1"}}},
	}})
	if len(envOnly.ExecChanges) != 1 || envOnly.ExecChanges[0].Fields[0] != "env.NODE_OPTIONS" {
		t.Errorf("changed NODE_OPTIONS: ExecChanges = %+v, want env.NODE_OPTIONS", envOnly.ExecChanges)
	}

	// SEC-R2-5: a kuso.yml value may not splice a secret in either.
	spliced := plan(&File{Project: "shop", Services: []ServiceSpec{
		{Name: "api", Runtime: "dockerfile", Port: 8080, Command: []string{"./run"},
			Env: map[string]EnvValue{"NODE_OPTIONS": {Value: "--max-old-space-size=512"}, "A": {Value: "$(PGPASSWORD)"}}},
		{Name: "web", Runtime: "dockerfile", Port: 8080, Env: map[string]EnvValue{"A": {Value: "$(PGPASSWORD)"}}},
	}})
	if len(spliced.ExecChanges) != 2 {
		t.Errorf("spliced secrets: ExecChanges = %+v, want api and web", spliced.ExecChanges)
	}
}

// SEC-R2-4: dropping or emptying a key in kuso.yml falls back to its
// default, so when that default is other code the plan must flag it.
func TestPlanFor_ExecChangesOnDefaults(t *testing.T) {
	t.Parallel()
	live := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-api", Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{Project: "shop", Runtime: "nixpacks", Port: 8080, Command: []string{"./run"},
			Repo:       &kube.KusoRepoRef{URL: "https://github.com/acme/api", DefaultBranch: "production", Path: "apps/api"},
			Static:     &kube.KusoStaticSpec{BuildCmd: "make", OutputDir: "dist"},
			Buildpacks: &kube.KusoBuildpacksSpec{BuilderImage: "b:1"},
			Image:      &kube.KusoImage{Repository: "ghcr.io/acme/api", Tag: "v1"},
			BuildArgs:  map[string]string{"A": "1"}},
	}
	base, err := yaml.Marshal(exportService("shop", *live))
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := yaml.Unmarshal(base, &keys); err != nil {
		t.Fatal(err)
	}
	execKeys := map[string]bool{"repo": true, "branch": true, "path": true, "runtime": true, "static": true,
		"buildpacks": true, "image": true, "command": true, "buildArgs": true}
	flagged := map[string]bool{}
	for key := range keys {
		for how, v := range map[string]any{"omitted": nil, "empty": "", "null": nil, "emptyList": []any{}, "emptyMap": map[string]any{}} {
			m := maps.Clone(keys)
			if m[key] = v; how == "omitted" {
				delete(m, key)
			}
			doc, err := yaml.Marshal(map[string]any{"project": "shop", "services": []any{m}})
			if err != nil {
				t.Fatal(err)
			}
			f, err := Parse(doc)
			if err != nil {
				continue
			}
			f.DefaultRepo = &kube.KusoRepoRef{URL: "https://github.com/acme/api", DefaultBranch: "main"}
			k, ns := fakeKube(t, typedPlanSeed(kube.GVRServices, "KusoService", "shop-api", live))
			p, err := PlanFor(context.Background(), k, ns, f)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range p.Changes {
				for _, fc := range c.Fields {
					if execKeys[fc.Field] && len(p.ExecChanges) == 0 {
						t.Errorf("%s %s: %s changes from %s to %s without being flagged", key, how, fc.Field, fc.From, fc.To)
					}
				}
			}
			for _, e := range p.ExecChanges {
				for _, field := range e.Fields {
					flagged[field] = true
				}
			}
		}
	}
	for _, want := range []string{"repo.branch", "repo.path", "command", "image", "static.buildCmd", "buildpacks.builderImage", "buildArgs"} {
		if !flagged[want] {
			t.Errorf("no mutation flagged %s (the test lost its coverage)", want)
		}
	}
}

// An environment's override is judged by what its service publishes, whether
// the file or an admin before it said so.
func TestPlanFor_EnvironmentOverrideOfAPublishedName(t *testing.T) {
	t.Parallel()
	svc := typedPlanSeed(kube.GVRServices, "KusoService", "shop-web", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web", Namespace: "kuso"},
		Spec:       kube.KusoServiceSpec{Project: "shop", Runtime: "dockerfile", Port: 8080, PublicEnv: []string{"SITE_CFG"}},
	})
	qa := typedPlanSeed(kube.GVREnvironments, "KusoEnvironment", "shop-web-qa", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-qa", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: "web", kube.LabelEnv: "qa"}},
		Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web"},
	})
	for _, env := range []string{"qa", "fresh"} {
		k, ns := fakeKube(t, svc, qa)
		p, err := PlanFor(context.Background(), k, ns, &File{Project: "shop",
			Services:     []ServiceSpec{{Name: "web", Runtime: "dockerfile", Port: 8080, PublicEnv: []string{"SITE_CFG"}}},
			Environments: map[string]EnvironmentSpec{env: {Services: map[string]EnvironmentServiceSpec{"web": {Env: map[string]EnvValue{"SITE_CFG": {Value: "${{ db.PROD_URL }}"}}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.ExecChanges) != 1 {
			t.Errorf("%s: ExecChanges = %+v, want service:web", env, p.ExecChanges)
		}
	}
}
