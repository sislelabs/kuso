package incidents

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

// The real client must satisfy the repo-scoped minter; the interface has
// no installation-wide method to fall back to.
var _ tokenMinter = (*github.Client)(nil)

type recMinter struct{ owner, repo string }

func (r *recMinter) MintRepoPushToken(_ context.Context, _ int64, owner, repo string) (string, error) {
	r.owner, r.repo = owner, repo
	return "ght", nil
}

func TestResolverMintsTokenForTheIncidentRepoOnly(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	svc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1",
		"kind":       "KusoService",
		"metadata":   map[string]any{"name": "shop-web", "namespace": "kuso"},
		"spec": map[string]any{
			"repo":   map[string]any{"url": "https://github.com/acme/shop", "defaultBranch": "main"},
			"github": map[string]any{"installationId": int64(42)},
		},
	}}
	if err := dyn.Tracker().Create(kube.GVRServices, svc, "kuso"); err != nil {
		t.Fatal(err)
	}
	proj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoProject",
		"metadata": map[string]any{"name": "shop", "namespace": "kuso"},
	}}
	if err := dyn.Tracker().Create(kube.GVRProjects, proj, "kuso"); err != nil {
		t.Fatal(err)
	}
	m := &recMinter{}
	r := &GithubRepoResolver{Kube: &kube.Client{Dynamic: dyn}, Tokens: m, Namespace: "kuso"}
	info, err := r.Resolve(context.Background(), db.Incident{ID: "inc-1", Project: "shop", Service: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if m.owner != "acme" || m.repo != "shop" || info.GitToken != "ght" {
		t.Errorf("minted for %s/%s (token %q), want acme/shop", m.owner, m.repo, info.GitToken)
	}
}

type identifyingMinter struct {
	recMinter
	id       int64
	fullName string
}

func (m *identifyingMinter) LookupRepo(context.Context, int64, string, string) (int64, string, error) {
	return m.id, m.fullName, nil
}

func TestResolverRefusesARepositoryThatTookTheName(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	for gvr, o := range map[schema.GroupVersionResource]map[string]any{
		kube.GVRProjects: {"kind": "KusoProject", "metadata": map[string]any{"name": "shop", "namespace": "kuso"}},
		kube.GVRServices: {"kind": "KusoService",
			"metadata": map[string]any{"name": "shop-web", "namespace": "kuso", "annotations": map[string]any{kube.AnnotationGithubRepo: "acme/shop#7"}},
			"spec": map[string]any{
				"repo":   map[string]any{"url": "https://github.com/acme/shop"},
				"github": map[string]any{"installationId": int64(42)},
			}},
	} {
		o["apiVersion"] = "application.kuso.sislelabs.com/v1alpha1"
		if err := dyn.Tracker().Create(gvr, &unstructured.Unstructured{Object: o}, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	m := &identifyingMinter{id: 77, fullName: "acme/shop"}
	r := &GithubRepoResolver{Kube: &kube.Client{Dynamic: dyn}, Tokens: m, Namespace: "kuso"}
	in := db.Incident{ID: "inc-1", Project: "shop", Service: "web"}
	if info, err := r.Resolve(context.Background(), in); err == nil || info.GitToken != "" || m.repo != "" {
		t.Errorf("got %+v, %v; want a refusal and no token", info, err)
	}
	m.id, m.fullName = 7, "acme/store"
	if info, err := r.Resolve(context.Background(), in); err != nil || info.Name != "store" || m.repo != "store" {
		t.Errorf("renamed: got %+v, %v, token for %q; want acme/store", info, err, m.repo)
	}
}

func TestBuildAgentSecret(t *testing.T) {
	t.Parallel()
	in := db.Incident{ID: "inc-1", AgentToken: "iat-1"}
	owner := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: "j", UID: "u"}
	inv := buildAgentSecret(in, "investigate", RepoInfo{}, "j", "kuso", owner)
	if string(inv.Data[secretKeyIncidentToken]) != "iat-1" {
		t.Errorf("incident token = %q", inv.Data[secretKeyIncidentToken])
	}
	if _, ok := inv.Data[secretKeyGitToken]; ok {
		t.Errorf("investigate secret must not carry a git token")
	}
	if len(inv.OwnerReferences) != 1 || inv.OwnerReferences[0].UID != "u" {
		t.Errorf("secret must be owned by the job: %+v", inv.OwnerReferences)
	}
	impl := buildAgentSecret(in, "implement", RepoInfo{GitToken: "ght"}, "j", "kuso", owner)
	if string(impl.Data[secretKeyGitToken]) != "ght" {
		t.Errorf("git token = %q", impl.Data[secretKeyGitToken])
	}
}

func TestBuildEgressPolicy(t *testing.T) {
	t.Parallel()
	np := buildEgressPolicy("inc-1", "investigate", "j", "kuso", metav1.OwnerReference{UID: "u"})
	if got := np.Spec.PodSelector.MatchLabels[labelIncident]; got != "inc-1" {
		t.Errorf("selector incident = %q", got)
	}
	if len(np.Spec.PolicyTypes) != 1 || np.Spec.PolicyTypes[0] != networkingv1.PolicyTypeEgress {
		t.Errorf("policy types = %v", np.Spec.PolicyTypes)
	}
	var https *networkingv1.IPBlock
	for _, r := range np.Spec.Egress {
		for _, p := range r.Ports {
			if p.Port.IntValue() == 443 && len(r.To) == 1 {
				https = r.To[0].IPBlock
			}
		}
	}
	if https == nil {
		t.Fatal("no :443 ipBlock rule")
	}
	for _, want := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		found := false
		for _, e := range https.Except {
			found = found || e == want
		}
		if !found {
			t.Errorf(":443 egress must exclude %s", want)
		}
	}
}

func TestUntrustedText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 5000) + "END"
	got := untrustedText(long, maxLogTailBytes)
	if len(got) > maxLogTailBytes+len("[truncated]\n") || !strings.HasSuffix(got, "END") {
		t.Errorf("cap must keep the tail: len=%d", len(got))
	}
	got = untrustedText("ok\x1b[31mred\x1b[0m\x00\x07 é\n", 100)
	if got != "okred é\n" {
		t.Errorf("sanitize = %q", got)
	}
}

