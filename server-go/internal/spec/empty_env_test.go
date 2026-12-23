package spec

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// kuso stores no empty variables: on a new service DEBUG: ” was dropped
// without a word, on an existing one it showed as a removal.
func TestParse_RefusesEmptyEnv(t *testing.T) {
	for _, v := range []string{`''`, ``, `{value: ""}`, `{}`} {
		_, err := Parse([]byte("project: shop\nservices:\n  - name: web\n    env:\n      DEBUG: " + v + "\n"))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "service web: env.DEBUG has an empty value") {
			t.Errorf("DEBUG: %s: err = %v", v, err)
		}
	}
	if _, err := Parse([]byte("project: shop\nservices:\n  - name: web\n    env: {A: '0', B: {secret: true}, C: {generate: hex16}}\n")); err != nil {
		t.Error(err)
	}
}

// An empty literal some other writer left on the CR must not make the export
// a file apply refuses.
func TestExport_EmptyLiteralRoundTrips(t *testing.T) {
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
