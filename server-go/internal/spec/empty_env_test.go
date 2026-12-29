package spec

import (
	"context"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// kuso stores no empty variables: one in the file is left out, and the plan
// says so.
func TestPlan_WarnsAboutEmptyEnv(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t, seedProject("shop"))
	for _, v := range []string{`''`, ``, `{value: ""}`, `{}`} {
		f, err := Parse([]byte("project: shop\nservices:\n  - name: web\n    env:\n      A: '0'\n      B: {secret: true}\n      C: {generate: hex16}\n      DEBUG: " + v + "\n"))
		if err != nil {
			t.Fatalf("DEBUG: %s: %v", v, err)
		}
		if _, ok := f.Services[0].Env["DEBUG"]; ok || len(f.Services[0].Env) != 3 {
			t.Errorf("DEBUG: %s: env = %v", v, f.Services[0].Env)
		}
		plan, err := PlanFor(context.Background(), k, ns, f)
		if err != nil {
			t.Fatal(err)
		}
		if w := strings.Join(plan.Warnings, "\n"); !strings.Contains(w, "service:web: env.DEBUG is empty") || strings.Contains(w, "env.A") {
			t.Errorf("DEBUG: %s: warnings = %q", v, w)
		}
	}
}

// An empty literal some other writer left on the CR must not make the export
// a file apply refuses.
func TestExport_EmptyLiteralRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k, ns := fakeKube(t, seedProject("shop"), typedPlanSeed(kube.GVRServices, "KusoService", "shop-web", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web", Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{Project: "shop", Runtime: "dockerfile", Port: 8080,
			EnvVars: []kube.KusoEnvVar{{Name: "DEBUG"}, {Name: "LOG_LEVEL", Value: "info"}}},
	}))
	f, err := Export(ctx, k, ns, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if c := f.NotCarriedComment(); !strings.Contains(c, "env.DEBUG") {
		t.Errorf("the export doesn't say it leaves DEBUG out: %q", c)
	}
	out, err := yaml.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(out)
	if err != nil {
		t.Fatalf("the export doesn't parse: %v\n%s", err, out)
	}
	plan, err := PlanFor(ctx, k, ns, back)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) > 0 || len(plan.Errors) > 0 {
		t.Errorf("applying the export changes something: %+v %+v", plan.Changes, plan.Errors)
	}
}