// The entrypoint must never run claude with skip-permissions, and every
// claude invocation must carry an explicit tool allowlist (the refresh
// call needs no tools and is exempt).
func TestEntrypointHasNoSkipPermissions(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../../build/incident-agent/entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.Contains(line, "dangerously-skip-permissions") {
			t.Errorf("entrypoint still uses skip-permissions: %q", line)
		}
	}
	runs := regexp.MustCompile(`(?m)^\s*(env [^\n]*)?claude -p "\$PROMPT"[^\n]*`).FindAllString(src, -1)
	if len(runs) == 0 {
		t.Fatal("no agent claude invocation found")
	}
	for _, r := range runs {
		if !strings.Contains(r, "--allowedTools") {
			t.Errorf("agent invocation without --allowedTools: %q", r)
		}
	}
}

func TestResolverFindsTheRepoBuildsUse(t *testing.T) {
	t.Parallel()
	repo := map[string]any{"url": "https://github.com/acme/shop", "defaultBranch": "master"}
	for name, tc := range map[string]struct {
		ns            string
		project, spec map[string]any
	}{
		"project in its own namespace": {"shop-ns", map[string]any{"namespace": "shop-ns"}, map[string]any{"repo": repo}},
		"repo set on the project":      {"kuso", map[string]any{"defaultRepo": repo}, map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.project["github"] = map[string]any{"installationId": int64(42)}
			dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			for gvr, u := range map[schema.GroupVersionResource]*unstructured.Unstructured{
				kube.GVRProjects: {Object: map[string]any{"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoProject",
					"metadata": map[string]any{"name": "shop", "namespace": "kuso"}, "spec": tc.project}},
				kube.GVRServices: {Object: map[string]any{"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoService",
					"metadata": map[string]any{"name": "shop-web", "namespace": tc.ns}, "spec": tc.spec}},
			} {
				if err := dyn.Tracker().Create(gvr, u, u.GetNamespace()); err != nil {
					t.Fatal(err)
				}
			}
			m := &recMinter{}
			r := &GithubRepoResolver{Kube: &kube.Client{Dynamic: dyn}, Tokens: m, Namespace: "kuso"}
			info, err := r.Resolve(context.Background(), db.Incident{ID: "inc-1", Project: "shop", Service: "web"})
			if err != nil {
				t.Fatal(err)
			}
			if m.owner != "acme" || m.repo != "shop" || info.DefaultBranch != "master" || info.GitToken == "" {
				t.Errorf("minted for %s/%s, info %+v", m.owner, m.repo, info)
			}
		})
	}
}
