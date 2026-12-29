package spec

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// Every field of a live CR is in the exported file, or named as left out, or
// listed here with the reason nobody needs telling.
func TestExportNamesWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	silent := map[string]string{
		"KusoServiceSpec.Project": "in the file's header", "KusoAddonSpec.Project": "in the file's header", "KusoCronSpec.Project": "in the file's header",
		"KusoServiceSpec.Github":     "the project's GitHub App installation",
		"KusoAddonSpec.PodHardening": "stamped by kuso", "KusoAddonSpec.AppRole": "stamped by kuso",
		"KusoAddonSpec.EnvScope": "stamped by kuso", "KusoAddonSpec.ProjectNetworkPolicy": "stamped by kuso",
		"KusoAddonSpec.RestoreFrom":   "history",
		"KusoCronSpec.EnvFromSecrets": "resolved by kuso", "KusoCronSpec.EnvScope": "stamped by kuso",
	}
	check := func(specType any, export func(field reflect.Value, i int) (string, []string)) {
		typ := reflect.TypeOf(specType)
		for i := range typ.NumField() {
			name := typ.Name() + "." + typ.Field(i).Name
			empty := reflect.New(typ).Elem()
			base, baseLeft := export(empty, i)
			filled := reflect.New(typ).Elem()
			fillNonZero(filled.Field(i))
			if typ.Field(i).Name == "Resources" {
				filled.Field(i).Set(reflect.ValueOf(map[string]any{"limits": map[string]any{"cpu": "1"}}))
			}
			got, notCarried := export(filled, i)
			_, quiet := silent[name]
			if (got != base || !slices.Equal(notCarried, baseLeft)) == quiet {
				t.Errorf("%s: in file %v, reported %v, listed as silent %v", name, got != base, notCarried, quiet)
			}
		}
	}
	text := func(v any) string {
		b, err := yaml.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check(kube.KusoServiceSpec{}, func(v reflect.Value, _ int) (string, []string) {
		f, cr := &File{}, kube.KusoService{Spec: v.Interface().(kube.KusoServiceSpec)}
		f.serviceNotCarried("web", cr)
		return text(exportService("shop", cr)), f.NotCarried
	})
	check(kube.KusoAddonSpec{}, func(v reflect.Value, _ int) (string, []string) {
		f, cr := &File{}, kube.KusoAddon{Spec: v.Interface().(kube.KusoAddonSpec)}
		f.notCarried("addon db", cr.Spec, addonCarried)
		return text(exportAddon("shop", cr)), f.NotCarried
	})
	check(kube.KusoCronSpec{}, func(v reflect.Value, _ int) (string, []string) {
		f, cr := &File{}, kube.KusoCron{Spec: v.Interface().(kube.KusoCronSpec)}
		f.cronNotCarried("cron c", cr.Spec, projectCronCarried)
		return text(exportCron("shop", cr)), f.NotCarried
	})
}

// What an environment keeps as its own has no form in the file, so a project
// made from the export would run production's settings there unannounced.
func TestExportNamesEnvironmentOverrides(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, "services: [{name: web, runtime: dockerfile, env: {PLAIN: a}}]\nenvironments: {staging: {services: {web: {branch: dev}}}}\n"))
	unset, args := []string{"PLAIN"}, map[string]string{"MODE": "staging"}
	if _, err := r.Projects.(*projects.Service).PatchEnvOverrides(t.Context(), "shop", "web", "staging", projects.PatchEnvOverridesRequest{
		Set: map[string]json.RawMessage{"command": json.RawMessage(`["serve"]`)}, VarsUnset: &unset, BuildArgs: &args}); err != nil {
		t.Fatal(err)
	}
	f, err := Export(t.Context(), k, "kuso", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if want := "environment staging, service web: buildArgs.MODE, command, varsUnset.PLAIN"; !slices.Contains(f.NotCarried, want) {
		t.Errorf("not carried = %q, want %q", f.NotCarried, want)
	}
}

func TestExportNamesWhatOnlyTheEnvironmentHas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	k, ns := fakeKube(t, seedProject("shop"))
	if _, err := k.CreateKusoService(ctx, ns, &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "shop-web"}, Spec: kube.KusoServiceSpec{
		Project: "shop", TCPLiveness: true, Domains: []kube.KusoDomain{{Host: "shop.example.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]kube.KusoEnvironmentSpec{
		"production": {Kind: "production", AdditionalHosts: []string{"shop.example.com", "extra.example.com"}, Maintenance: &kube.KusoMaintenance{}},
		"staging":    {Kind: "production", AdditionalHosts: []string{"staging.example.com"}, BasicAuthSecret: "x", IPAllowList: &kube.KusoIPAllowList{}},
		"preview-1":  {Kind: "preview", BasicAuthSecret: "x"},
	} {
		spec.Project, spec.Service = "shop", "shop-web"
		if _, err := k.CreateKusoEnvironment(ctx, ns, &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-web-" + name, Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: name}}, Spec: spec,
		}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := Export(ctx, k, ns, "shop")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"environment production, service web: domains.extra.example.com, maintenance",
		"environment staging, service web: domains.staging.example.com, ipAllowList, password",
	}
	if !slices.Equal(f.NotCarried, want) {
		t.Errorf("not carried = %q, want %q", f.NotCarried, want)
	}
}

func TestExportNotCarriedComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	project := seedProject("shop")
	k, ns := fakeKube(t, project)
	secretRef := map[string]any{"secretKeyRef": map[string]any{"name": "hand-made", "key": "TOKEN"}}
	if _, err := k.CreateKusoService(ctx, ns, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web"},
		Spec: kube.KusoServiceSpec{
			Project: "shop", Resources: map[string]any{"limits": map[string]any{"cpu": "1"}}, SharedEnvKeys: []string{},
			EnvVars:          []kube.KusoEnvVar{{Name: "TOKEN", ValueFrom: secretRef}},
			AutoDeployPaused: true,
			Volumes:          []kube.KusoVolume{{Name: "d", MountPath: "/d", StorageClass: "fast"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	f, err := Export(ctx, k, ns, "shop")
	if err != nil {
		t.Fatal(err)
	}
	got := f.NotCarriedComment()
	if want := "#   service web: autoDeployPaused, env.TOKEN, tcpLiveness (off), volumes.storageClass\n"; !strings.HasSuffix(got, want) {
		t.Errorf("comment:\n%s\nwant it to end with:\n%s", got, want)
	}
	if out, _ := yaml.Marshal(f); strings.Contains(string(out), "NotCarried") || strings.Contains(string(out), "notcarried") {
		t.Errorf("the list leaked into the YAML:\n%s", out)
	}
}

func TestExportNotCarriedComment_StaysAComment(t *testing.T) {
	t.Parallel()
	f := &File{NotCarried: []string{"environment staging, service web: varsUnset.A\nprune: true\u2028b\u0085c"}}
	for _, line := range strings.FieldsFunc(f.NotCarriedComment(), func(r rune) bool { return strings.ContainsRune("\n\r\u0085\u2028\u2029", r) }) {
		if !strings.HasPrefix(line, "#") {
			t.Errorf("line outside the comment: %q", line)
		}
	}
}
