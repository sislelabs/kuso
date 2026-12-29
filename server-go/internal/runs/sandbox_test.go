package runs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// sandboxFixture: service web with production (production's db, the
// service secret, the project secret), qa (its own db-qa, production's
// db too, its env secret) and an env group's web-staging clone that runs
// only in staging.
func sandboxFixture(t *testing.T) (*Service, *dynamicfake.FakeDynamicClient, *kubefake.Clientset) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns: "KusoRunList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	svc := func(name, label string) {
		l := map[string]string{kube.LabelProject: "alpha"}
		if label != "" {
			l[kube.LabelEnv] = label
		}
		seed(kube.GVRServices, "KusoService", &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l}, Spec: kube.KusoServiceSpec{Project: "alpha"}})
	}
	svc("alpha-web", "")
	svc("alpha-web-staging", "staging")
	env := func(name, service, label string, from []string, vars []kube.KusoEnvVar) {
		seed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, UID: "uid-" + "x", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: service, kube.LabelEnv: label}},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-" + service, Kind: "custom", EnvScope: label, Branch: label + "-branch",
				Image: &kube.KusoImage{Repository: "r/alpha/" + service, Tag: "t-" + label}, EnvFromSecrets: from, EnvVars: vars},
		})
	}
	prodRef := map[string]any{"secretKeyRef": map[string]any{"name": "alpha-db-conn", "key": "DATABASE_URL"}}
	qaRef := map[string]any{"secretKeyRef": map[string]any{"name": "alpha-db-qa-conn", "key": "DATABASE_URL"}}
	env("alpha-web-production", "web", "production",
		[]string{"alpha-db-conn", "alpha-web-secrets", "alpha-shared", "kuso-instance-shared", "alpha-db-used-conn"},
		[]kube.KusoEnvVar{{Name: "MODE", Value: "prod"}, {Name: "PROD_DB", ValueFrom: prodRef}})
	env("alpha-web-qa", "web", "qa",
		[]string{"alpha-db-qa-conn", "alpha-db-conn", "alpha-web-secrets", "alpha-web-qa-secrets", "alpha-shared", "kuso-instance-shared", "alpha-mail-conn", "alpha-db-used-conn", "alpha-db-inst-conn"},
		[]kube.KusoEnvVar{{Name: "MODE", Value: "qa"}, {Name: "DB", ValueFrom: qaRef}, {Name: "PROD_DB", ValueFrom: prodRef}})
	env("alpha-web-staging-production", "web-staging", "staging",
		[]string{"alpha-web-staging-secrets", "alpha-db-staging-conn"}, nil)
	addon := func(name, kind, label string) {
		l := map[string]string{kube.LabelProject: "alpha"}
		if label != "" {
			l[kube.LabelEnv] = label
		}
		seed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: kind}})
	}
	addon("alpha-db", "postgres", "")
	addon("alpha-db-qa", "postgres", "qa")
	addon("alpha-db-staging", "postgres", "staging")
	addon("alpha-mail", "mailpit", "")
	// qa's by label, but production reads it; and a database on a shared server.
	addon("alpha-db-used", "postgres", "qa")
	seed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-inst", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "qa"}},
		Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", UseInstanceAddon: "pg"}})
	cs := kubefake.NewSimpleClientset()
	s := New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso", slog.New(slog.DiscardHandler))
	return s, dyn, cs
}

func mustCreate(t *testing.T, s *Service, req SandboxRequest) *kube.KusoRun {
	t.Helper()
	out, err := s.CreateSandbox(context.Background(), "alpha", req)
	if err != nil {
		t.Fatalf("create %+v: %v", req, err)
	}
	return out
}

func varNames(vars []kube.KusoRunEnv) []string {
	var out []string
	for _, v := range vars {
		out = append(out, v.Name)
	}
	return out
}

