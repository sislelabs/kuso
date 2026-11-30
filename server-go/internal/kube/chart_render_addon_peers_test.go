package kube

import (
	"encoding/json"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

func renderNetpols(t *testing.T, chart, release string, args ...string) []networkingv1.NetworkPolicy {
	t.Helper()
	out := renderChart(t, chart, release, append([]string{"--show-only", "templates/networkpolicy.yaml"}, args...)...)
	var pols []networkingv1.NetworkPolicy
	for _, doc := range strings.Split(out, "\n---") {
		raw, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			t.Fatalf("yaml: %v\n%s", err, doc)
		}
		var np networkingv1.NetworkPolicy
		if err := json.Unmarshal(raw, &np); err != nil {
			t.Fatalf("decode: %v\n%s", err, doc)
		}
		if np.Kind == "NetworkPolicy" {
			pols = append(pols, np)
		}
	}
	return pols
}

// admits evaluates the same-namespace pod peers of every Ingress policy.
func admits(t *testing.T, pols []networkingv1.NetworkPolicy, from, to map[string]string) bool {
	t.Helper()
	match := func(s *metav1.LabelSelector, l map[string]string) bool {
		sel, err := metav1.LabelSelectorAsSelector(s)
		if err != nil {
			t.Fatal(err)
		}
		return sel.Matches(labels.Set(l))
	}
	for i := range pols {
		if !match(&pols[i].Spec.PodSelector, to) {
			continue
		}
		for _, r := range pols[i].Spec.Ingress {
			for _, p := range r.From {
				if p.PodSelector != nil && p.NamespaceSelector == nil && match(p.PodSelector, from) {
					return true
				}
			}
		}
	}
	return false
}

// ISO-02: an addon pod carries no env label, so the "unlabelled pod" peers
// admitted a preview's database clone (whose conn user could run shell
// commands) into production pods and production addons.
func TestEnvIsolation_CloneAddonPodsStayInTheirEnv(t *testing.T) {
	t.Parallel()
	pols := renderNetpols(t, "kusoproject", "p",
		"--set", "networkPolicy.envIsolation=true",
		"--set", "networkPolicy.isolateNonProdEnvs=true",
		"--set", "networkPolicy.knownEnvScopes={staging,preview-pr-7}",
		"--set", "networkPolicy.addonScopes.p-db=production",
		"--set", "networkPolicy.addonScopes.p-kafka=production",
		"--set", "networkPolicy.addonScopes.p-db-staging=staging",
		"--set", "networkPolicy.addonScopes.p-kafka-staging=staging",
		"--set", "networkPolicy.addonScopes.p-db-pr-7=preview-pr-7",
	)
	for name, kind := range map[string]string{"p-db": "postgres", "p-kafka": "redpanda"} {
		pols = append(pols, renderNetpols(t, "kusoaddon", name, "--set", "project=p", "--set", "kind="+kind)...)
	}
	for name, scope := range map[string]string{"p-db-staging": "staging", "p-kafka-staging": "staging", "p-db-pr-7": "preview-pr-7"} {
		pols = append(pols, renderNetpols(t, "kusoaddon", name, "--set", "project=p", "--set", "kind=postgres", "--set", "envScope="+scope)...)
	}
	const pre = "kuso.sislelabs.com/"
	pod := func(kv ...string) map[string]string {
		l := map[string]string{pre + "project": "p"}
		for i := 0; i < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return l
	}
	// What the kusoaddon chart puts on server pods.
	server := func(name string) map[string]string {
		return pod(pre+"addon", name, pre+"addon-kind", "postgres", "app.kubernetes.io/name", "kusoaddon")
	}
	prodWeb := pod(pre+"env", "production")
	stagingWeb := pod(pre+"env", "staging")

	for _, c := range []struct {
		name     string
		from, to map[string]string
		want     bool
	}{
		{"preview db -> production web", server("p-db-pr-7"), prodWeb, false},
		{"preview db -> production kafka", server("p-db-pr-7"), server("p-kafka"), false},
		{"preview db -> production db", server("p-db-pr-7"), server("p-db"), false},
		{"preview db -> staging web", server("p-db-pr-7"), stagingWeb, false},
		{"preview db -> staging db", server("p-db-pr-7"), server("p-db-staging"), false},
		{"staging db -> production kafka", server("p-db-staging"), server("p-kafka"), false},
		{"unknown new addon -> production web", server("p-new"), prodWeb, false},

		{"preview db -> itself", server("p-db-pr-7"), server("p-db-pr-7"), true},
		{"staging db -> staging kafka", server("p-db-staging"), server("p-kafka-staging"), true},
		{"staging db -> staging web", server("p-db-staging"), stagingWeb, true},
		// ClickHouse reading Redpanda, MinIO calling a webhook, postgres_fdw.
		{"production db -> production kafka", server("p-db"), server("p-kafka"), true},
		{"production db -> production web", server("p-db"), prodWeb, true},

		// Pods without addon-kind: kuso's own Jobs and legacy pods.
		{"restore/drill/seed/snapshot job -> production db", pod(pre+"role", "restore"), server("p-db"), true},
		{"seed job -> preview db", pod(pre+"role", "preview-seed"), server("p-db-pr-7"), true},
		{"backup job -> its db", pod(pre+"role", "backup", pre+"addon", "p-db"), server("p-db"), true},
		{"backup job -> sibling addon", pod(pre+"role", "backup", pre+"addon", "p-ext"), server("p-db"), true},
		{"s3-admin job -> its store", pod(pre+"role", "s3-admin", pre+"addon", "p-kafka"), server("p-kafka"), true},
		{"legacy env pod -> production web", pod("app.kubernetes.io/name", "kusoenvironment"), prodWeb, true},
		{"pooler -> its db", pod(pre+"addon", "p-db", pre+"addon-kind", "postgres", pre+"component", "pooler"), server("p-db"), true},
	} {
		if got := admits(t, pols, c.from, c.to); got != c.want {
			t.Errorf("%s: admitted = %v, want %v", c.name, got, c.want)
		}
	}
}

// addonScopes is empty until kuso-server writes it. The apiserver rejects a
// selector with an empty In list, which would wedge the project release.
func TestEnvIsolation_NoAddonsRendersValidSelectors(t *testing.T) {
	t.Parallel()
	for _, np := range renderNetpols(t, "kusoproject", "p",
		"--set", "networkPolicy.envIsolation=true", "--set", "networkPolicy.isolateNonProdEnvs=true", "--set", "networkPolicy.knownEnvScopes={staging}") {
		for _, r := range np.Spec.Ingress {
			for _, p := range r.From {
				if p.PodSelector == nil {
					continue
				}
				if _, err := metav1.LabelSelectorAsSelector(p.PodSelector); err != nil {
					t.Errorf("%s: %v", np.Name, err)
				}
			}
		}
	}
}
