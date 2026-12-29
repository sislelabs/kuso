package spec

import (
	"context"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

func mustParse(t *testing.T, body string) *File {
	t.Helper()
	f, err := Parse([]byte("apiVersion: kuso/v1\nproject: shop\n" + body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return f
}

func mustApply(t *testing.T, k *kube.Client, r *Reconciler, f *File) *Plan {
	t.Helper()
	plan := mustPlan(t, k, f)
	res, err := r.Apply(context.Background(), plan, f, ApplyOpts{})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	return plan
}

func mustPlan(t *testing.T, k *kube.Client, f *File) *Plan {
	t.Helper()
	plan, err := PlanFor(context.Background(), k, "kuso", f)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

func change(p *Plan, resource, field string) *FieldChange {
	for _, c := range p.Changes {
		if c.Resource != resource {
			continue
		}
		for i := range c.Fields {
			if c.Fields[i].Field == field {
				return &c.Fields[i]
			}
		}
	}
	return nil
}

func execNoted(p *Plan, resource, field string) bool {
	return slices.ContainsFunc(p.ExecChanges, func(c ExecChange) bool { return c.Resource == resource && slices.Contains(c.Fields, field) })
}

// A file written before these fields existed must not reset what the UI set.
func TestApply_FieldsLeftOutAreKept(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, `
services:
  - name: web
    runtime: dockerfile
    healthcheck: {path: /healthz}
    snapshotBeforeDeploy: true
    release: {command: [m]}
    addons: [db]
    crons: [{name: nightly, schedule: '0 3 * * *', command: [x]}]
addons: [{name: db, kind: postgres}]
environments: {staging: {services: {web: {branch: develop, env: {A: b}}}}}
`))
	old := mustParse(t, `
prune: true
services: [{name: web, runtime: dockerfile, release: {command: [m]}}]
addons: [{name: db, kind: postgres}]
`)
	if d := planDiff(mustPlan(t, k, old)); d != "" {
		t.Fatalf("an older file changes something: %s", d)
	}
}

func TestPlan_ServiceCronsFollowPrune(t *testing.T) {
	k, r := idempotenceHarness(t)
	two := "services: [{name: web, runtime: dockerfile, crons: [{name: a, schedule: '@daily', command: [x]}, {name: b, schedule: '@daily', command: [y]}]}]\n"
	p := mustApply(t, k, r, mustParse(t, two))
	if !slices.Equal(p.CronsToCreate, []string{"web/a", "web/b"}) || !execNoted(p, "service:web", "crons.a") {
		t.Fatalf("create: %v exec %+v", p.CronsToCreate, p.ExecChanges)
	}
	one := "services: [{name: web, runtime: dockerfile, crons: [{name: a, schedule: '@hourly', command: [x]}]}]\n"
	p = mustPlan(t, k, mustParse(t, one))
	if !slices.Equal(p.CronsToUpdate, []string{"web/a"}) || len(p.CronsToDelete) != 0 || !slices.Contains(p.WouldDelete, "cron:web/b") {
		t.Errorf("without prune: update %v delete %v would %v", p.CronsToUpdate, p.CronsToDelete, p.WouldDelete)
	}
	if len(p.ExecChanges) != 0 {
		t.Errorf("a schedule change runs no new code: %+v", p.ExecChanges)
	}
	f := mustParse(t, "prune: true\n"+one)
	if p = mustApply(t, k, r, f); !slices.Equal(p.CronsToDelete, []string{"web/b"}) {
		t.Errorf("with prune: %v", p.CronsToDelete)
	}
	if d := planDiff(mustPlan(t, k, f)); d != "" {
		t.Errorf("after prune: %s", d)
	}
	cmd := mustPlan(t, k, mustParse(t, strings.Replace(one, "[x]", "[printenv]", 1)))
	if !execNoted(cmd, "service:web", "crons.a.command") {
		t.Errorf("a command change is not gated: %+v", cmd.ExecChanges)
	}
}

func TestPlan_Environments(t *testing.T) {
	k, r := idempotenceHarness(t)
	base := "services: [{name: web, runtime: dockerfile, env: {LOG_LEVEL: info}}]\naddons: [{name: db, kind: postgres}, {name: cache, kind: redis}]\n"
	f := mustParse(t, base+`
environments:
  staging:
    addons: {cache: shared}
    services: {web: {branch: develop, env: {LOG_LEVEL: debug, URL: '${{ db.DATABASE_URL }}'}}}
`)
	p := mustApply(t, k, r, f)
	if !slices.Equal(p.EnvironmentsToCreate, []string{"staging"}) || !execNoted(p, "service:web", "environments.staging.branch") {
		t.Fatalf("create %v exec %+v", p.EnvironmentsToCreate, p.ExecChanges)
	}

	// The reference landed on staging's own database.
	env, err := r.Projects.ResolveDeployEnv(context.Background(), "shop", "web", "staging")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range env.Spec.EnvVars {
		got[v.Name] = v.Value
		if ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any); ok {
			got[v.Name] = ref["name"].(string)
		}
	}
	if got["LOG_LEVEL"] != "debug" || got["URL"] != "shop-db-staging-conn" || env.Spec.Branch != "develop" {
		t.Errorf("staging env %v branch %s", got, env.Spec.Branch)
	}

	exported, err := Export(context.Background(), k, "kuso", "shop")
	if err != nil {
		t.Fatal(err)
	}
	st := exported.Environments["staging"]
	if st.Addons["cache"] != "shared" || st.Addons["db"] != "" || st.Services["web"].Branch != "develop" ||
		st.Services["web"].Env["URL"].Value != "${{ db.DATABASE_URL }}" || st.Services["web"].Env["LOG_LEVEL"].Value != "debug" {
		t.Errorf("export %+v", st)
	}
	if len(exported.Services) != 1 || len(exported.Addons) != 2 {
		t.Errorf("the copies leaked into the project's own lists: %+v %+v", exported.Services, exported.Addons)
	}

	// Dropping an override is destructive; it is not a prune.
	fewer := mustParse(t, base+"environments: {staging: {services: {web: {env: {LOG_LEVEL: debug}}}}}\n")
	p = mustPlan(t, k, fewer)
	if c := change(p, "environment:staging", "web.env.URL"); c == nil || !c.Destructive {
		t.Errorf("removed override: %+v", p.Changes)
	}
	if change(p, "environment:staging", "web.branch") != nil {
		t.Error("a branch left out was reset")
	}
	mustApply(t, k, r, fewer)
	if d := planDiff(mustPlan(t, k, fewer)); d != "" {
		t.Errorf("after dropping the override: %s", d)
	}

	// Masked values (an export without secrets:read) keep what is stored.
	masked := mustParse(t, base+"environments: {staging: {services: {web: {env: {LOG_LEVEL: '"+projects.EnvMaskSentinel+"'}}}}}\n")
	if d := planDiff(mustPlan(t, k, masked)); d != "" {
		t.Errorf("masked value: %s", d)
	}

	// A Secret reference the file can't express survives export and apply.
	if _, err := r.Projects.(*projects.Service).Kube.UpdateKusoEnvironmentWithRetry(context.Background(), "kuso", env.Name, func(e *kube.KusoEnvironment) error {
		e.Spec.EnvOverrides = append(e.Spec.EnvOverrides, "TOKEN")
		e.Spec.EnvVars = append(e.Spec.EnvVars, kube.KusoEnvVar{Name: "TOKEN", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "hand-made", "key": "k"}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if exported, err = Export(context.Background(), k, "kuso", "shop"); err != nil {
		t.Fatal(err)
	}
	if d := planDiff(mustPlan(t, k, exported)); d != "" {
		t.Errorf("hand-made Secret reference: %s", d)
	}

	// Never deleted, whatever the file says.
	p = mustPlan(t, k, mustParse(t, "prune: true\n"+base+"environments: {}\n"))
	if d := planDiff(p); d != "" {
		t.Errorf("an unlisted environment: %s", d)
	}

	p = mustPlan(t, k, mustParse(t, base+"environments: {staging: {services: {nope: {branch: x}}}}\n"))
	if len(p.Errors) != 1 || p.Errors[0].Resource != "environment:staging" {
		t.Errorf("unknown service: %+v", p.Errors)
	}
	p = mustPlan(t, k, mustParse(t, base+"environments: {staging: {services: {web: {env: {NODE_OPTIONS: '--require /x', LOG_LEVEL: debug}}}}}\n"))
	if len(p.ExecChanges) == 0 {
		t.Error("an override that loads code is not gated")
	}
}

func TestParse_EnvironmentRefusals(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"environments: {production: {}}",
		"environments: {pr-7: {}}",
		"environments: {'Bad Name': {}}",
		"environments: {staging: {sharedKeys: maybe}}",
		"environments: {staging: {addons: {db: copy}}}",
		"environments: {staging: {services: {web: {env: {A: ''}}}}}",
		"environments: {staging: {services: {web: {env: {A: {generate: hex32}}}}}}",
		"environments: {staging: {services: {web: {env: {A: '${{ api.URL }}'}}}}}",
		"environments: {staging: {nope: 1}}",
		"services: [{name: web, runtime: dockerfile, fromService: api}]",
		"services: [{name: web, crons: [{name: a, schedule: '@daily'}]}]",
		"services: [{name: web, crons: [{name: a, schedule: 'never', command: [x]}]}]",
		"services: [{name: web, crons: [{name: a, schedule: '@daily', command: [x]}, {name: a, schedule: '@daily', command: [x]}]}]",
	} {
		if _, err := Parse([]byte("project: shop\n" + body + "\n")); err == nil {
			t.Errorf("accepted: %s", body)
		}
	}
}

func TestPlan_AddonUpdates(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, "addons: [{name: db, kind: postgres, storageSize: 5Gi, pooler: {enabled: true}, backup: {schedule: '0 3 * * *', retentionDays: 30}}]\n"))

	grow := mustParse(t, "addons: [{name: db, kind: postgres, storageSize: 10Gi, backup: {schedule: '0 4 * * *'}}]\n")
	p := mustPlan(t, k, grow)
	if !slices.Equal(p.AddonsToUpdate, []string{"db"}) {
		t.Fatalf("update %v changes %+v", p.AddonsToUpdate, p.Changes)
	}
	if c := change(p, "addon:db", "storageSize"); c == nil || c.Destructive {
		t.Errorf("storage: %+v", c)
	}
	if c := change(p, "addon:db", "backup"); c == nil || c.Destructive {
		t.Errorf("a later hour loses nothing: %+v", c)
	}
	if change(p, "addon:db", "pooler") != nil {
		t.Error("a pooler left out was turned off")
	}
	// A push may not do what loses something, unless the project allows it.
	risky := mustPlan(t, k, mustParse(t, "addons: [{name: db, kind: postgres, storageSize: 10Gi, backup: {schedule: ''}}]\n"))
	if held := risky.HoldAddonLosses(); !slices.Equal(held, []string{"db"}) || len(risky.AddonsToUpdate) != 0 {
		t.Errorf("held %v, still updating %v", held, risky.AddonsToUpdate)
	}
	if p.HoldAddonLosses() != nil || !slices.Equal(p.AddonsToUpdate, []string{"db"}) {
		t.Error("a harmless update was held")
	}
	for _, c := range []struct{ body, field string }{
		{"backup: {schedule: ''}", "backup"},
		{"backup: {schedule: '0 3 * * *', retentionDays: 7}", "backup"},
		{"pooler: {enabled: false}", "pooler"},
	} {
		p := mustPlan(t, k, mustParse(t, "addons: [{name: db, kind: postgres, "+c.body+"}]\n"))
		if got := change(p, "addon:db", c.field); got == nil || !got.Destructive || len(p.AddonsToUpdate) != 1 {
			t.Errorf("%s: %+v", c.body, p.Changes)
		}
	}
	for _, body := range []string{"storageSize: 1Gi", "size: large", "ha: true", "tls: require"} {
		p := mustPlan(t, k, mustParse(t, "addons: [{name: db, kind: postgres, "+body+"}]\n"))
		if len(p.AddonsToUpdate) != 0 || len(p.Changes) != 1 || !p.Changes[0].NotApplied {
			t.Errorf("%s must be reported and left alone: update %v changes %+v", body, p.AddonsToUpdate, p.Changes)
		}
	}
}

func TestPlan_ServiceAddons(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, "services: [{name: web, runtime: dockerfile}]\naddons: [{name: db, kind: postgres}, {name: cache, kind: redis}]\n"))
	f := mustParse(t, "services: [{name: web, runtime: dockerfile, addons: [db]}]\naddons: [{name: db, kind: postgres}, {name: cache, kind: redis}]\n")
	if c := change(mustPlan(t, k, f), "service:web", "addons"); c == nil || !c.Destructive {
		t.Errorf("dropping the cache: %+v", c)
	}
	mustApply(t, k, r, f)
	svc, err := r.Projects.GetService(context.Background(), "shop", "web")
	if err != nil || !slices.Equal(svc.Spec.SubscribedAddons, []string{"db"}) {
		t.Errorf("subscribed %v %v", svc.Spec.SubscribedAddons, err)
	}
	p := mustPlan(t, k, mustParse(t, "services: [{name: web, runtime: dockerfile, addons: [dbb]}]\naddons: [{name: db, kind: postgres}, {name: cache, kind: redis}]\n"))
	if len(p.Errors) != 1 || !strings.Contains(p.Errors[0].Message, "dbb") {
		t.Errorf("a typo must fail the plan: %+v", p.Errors)
	}
}