// Production's addons and shared secrets never reach a sandbox unless a
// project admin asks for them, in any environment.
func TestSandboxWithholdsProductionData(t *testing.T) {
	t.Parallel()
	prodConns := []string{"alpha-db-conn", "alpha-web-secrets", "alpha-shared", "kuso-instance-shared", "alpha-db-used-conn", "alpha-db-inst-conn"}
	for _, c := range []struct {
		name       string
		req        SandboxRequest
		wantFrom   []string
		wantVars   []string
		noProdData bool
	}{
		{"qa, editor", SandboxRequest{Service: "web", Env: "qa"},
			[]string{"alpha-db-qa-conn", "alpha-mail-conn"}, []string{"DB"}, true},
		{"qa, admin", SandboxRequest{Service: "web", Env: "qa", ReadSecrets: true},
			[]string{"alpha-db-qa-conn", "alpha-web-qa-secrets", "alpha-mail-conn"}, []string{"MODE", "DB"}, true},
		{"production, admin", SandboxRequest{Service: "web", ReadSecrets: true},
			nil, []string{"MODE"}, true},
		{"staging clone owns its service secret", SandboxRequest{Service: "web-staging", Env: "staging", ReadSecrets: true},
			[]string{"alpha-web-staging-secrets", "alpha-db-staging-conn"}, nil, true},
		{"no service, qa", SandboxRequest{Env: "qa", Image: "node:22"},
			[]string{"alpha-db-qa-conn", "alpha-mail-conn"}, nil, true},
		{"no service, production", SandboxRequest{Image: "node:22", ReadSecrets: true},
			[]string{"alpha-mail-conn"}, nil, true},
		{"no service, production, admin opts in", SandboxRequest{Image: "node:22", ReadSecrets: true, AllowProductionData: true},
			[]string{"alpha-db-conn", "alpha-mail-conn"}, nil, false},
		{"qa, admin opts in", SandboxRequest{Service: "web", Env: "qa", ReadSecrets: true, AllowProductionData: true},
			[]string{"alpha-db-qa-conn", "alpha-db-conn", "alpha-web-secrets", "alpha-web-qa-secrets", "alpha-shared", "kuso-instance-shared", "alpha-mail-conn", "alpha-db-used-conn", "alpha-db-inst-conn"},
			[]string{"MODE", "DB", "PROD_DB"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, _ := sandboxFixture(t)
			r := mustCreate(t, s, c.req)
			if !slices.Equal(r.Spec.EnvFromSecrets, c.wantFrom) {
				t.Errorf("envFrom = %v, want %v", r.Spec.EnvFromSecrets, c.wantFrom)
			}
			if got := varNames(r.Spec.Env); !slices.Equal(got, c.wantVars) {
				t.Errorf("vars = %v, want %v", got, c.wantVars)
			}
			if c.noProdData {
				for _, p := range prodConns {
					if slices.Contains(r.Spec.EnvFromSecrets, p) {
						t.Errorf("mounted production's %s", p)
					}
				}
				for _, v := range r.Spec.Env {
					if ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any); ref != nil && slices.Contains(prodConns, ref["name"].(string)) {
						t.Errorf("variable %s reads production's %s", v.Name, ref["name"])
					}
				}
			}
			if r.Spec.Mode != kube.RunModeSandbox || !slices.Equal(r.Spec.Command, []string{"sleep", "infinity"}) {
				t.Errorf("not a sandbox: %+v", r.Spec)
			}
		})
	}
}

func TestSandboxProductionDataNeedsAnAdminWithEveryEnvironment(t *testing.T) {
	t.Parallel()
	s, _, _ := sandboxFixture(t)
	for _, req := range []SandboxRequest{
		{Service: "web", Env: "qa", AllowProductionData: true},
		{Service: "web", Env: "qa", AllowProductionData: true, ReadSecrets: true, Isolated: true},
	} {
		if _, err := s.CreateSandbox(context.Background(), "alpha", req); !errors.Is(err, ErrForbidden) {
			t.Errorf("%+v: %v, want forbidden", req, err)
		}
	}
}

func TestSandboxCreateShape(t *testing.T) {
	t.Parallel()
	s, _, _ := sandboxFixture(t)
	before := time.Now()
	r := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa", TTL: "90m", Storage: "2Gi", CreatedBy: "ana",
		Vars: []EnvVar{{Name: "MODE", Value: "sandbox"}, {Name: "EXTRA", Value: "1"}}})
	exp, err := time.Parse(time.RFC3339, r.Annotations[AnnSandboxExpiresAt])
	if err != nil || exp.Before(before.Add(89*time.Minute)) || exp.After(before.Add(91*time.Minute)) {
		t.Errorf("expires %q", r.Annotations[AnnSandboxExpiresAt])
	}
	if r.Spec.TimeoutSeconds < 90*60 || r.Spec.TimeoutSeconds > 90*60+int(sandboxDeadlineGrace/time.Second)+5 {
		t.Errorf("deadline %d", r.Spec.TimeoutSeconds)
	}
	if r.Labels[LabelSandbox] != "true" || r.Annotations[AnnRunEnvLabel] != "qa" || r.Spec.EnvScope != "qa" {
		t.Errorf("labels %v annotations %v", r.Labels, r.Annotations)
	}
	if len(r.OwnerReferences) != 1 || r.OwnerReferences[0].Name != "alpha-web-qa" {
		t.Errorf("owners %v", r.OwnerReferences)
	}
	lim, _ := r.Spec.Resources["limits"].(map[string]any)
	if lim["ephemeral-storage"] != "2Gi" {
		t.Errorf("resources %v", r.Spec.Resources)
	}
	if !strings.Contains(r.Name, "-sbx-") || r.Spec.TriggeredByUser != "ana" {
		t.Errorf("name %s by %s", r.Name, r.Spec.TriggeredByUser)
	}
	// The caller's variables win; values it may not read stay withheld.
	if got := varNames(r.Spec.Env); !slices.Equal(got, []string{"DB", "MODE", "EXTRA"}) || r.Spec.Env[1].Value != "sandbox" {
		t.Errorf("vars %v", r.Spec.Env)
	}
	if v := SandboxView(r); v.Env != "qa" || v.Service != "web" || v.Image != "r/alpha/web:t-qa" || !slices.Contains(v.Withheld, "alpha-db-conn") {
		t.Errorf("view %+v", v)
	}
	for _, bad := range []SandboxRequest{
		{Service: "web", Env: "qa", TTL: "25h"},
		{Service: "web", Env: "qa", TTL: "10s"},
		{Service: "web", Env: "qa", Storage: "500Gi"},
		{Service: "web", Env: "qa", Image: "evil;rm"},
		{Service: "web", Env: "qa", Image: "kuso-registry.kuso.svc:5000/other/web:1"},
		{Env: "qa"},
		{Service: "web", Env: "qa", Repo: &SandboxRepoRequest{}},
	} {
		if _, err := s.CreateSandbox(context.Background(), "alpha", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want invalid", bad, err)
		}
	}
	if _, err := s.CreateSandbox(context.Background(), "alpha", SandboxRequest{Service: "web", Env: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown env: %v", err)
	}
}

