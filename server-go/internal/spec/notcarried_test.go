package spec

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Every field of a live CR is in the exported file, or named as left out, or
// listed here with the reason nobody needs telling.
func TestExportNamesWhatItLeavesOut(t *testing.T) {
	silent := map[string]string{
		"KusoServiceSpec.Project": "in the file's header", "KusoAddonSpec.Project": "in the file's header", "KusoCronSpec.Project": "in the file's header",
		"KusoServiceSpec.Github":      "the project's GitHub App installation",
		"KusoServiceSpec.TCPLiveness": "on for every new service",
		"KusoAddonSpec.PodHardening":  "stamped by kuso", "KusoAddonSpec.AppRole": "stamped by kuso",
		"KusoAddonSpec.EnvScope": "stamped by kuso", "KusoAddonSpec.ProjectNetworkPolicy": "stamped by kuso",
		"KusoAddonSpec.ImagePin": "set by the image updater", "KusoAddonSpec.RestoreFrom": "history",
		"KusoCronSpec.EnvFromSecrets": "resolved by kuso", "KusoCronSpec.EnvScope": "stamped by kuso",
	}
	check := func(specType any, export func(field reflect.Value, i int) (string, []string)) {
		typ := reflect.TypeOf(specType)
		for i := range typ.NumField() {
			name := typ.Name() + "." + typ.Field(i).Name
			empty := reflect.New(typ).Elem()
			base, _ := export(empty, i)
			filled := reflect.New(typ).Elem()
			fillNonZero(filled.Field(i))
			if typ.Field(i).Name == "Resources" {
				filled.Field(i).Set(reflect.ValueOf(map[string]any{"limits": map[string]any{"cpu": "1"}}))
			}
			got, notCarried := export(filled, i)
			_, quiet := silent[name]
			if (got != base || len(notCarried) > 0) == quiet {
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

func TestExportNotCarriedComment(t *testing.T) {
	ctx := context.Background()
	project := seedProject("shop")
	k, ns := fakeKube(t, project)
	secretRef := map[string]any{"secretKeyRef": map[string]any{"name": "hand-made", "key": "TOKEN"}}
	if _, err := k.CreateKusoService(ctx, ns, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web"},
		Spec: kube.KusoServiceSpec{
			Project: "shop", Resources: map[string]any{"limits": map[string]any{"cpu": "1"}}, SharedEnvKeys: []string{},
			EnvVars: []kube.KusoEnvVar{{Name: "TOKEN", ValueFrom: secretRef}},
			Sleep:   &kube.KusoServiceSleep{Enabled: true, WakeOn: &kube.KusoServiceWake{ExcludePaths: []string{"/hook"}}},
			Volumes: []kube.KusoVolume{{Name: "d", MountPath: "/d", StorageClass: "fast"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	f, err := Export(ctx, k, ns, "shop")
	if err != nil {
		t.Fatal(err)
	}
	got := f.NotCarriedComment()
	if want := "#   service web: env.TOKEN, sleep.wakeOn, volumes.storageClass\n"; !strings.HasSuffix(got, want) {
		t.Errorf("comment:\n%s\nwant it to end with:\n%s", got, want)
	}
	if out, _ := yaml.Marshal(f); strings.Contains(string(out), "NotCarried") || strings.Contains(string(out), "notcarried") {
		t.Errorf("the list leaked into the YAML:\n%s", out)
	}
}