func TestPlan_FromServiceCannotChange(t *testing.T) {
	k, r := idempotenceHarness(t)
	body := "services: [{name: web, runtime: dockerfile}, {name: api, runtime: dockerfile}, {name: jobs, runtime: worker, fromService: web, command: [w]}]\n"
	mustApply(t, k, r, mustParse(t, body))
	p := mustPlan(t, k, mustParse(t, strings.Replace(body, "fromService: web", "fromService: api", 1)))
	if len(p.Errors) != 1 || p.Errors[0].Resource != "service:jobs" {
		t.Errorf("%+v", p.Errors)
	}
}

// CI deploys tags; a file without one must not take production back.
func TestPlan_ImageTagLeftOutIsKept(t *testing.T) {
	k, r := idempotenceHarness(t)
	body := "services: [{name: web, runtime: image, image: {repository: ghcr.io/a/b, tag: v1}}]\n"
	mustApply(t, k, r, mustParse(t, body))
	ctx := context.Background()
	if _, err := r.Projects.PatchService(ctx, "shop", "web", projects.PatchServiceRequest{Image: &projects.ServiceImageSpec{Repository: "ghcr.io/a/b", Tag: "v2"}}); err != nil {
		t.Fatal(err)
	}
	if d := planDiff(mustPlan(t, k, mustParse(t, strings.Replace(body, ", tag: v1", "", 1)))); d != "" {
		t.Errorf("no tag: %s", d)
	}
	if c := change(mustPlan(t, k, mustParse(t, body)), "service:web", "image"); c == nil {
		t.Error("a tag in the file is still applied")
	}
}

func TestExport_NewFieldsAreReadable(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, `
services:
  - {name: web, runtime: dockerfile, addons: [], healthcheck: {path: /up}, crons: [{name: a, schedule: '@daily', command: [x]}]}
`))
	f, err := Export(context.Background(), k, "kuso", "shop")
	if err != nil {
		t.Fatal(err)
	}
	out, err := yaml.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"addons: []", "healthcheck:", "path: /up", "name: a"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("export lacks %q:\n%s", want, out)
		}
	}
}