type fakeSources struct{ src CloneSource }

func (f fakeSources) CloneSource(context.Context, string, string) (CloneSource, error) {
	return f.src, nil
}

func TestSandboxCheckout(t *testing.T) {
	t.Parallel()
	s, _, cs := sandboxFixture(t)
	s.Sources = fakeSources{CloneSource{URL: "https://github.com/acme/web", DefaultBranch: "main", Token: "ghs_tok", User: "x-access-token"}}
	r := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa", Repo: &SandboxRepoRequest{}})
	if repo := r.Spec.Sandbox.Repo; repo == nil || repo.Ref != "qa-branch" || !repo.Private || repo.URL != "https://github.com/acme/web" {
		t.Fatalf("repo %+v", r.Spec.Sandbox.Repo)
	}
	sec, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), GitTokenSecretName(r.Name), metav1.GetOptions{})
	if err != nil || sec.StringData["token"] != "ghs_tok" || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Name != r.Name {
		t.Fatalf("token secret %+v %v", sec, err)
	}
	if strings.Contains(string(mustJSON(t, r.Spec)), "ghs_tok") {
		t.Error("the token is in the CR")
	}
	if _, err := s.CreateSandbox(context.Background(), "alpha", SandboxRequest{Service: "web", Env: "qa", Repo: &SandboxRepoRequest{Ref: "--upload-pack=x"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("option as a ref: %v", err)
	}
	if err := s.DeleteSandbox(context.Background(), "alpha", r.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), GitTokenSecretName(r.Name), metav1.GetOptions{}); err == nil {
		t.Error("token secret kept after delete")
	}
}

func TestSandboxQuota(t *testing.T) {
	t.Parallel()
	s, _, _ := sandboxFixture(t)
	s.SandboxQuota = 2
	a := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
	time.Sleep(2 * time.Millisecond)
	mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
	time.Sleep(2 * time.Millisecond)
	if _, err := s.CreateSandbox(context.Background(), "alpha", SandboxRequest{Service: "web", Env: "qa"}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "KUSO_SANDBOX_MAX_PER_PROJECT") {
		t.Fatalf("third: %v", err)
	}
	if err := s.DeleteSandbox(context.Background(), "alpha", a.Name); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
}

// The poller deletes a sandbox at its expiry, also one that expired while
// no poller ran, and says so; one with time left stays.
// Exec into a sandbox without a running pod says it is starting, not
// "not running yet (phase running)".
func TestSandboxPodNotRunningSaysWhy(t *testing.T) {
	t.Parallel()
	s, dyn, _ := sandboxFixture(t)
	sb := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
	setAnnotation(t, dyn, sb.Name, annRunPhase, "running")
	_, _, err := s.SandboxPod(context.Background(), "alpha", sb.Name)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), StillStarting) || strings.Contains(err.Error(), "phase") {
		t.Errorf("no pod yet: %v", err)
	}
	setAnnotation(t, dyn, sb.Name, annRunPhase, "failed")
	if _, _, err := s.SandboxPod(context.Background(), "alpha", sb.Name); err == nil || !strings.Contains(err.Error(), "has ended (failed)") {
		t.Errorf("ended: %v", err)
	}
}

