package projects

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// TestUpgradeSnapshot runs the write paths an upgrade exercises (managed
// secret attach, propagation of every service field, cron refresh) over a
// plain, a named, a preview and an env-group env as they exist before any
// migration, and writes the resulting env CRs, crons and Secrets to
// $KUSO_SNAPSHOT_OUT. Run it on two commits and diff the files.
func TestUpgradeSnapshot(t *testing.T) {
	t.Parallel()
	out := os.Getenv("KUSO_SNAPSHOT_OUT")
	if out == "" {
		t.Skip("KUSO_SNAPSHOT_OUT not set")
	}
	two := 2
	webVars := []kube.KusoEnvVar{{Name: "API", Value: "${{ api.URL }}"}, {Name: "MODE", Value: "live"}}
	svcSpec := func() kube.KusoServiceSpec {
		return kube.KusoServiceSpec{Project: "alpha", Port: 8080, SharedEnvKeys: []string{}, SubscribedAddons: []string{"db"},
			Scale: &kube.KusoScaleSpec{Min: &two, Max: 2}, EnvVars: webVars, Command: []string{"bin/web"}}
	}
	secret := func(name string) runtime.Object {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{"K": []byte("v")}}
	}
	s := fakeServiceWithSecrets(t,
		[]runtime.Object{secret("alpha-web-secrets"), secret("alpha-web-staging-secrets"), secret("alpha-web-qa-secrets"), secret("alpha-db-conn")},
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", svcSpec()),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Port: 9000}),
		seedService("alpha", "web-qa", svcSpec()),
		seedEnvSpec("alpha", "web", "production", "alpha-web-production", kube.KusoEnvironmentSpec{Kind: "production", Branch: "main",
			EnvFromSecrets: []string{"alpha-db-conn", "alpha-web-secrets"}}),
		seedEnvSpec("alpha", "api", "production", "alpha-api-production", kube.KusoEnvironmentSpec{Kind: "production", Branch: "main"}),
		seedEnvSpec("alpha", "api", "staging", "alpha-api-staging", kube.KusoEnvironmentSpec{Kind: "custom", Branch: "dev"}),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Kind: "custom", Branch: "dev",
			EnvFromSecrets: []string{"alpha-db-conn", "alpha-web-secrets", "alpha-web-staging-secrets"}}),
		seedEnvSpec("alpha", "web", "preview-pr-3", "alpha-web-pr-3", kube.KusoEnvironmentSpec{Kind: "preview", Branch: "feat",
			PullRequest: &kube.KusoPullRequest{Number: 3}, EnvFromSecrets: []string{"alpha-db-pr-3-conn"}}),
		seedEnvSpec("alpha", "web-qa", "qa", "alpha-web-qa-production", kube.KusoEnvironmentSpec{Kind: "production", Branch: "qa",
			EnvFromSecrets: []string{"alpha-db-qa-conn", "alpha-web-qa-secrets"}}),
		seedCron("alpha-web-nightly", kube.KusoCronSpec{Project: "alpha", Service: "alpha-web"}),
		seedCron("alpha-web-qa-nightly", kube.KusoCronSpec{Project: "alpha", Service: "alpha-web-qa"}),
	)
	ctx := context.Background()
	all := changedFields{EnvVars: true, Placement: true, Volumes: true, Port: true, Scale: true, Domains: true, Internal: true,
		Runtime: true, PrivateEgress: true, PlatformAPIEgress: true, PublicEnv: true, Release: true, Snapshot: true,
		Command: true, Resources: true, Stopped: true, Sleep: true, SecurityContext: true, RequestLimits: true, Healthcheck: true}
	for _, short := range []string{"web", "web-qa"} {
		if err := s.attachServiceSecretToEnvs(ctx, "kuso", "alpha", short); err != nil {
			t.Fatalf("attach %s: %v", short, err)
		}
		svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-"+short)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", short, svc, all); err != nil {
			t.Fatalf("propagate %s: %v", short, err)
		}
		if err := s.refreshServiceCrons(ctx, "kuso", "alpha", short); err != nil {
			t.Fatalf("crons %s: %v", short, err)
		}
	}

	snap := map[string]any{}
	envs, err := s.Kube.ListKusoEnvironments(ctx, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range envs {
		snap["env/"+e.Name] = map[string]any{"labels": e.Labels, "annotations": e.Annotations, "spec": e.Spec}
	}
	crons, err := s.Kube.ListKusoCrons(ctx, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range crons {
		snap["cron/"+c.Name] = map[string]any{"labels": c.Labels, "spec": c.Spec}
	}
	secrets, err := s.Kube.Clientset.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range secrets.Items {
		snap["secret/"+sec.Name] = map[string]any{"labels": sec.Labels, "annotations": sec.Annotations, "data": sec.Data}
	}
	keys := make([]string, 0, len(snap))
	for k := range snap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make([]any, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, map[string]any{k: snap[k]})
	}
	raw, err := json.MarshalIndent(ordered, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
