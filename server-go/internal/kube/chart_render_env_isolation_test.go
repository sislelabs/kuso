package kube

import (
	"context"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func renderChart(t *testing.T, chart, release string, args ...string) string {
	t.Helper()
	helmBin, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH; skipping chart render test")
	}
	dir := filepath.Join(filepath.Dir(chartDir(t)), chart)
	out, err := exec.Command(helmBin, append([]string{"template", release, dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %s: %v\n%s", chart, err, out)
	}
	return string(out)
}

var connKeyRE = regexp.MustCompile(`conn\.kuso\.sislelabs\.com/[0-9a-f]{20}`)

// The env pod's subscription label and the addon's NetworkPolicy peer are
// computed in two charts; if they drift, enabling isolation cuts every app
// off from its database.
func TestEnvIsolation_SubscriberKeyMatchesAcrossCharts(t *testing.T) {
	t.Parallel()
	env := renderChart(t, "kusoenvironment", "p-web-production",
		"--show-only", "templates/deployment.yaml",
		"--set", "project=p", "--set", "service=p-web",
		"--set", "image.repository=r/p/web", "--set", "image.tag=1",
		"--set", "envScope=production",
		"--set", "envFromSecrets={p-shared,p-db-conn}",
	)
	addon := renderChart(t, "kusoaddon", "p-db",
		"--show-only", "templates/networkpolicy.yaml",
		"--set", "project=p", "--set", "kind=postgres",
	)
	envKeys := connKeyRE.FindAllString(env, -1)
	addonKeys := connKeyRE.FindAllString(addon, -1)
	if len(envKeys) != 1 || len(addonKeys) != 1 {
		t.Fatalf("want one conn key each, env=%v addon=%v\n%s", envKeys, addonKeys, env)
	}
	if envKeys[0] != addonKeys[0] {
		t.Fatalf("env pod key %s != addon policy key %s", envKeys[0], addonKeys[0])
	}
	if !strings.Contains(env, `kuso.sislelabs.com/env: "production"`) {
		t.Fatalf("env label missing:\n%s", env)
	}
}

// An env CR the server hasn't stamped yet must render no new pod labels,
// so the upgrade itself rolls no pods.
func TestEnvIsolation_UnstampedEnvGetsNoLabels(t *testing.T) {
	t.Parallel()
	env := renderChart(t, "kusoenvironment", "p-web-production",
		"--show-only", "templates/deployment.yaml",
		"--set", "project=p", "--set", "service=p-web",
		"--set", "image.repository=r/p/web", "--set", "image.tag=1",
		"--set", "envFromSecrets={p-db-conn}",
	)
	if strings.Contains(env, "kuso.sislelabs.com/env:") || connKeyRE.MatchString(env) {
		t.Fatalf("unstamped env rendered isolation labels:\n%s", env)
	}
}

func TestEnvIsolation_ProjectGate(t *testing.T) {
	t.Parallel()
	off := renderChart(t, "kusoproject", "p", "--show-only", "templates/networkpolicy.yaml")
	on := renderChart(t, "kusoproject", "p", "--show-only", "templates/networkpolicy.yaml",
		"--set", "networkPolicy.envIsolation=true")
	for _, name := range []string{"p-allow-intra-env-production", "p-allow-addon-legacy", "p-allow-intra-project-egress"} {
		if strings.Contains(off, "name: "+name+"\n") {
			t.Errorf("%s rendered with envIsolation off", name)
		}
		if !strings.Contains(on, "name: "+name+"\n") {
			t.Errorf("%s missing with envIsolation on", name)
		}
	}
	if !strings.Contains(on, `key: kuso.sislelabs.com/env, operator: NotIn, values: ["production"]`) {
		t.Error("allow-intra-project still admits into production pods with envIsolation on")
	}
	if !strings.Contains(off, "name: p-allow-instance-db-egress") {
		t.Error("legacy instance-db egress must stay by default")
	}
	noIDB := renderChart(t, "kusoproject", "p", "--show-only", "templates/networkpolicy.yaml",
		"--set", "networkPolicy.instanceDBEgress=false")
	if strings.Contains(noIDB, "name: p-allow-instance-db-egress") {
		t.Error("instanceDBEgress=false still renders the legacy rule")
	}
}

// Dropping the SA token changes the pod template, which restarts the DB.
// Existing addons (no spec.podHardening) must render without it so an
// upgrade restarts nothing; addons the server creates get it.
func TestAddonPodHardening_OnlyWhenStamped(t *testing.T) {
	t.Parallel()
	existing := renderChart(t, "kusoaddon", "p-db", "--set", "project=p", "--set", "kind=postgres", "--set", "pooler.enabled=true")
	if strings.Contains(existing, "automountServiceAccountToken") {
		t.Fatal("existing addon's pod template changed: automountServiceAccountToken rendered without podHardening")
	}
	hardened := renderChart(t, "kusoaddon", "p-db", "--set", "project=p", "--set", "kind=postgres", "--set", "pooler.enabled=true", "--set", "podHardening=true")
	if n := strings.Count(hardened, "automountServiceAccountToken: false"); n != 2 {
		t.Fatalf("hardened DB + pooler: %d automount=false, want 2", n)
	}
}

func TestCreateKusoAddon_StampsPodHardening(t *testing.T) {
	c := fakeClient(t)
	got, err := c.CreateKusoAddon(context.Background(), "kuso", &KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "p-db", Namespace: "kuso"},
		Spec:       KusoAddonSpec{Project: "p", Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Spec.PodHardening {
		t.Fatal("new addon not stamped podHardening")
	}
}

// Credential-less addons admit subscribers and their own pods only;
// password-protected ones also admit production pods.
func TestEnvIsolation_CredentiallessAddonsAdmitSubscribersOnly(t *testing.T) {
	t.Parallel()
	for kind, wantProd := range map[string]bool{"redpanda": false, "mailpit": false, "postgres": true, "redis": true} {
		out := renderChart(t, "kusoaddon", "p-x", "--show-only", "templates/networkpolicy.yaml",
			"--set", "project=p", "--set", "kind="+kind)
		if got := strings.Contains(out, "kuso.sislelabs.com/env: production"); got != wantProd {
			t.Errorf("%s: admits env=production = %v, want %v", kind, got, wantProd)
		}
	}
}

// The shared instance server is reached from every project. A project-
// scoped ingress allow-list on it denied all tenants on the live cluster
// (v0.42.0, 2026-11-10), so it must render no subscribers policy.
func TestInstanceServerGetsNoIngressAllowList(t *testing.T) {
	t.Parallel()
	out := renderChart(t, "kusoaddon", "kuso-instance-pg", "--set", "project=kuso-instance", "--set", "kind=postgres", "--set", "pooler.enabled=true")
	if strings.Contains(out, "kuso-instance-pg-subscribers") {
		t.Fatal("shared instance server rendered a project-scoped ingress allow-list")
	}
	if !strings.Contains(renderChart(t, "kusoaddon", "p-db", "--set", "project=p", "--set", "kind=postgres"), "p-db-subscribers") {
		t.Fatal("regular addon lost its subscribers policy")
	}
}

// Releases of one namespace must not render the same object: helm refuses
// the second one for good (ISO4-2, ISO4-3).
func TestCharts_LongNamesDoNotCollide(t *testing.T) {
	names := func(chart, release string, args ...string) map[string]bool {
		out := map[string]bool{}
		for _, doc := range strings.Split(renderChart(t, chart, release, args...), "\n---") {
			kind, name := "", ""
			for _, l := range strings.Split(doc, "\n") {
				if v, ok := strings.CutPrefix(l, "kind: "); ok && kind == "" {
					kind = v
				}
				if v, ok := strings.CutPrefix(l, "  name: "); ok && name == "" {
					name = strings.Trim(v, `"`)
				}
			}
			if kind != "" {
				out[kind+"/"+name] = true
			}
		}
		return out
	}
	base := "acme-marketing-website-checkout-postgres"
	env := strings.Repeat("e", 45) + "-pr-1234"
	for _, tc := range []struct {
		chart, a, b string
		args        []string
		kind        string
	}{
		{"kusoaddon", base, base + "-pr-12", []string{"--set", "project=acme", "--set", "kind=postgres"}, "NetworkPolicy/"},
		{"kusoaddon", base + "-pr-1", base + "-pr-2", []string{"--set", "project=acme", "--set", "kind=postgres"}, "NetworkPolicy/"},
		{"kusoaddon", base + "-pr-1", base + "-pr-2", []string{"--set", "project=acme", "--set", "kind=postgres", "--set", "useInstanceAddon=pg"}, "NetworkPolicy/"},
		{"kusoenvironment", env[:52] + "1", env[:52] + "2", []string{"--set", "project=acme", "--set", "service=acme-x", "--set", "host=a.example.com", "--set", "port=80",
			"--set", "image.repository=r", "--set", "basicAuthSecret=s", "--set", "basicAuthMarker=m", "--set", "ingressLimitsEnabled=true", "--set", "ingressClassName=traefik", "--api-versions", "traefik.io/v1alpha1/Middleware"}, "Middleware/"},
	} {
		first, seen := names(tc.chart, tc.a, tc.args...), false
		for n := range names(tc.chart, tc.b, tc.args...) {
			seen = seen || strings.HasPrefix(n, tc.kind)
			if first[n] {
				t.Errorf("%s: %s and %s both render %s", tc.chart, tc.a, tc.b, n)
			}
		}
		if !seen {
			t.Errorf("%s renders no %s", tc.chart, tc.kind)
		}
	}
	if !strings.Contains(renderChart(t, "kusoaddon", base, "--set", "project=p", "--set", "kind=postgres"), "name: "+base+"-subscribers") {
		t.Error("a 40-character name lost its policy's name")
	}
}