func TestSandboxExpires(t *testing.T) {
	t.Parallel()
	s, dyn, _ := sandboxFixture(t)
	rec := &recordingEmitter{}
	s.Notifier = rec
	old := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa", CreatedBy: "ana"})
	time.Sleep(2 * time.Millisecond)
	live := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
	setAnnotation(t, dyn, old.Name, AnnSandboxExpiresAt, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))

	p := &Poller{Svc: s}
	if err := p.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSandbox(context.Background(), "alpha", old.Name); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired sandbox still there: %v", err)
	}
	if _, err := s.GetSandbox(context.Background(), "alpha", live.Name); err != nil {
		t.Errorf("live sandbox: %v", err)
	}
	if len(rec.events) != 1 || rec.events[0].Kind != "sandbox-expired" || rec.events[0].RunName != old.Name || rec.events[0].UserName != "ana" {
		t.Errorf("events %+v", rec.events)
	}
}

func TestSandboxExtendIsCapped(t *testing.T) {
	t.Parallel()
	s, _, _ := sandboxFixture(t)
	r := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa", TTL: "1h"})
	out, err := s.ExtendSandbox(context.Background(), "alpha", r.Name, "1d")
	if err != nil {
		t.Fatal(err)
	}
	exp, _ := time.Parse(time.RFC3339, out.Annotations[AnnSandboxExpiresAt])
	if limit := r.CreationTimestamp.Add(SandboxMaxLifetime); exp.After(limit.Add(time.Second)) {
		t.Errorf("extended past the lifetime: %s > %s", exp, limit)
	}
	if out.Spec.TimeoutSeconds > int(SandboxMaxLifetime/time.Second) || out.Spec.TimeoutSeconds < 23*3600 {
		t.Errorf("deadline %d", out.Spec.TimeoutSeconds)
	}
}

// Sandboxes are not runs: the runs surface never lists, cancels or deletes
// one.
func TestRunsSurfaceSkipsSandboxes(t *testing.T) {
	t.Parallel()
	s, _, _ := sandboxFixture(t)
	r := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa"})
	if list, err := s.List(context.Background(), "alpha", ""); err != nil || len(list) != 0 {
		t.Errorf("runs list: %v %v", list, err)
	}
	if _, err := s.Get(context.Background(), "alpha", r.Name); !errors.Is(err, ErrNotFound) {
		t.Errorf("runs get: %v", err)
	}
	if err := s.Cancel(context.Background(), "alpha", r.Name); !errors.Is(err, ErrNotFound) {
		t.Errorf("runs cancel: %v", err)
	}
	if list, err := s.ListSandboxes(context.Background(), "alpha", "qa"); err != nil || len(list) != 1 {
		t.Errorf("sandbox list: %v %v", list, err)
	}
	if list, _ := s.ListSandboxes(context.Background(), "alpha", "staging"); len(list) != 0 {
		t.Errorf("staging list: %v", list)
	}
}

func TestParseTTL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{"": 2 * time.Hour, "30m": 30 * time.Minute, "1d": 24 * time.Hour, "4h": 4 * time.Hour} {
		if got, err := ParseTTL(in); err != nil || got != want {
			t.Errorf("%q: %s %v", in, got, err)
		}
	}
	for _, in := range []string{"2d", "x", "0", "-1h", "1.5d"} {
		if _, err := ParseTTL(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

type recordingEmitter struct{ events []RunEvent }

func (r *recordingEmitter) Emit(e RunEvent) error {
	r.events = append(r.events, e)
	return nil
}

func setAnnotation(t *testing.T, dyn *dynamicfake.FakeDynamicClient, name, key, value string) {
	t.Helper()
	u, err := dyn.Resource(kube.GVRRuns).Namespace("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a := u.GetAnnotations()
	a[key] = value
	u.SetAnnotations(a)
	if _, err := dyn.Resource(kube.GVRRuns).Namespace("kuso").Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An environment's list of its own Secrets doesn't hand a sandbox another
// project's.
func TestSandboxListedSecretOfAnotherProject(t *testing.T) {
	s, _, cs := sandboxFixture(t)
	if _, err := cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "beta-web-secrets", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "beta"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"beta-web-secrets", "alpha-web-extra-secrets"} {
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(t.Context(), "kuso", "alpha-web-qa", func(e *kube.KusoEnvironment) error {
			e.Annotations = map[string]string{kube.AnnManagedSecrets: name}
			e.Spec.EnvFromSecrets = []string{name}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r := mustCreate(t, s, SandboxRequest{Service: "web", Env: "qa", ReadSecrets: true})
		if got := slices.Contains(r.Spec.EnvFromSecrets, name); got != strings.HasPrefix(name, "alpha-") {
			t.Errorf("%s mounted: %v", name, got)
		}
	}
}
