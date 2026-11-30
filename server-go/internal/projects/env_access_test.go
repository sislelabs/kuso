package projects

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

const accessSecret = "alpha-web-staging-ingress-auth"

// accessFixture: web with a production and a staging env, on a cluster
// whose operator may render Middlewares.
func accessFixture(t *testing.T, staging kube.KusoEnvironmentSpec, extra ...*corev1.Secret) (*Service, *k8sfake.Clientset) {
	t.Helper()
	if staging.Kind == "" {
		staging.Kind = "custom"
	}
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", staging),
	)
	cs := k8sfake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "kuso-operator-controller-manager", Namespace: "kuso-operator-system"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "manager", Env: []corev1.EnvVar{{Name: "KUSO_INGRESS_LIMITS", Value: "true"}},
		}}}}},
	})
	for _, sec := range extra {
		if err := cs.Tracker().Add(sec); err != nil {
			t.Fatal(err)
		}
	}
	cs.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{{
		GroupVersion: "traefik.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "middlewares", Kind: "Middleware"}},
	}}
	s.Kube.Clientset = cs
	return s, cs
}

func accessSpec(t *testing.T, s *Service, env string) kube.KusoEnvironmentSpec {
	t.Helper()
	e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", env)
	if err != nil {
		t.Fatal(err)
	}
	return e.Spec
}

func accessSecretIn(cs *k8sfake.Clientset, name string) *corev1.Secret {
	sec, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return sec
}

// The password reaches the cluster only as a bcrypt hash, in a Secret no
// pod mounts, and reaches neither the CR, the revisions nor the read API.
func TestSetEnvPassword_StoresOnlyTheHash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{EnvFromSecrets: []string{"alpha-web-secrets"}})
	var snaps []string
	s.RecordRevision = func(_ context.Context, _, _, _, summary string, snap []byte) {
		snaps = append(snaps, summary+string(snap))
	}
	const pw = "correct-horse-battery"
	out, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{Username: "team", Password: pw})
	if err != nil {
		t.Fatal(err)
	}
	if out.Password != "" || out.Generated {
		t.Errorf("a supplied password came back: %+v", out)
	}
	sec := accessSecretIn(cs, accessSecret)
	if sec == nil {
		t.Fatal("no secret")
	}
	user, hash, _ := strings.Cut(strings.TrimSpace(string(sec.Data["users"])), ":")
	if user != "team" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
		t.Fatalf("users = %q", sec.Data["users"])
	}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Kind != "KusoEnvironment" || sec.Labels[labelProject] != "alpha" {
		t.Errorf("owner %v labels %v", sec.OwnerReferences, sec.Labels)
	}
	spec := accessSpec(t, s, "alpha-web-staging")
	if spec.BasicAuthSecret != accessSecret || len(spec.BasicAuthMarker) != 32 {
		t.Errorf("spec = %q %q", spec.BasicAuthSecret, spec.BasicAuthMarker)
	}
	if slices.Contains(spec.EnvFromSecrets, accessSecret) {
		t.Error("password secret mounted into pods")
	}
	if p := accessSpec(t, s, "alpha-web-production"); p.BasicAuthSecret != "" {
		t.Error("production got the password too")
	}
	access, err := s.GetEnvAccess(ctx, "alpha", "web", "staging")
	if err != nil || access.Password.Username != "team" || access.Password.Source != "environment" {
		t.Fatalf("access %+v %v", access, err)
	}
	raw, _ := json.Marshal(access)
	crRaw, _ := json.Marshal(spec)
	for what, blob := range map[string]string{"api": string(raw), "cr": string(crRaw), "revisions": strings.Join(snaps, "")} {
		if strings.Contains(blob, pw) || strings.Contains(blob, hash) {
			t.Errorf("%s leaks the password or hash", what)
		}
	}
	if len(snaps) != 1 || !RevisionInformational([]byte(snaps[0][strings.Index(snaps[0], "{"):])) {
		t.Errorf("revisions = %q", snaps)
	}

	// A rotation keeps the marker, so the Ingress chain doesn't change.
	gen, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{})
	if err != nil || !gen.Generated || len(gen.Password) < 20 || gen.Username != DefaultAccessUsername {
		t.Fatalf("generated %+v %v", gen, err)
	}
	if accessSpec(t, s, "alpha-web-staging").BasicAuthMarker != spec.BasicAuthMarker {
		t.Error("marker changed on rotation")
	}
	_, hash, _ = strings.Cut(strings.TrimSpace(string(accessSecretIn(cs, accessSecret).Data["users"])), ":")
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(gen.Password)) != nil {
		t.Error("generated password does not match the stored hash")
	}

	if err := s.ClearEnvPassword(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatal(err)
	}
	spec = accessSpec(t, s, "alpha-web-staging")
	if spec.BasicAuthSecret != "" || spec.BasicAuthMarker != "" || accessSecretIn(cs, accessSecret) != nil {
		t.Errorf("after unprotect: %+v", spec.BasicAuthSecret)
	}
}

func TestSetEnvPassword_Refusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ok := SetEnvPasswordRequest{Password: "longenough"}
	cases := map[string]struct {
		spec   kube.KusoEnvironmentSpec
		extra  *corev1.Secret
		req    SetEnvPasswordRequest
		tweak  func(*Service, *k8sfake.Clientset)
		target [3]string
		want   error
	}{
		"short":            {req: SetEnvPasswordRequest{Password: "1234567"}, want: ErrInvalid},
		"past bcrypt":      {req: SetEnvPasswordRequest{Password: strings.Repeat("a", 73)}, want: ErrInvalid},
		"newline":          {req: SetEnvPasswordRequest{Password: "abcdefgh\ni"}, want: ErrInvalid},
		"colon in user":    {req: SetEnvPasswordRequest{Username: "a:b", Password: "longenough"}, want: ErrInvalid},
		"newline in user":  {req: SetEnvPasswordRequest{Username: "a\nb", Password: "longenough"}, want: ErrInvalid},
		"preview":          {req: ok, spec: kube.KusoEnvironmentSpec{Kind: "preview"}, want: ErrConflict},
		"worker":           {req: ok, spec: kube.KusoEnvironmentSpec{Runtime: "worker"}, want: ErrInvalid},
		"internal":         {req: ok, spec: kube.KusoEnvironmentSpec{Internal: true}, want: ErrInvalid},
		"other class":      {req: ok, spec: kube.KusoEnvironmentSpec{IngressClassName: "nginx"}, want: ErrConflict},
		"someone's secret": {req: ok, extra: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: accessSecret, Namespace: "kuso"}}, want: ErrConflict},
		"other project's": {req: ok, extra: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: accessSecret, Namespace: "kuso",
			Labels: map[string]string{labelSecretRole: ingressAuthRole, labelProject: "beta"}}}, want: ErrConflict},
		"no env":        {req: ok, target: [3]string{"alpha", "web", "nope"}, want: ErrNotFound},
		"other service": {req: ok, target: [3]string{"alpha", "web-staging", "x"}, want: ErrNotFound},
		"limits off": {req: ok, want: ErrConflict, tweak: func(_ *Service, cs *k8sfake.Clientset) {
			d, _ := cs.AppsV1().Deployments("kuso-operator-system").Get(ctx, "kuso-operator-controller-manager", metav1.GetOptions{})
			d.Spec.Template.Spec.Containers[0].Env = nil
			_, _ = cs.AppsV1().Deployments("kuso-operator-system").Update(ctx, d, metav1.UpdateOptions{})
		}},
		"no traefik CRDs": {req: ok, want: ErrConflict, tweak: func(_ *Service, cs *k8sfake.Clientset) {
			cs.Discovery().(*fakediscovery.FakeDiscovery).Resources = nil
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var extra []*corev1.Secret
			if c.extra != nil {
				extra = append(extra, c.extra)
			}
			s, cs := accessFixture(t, c.spec, extra...)
			if c.tweak != nil {
				c.tweak(s, cs)
			}
			tgt := c.target
			if tgt[0] == "" {
				tgt = [3]string{"alpha", "web", "staging"}
			}
			_, err := s.SetEnvPassword(ctx, tgt[0], tgt[1], tgt[2], c.req)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if c.req.Password != "" && strings.Contains(err.Error(), c.req.Password) {
				t.Errorf("error echoes the password: %v", err)
			}
			if accessSpec(t, s, "alpha-web-staging").BasicAuthSecret != "" {
				t.Error("env protected despite the refusal")
			}
			if c.extra != nil && string(accessSecretIn(cs, accessSecret).Data["users"]) != "" {
				t.Error("foreign secret overwritten")
			}
		})
	}
}

// Overlapping names: project "alpha", service "web" must not reach an env
// CR of another project or service with the same concatenated name.
func TestEnvAccess_OwnershipChecked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := accessFixture(t, kube.KusoEnvironmentSpec{})
	// CR alpha-web-staging, addressed as service "web-staging"'s parts.
	if _, err := s.SetEnvMaintenance(ctx, "alpha-web", "staging", "production", EnvMaintenance{Enabled: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	// Same project: alpha-web-staging belongs to web, not to a service
	// whose name is a prefix of it.
	w := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}),
		seedEnv("alpha", "web-x", "production", "main", "alpha-web-x-production"))
	if _, err := w.SetEnvMaintenance(ctx, "alpha", "web", "x-production", EnvMaintenance{Enabled: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("reached another service's env: err = %v", err)
	}
	if _, err := w.SetEnvMaintenance(ctx, "alpha", "web-x", "production", EnvMaintenance{Enabled: true}); err != nil {
		t.Errorf("own env: %v", err)
	}
}

func TestSetEnvMaintenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := accessFixture(t, kube.KusoEnvironmentSpec{})
	var summaries []string
	s.RecordRevision = func(_ context.Context, _, _, _, summary string, _ []byte) { summaries = append(summaries, summary) }
	for _, bad := range []EnvMaintenance{
		{Enabled: true, Message: strings.Repeat("я", 281)},
		{Enabled: true, RetryAfterSeconds: -1},
		{Enabled: true, RetryAfterSeconds: 86401},
	} {
		if _, err := s.SetEnvMaintenance(ctx, "alpha", "web", "staging", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}
	got, err := s.SetEnvMaintenance(ctx, "alpha", "web", "staging", EnvMaintenance{Enabled: true, Message: " " + strings.Repeat("я", 280) + " ", RetryAfterSeconds: 60})
	if err != nil || !got.Enabled || got.RetryAfterSeconds != 60 {
		t.Fatalf("%+v %v", got, err)
	}
	if p := accessSpec(t, s, "alpha-web-production"); p.Maintenance != nil {
		t.Error("production went into maintenance too")
	}
	// A service-wide save must wipe neither setting.
	if _, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{Password: "longenough"}); err != nil {
		t.Fatal(err)
	}
	port, stopped := int32(4000), true
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port, Stopped: &stopped}); err != nil {
		t.Fatal(err)
	}
	spec := accessSpec(t, s, "alpha-web-staging")
	if spec.Port != 4000 || !spec.InMaintenance() || spec.BasicAuthSecret == "" || spec.BasicAuthMarker == "" {
		t.Errorf("after PatchService: port %d maintenance %v auth %q", spec.Port, spec.InMaintenance(), spec.BasicAuthSecret)
	}
	if got, err := s.SetEnvMaintenance(ctx, "alpha", "web", "staging", EnvMaintenance{}); err != nil || got.Enabled {
		t.Fatalf("off: %+v %v", got, err)
	}
	if accessSpec(t, s, "alpha-web-staging").Maintenance != nil {
		t.Error("maintenance still on the CR")
	}
	if len(summaries) < 2 || summaries[0] != "env staging: maintenance on" || summaries[len(summaries)-1] != "env staging: maintenance off" {
		t.Errorf("revisions = %q", summaries)
	}

	w, _ := accessFixture(t, kube.KusoEnvironmentSpec{Kind: "preview"})
	if _, err := w.SetEnvMaintenance(ctx, "alpha", "web", "staging", EnvMaintenance{Enabled: true}); !errors.Is(err, ErrConflict) {
		t.Errorf("preview: %v", err)
	}
}

// A toggle that renders nothing (the Ingress already points at the
// activator) must not show "Applying changes…".
func TestSetEnvMaintenance_NoRenderWritesAsBookkeeping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name string
		spec kube.KusoEnvironmentSpec
		want []string
	}{
		{"awake", kube.KusoEnvironmentSpec{}, []string{"", kube.FieldManagerBookkeeping, ""}},
		{"sleeps", kube.KusoEnvironmentSpec{AutoSleep: true}, []string{kube.FieldManagerBookkeeping, kube.FieldManagerBookkeeping, kube.FieldManagerBookkeeping}},
	} {
		s, _ := accessFixture(t, c.spec)
		var managers []string
		s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			managers = append(managers, a.(k8stesting.UpdateActionImpl).UpdateOptions.FieldManager)
			return false, nil, nil
		})
		for _, m := range []EnvMaintenance{{Enabled: true}, {Enabled: true, Message: "new"}, {}} {
			if _, err := s.SetEnvMaintenance(ctx, "alpha", "web", "staging", m); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(managers, c.want) {
			t.Errorf("%s: managers %q, want %q", c.name, managers, c.want)
		}
	}
}

func TestEnvAccess_DeleteRemovesTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, del := range map[string]func(*Service) error{
		"environment": func(s *Service) error { return s.DeleteEnvironment(ctx, "alpha", "alpha-web-staging") },
		"service":     func(s *Service) error { return s.DeleteService(ctx, "alpha", "web") },
		"env group":   func(s *Service) error { return s.DeleteEnvGroup(ctx, "alpha", "staging") },
		"project":     func(s *Service) error { return s.Delete(ctx, "alpha") },
	} {
		t.Run(name, func(t *testing.T) {
			s, cs := accessFixture(t, kube.KusoEnvironmentSpec{})
			if _, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{Password: "longenough"}); err != nil {
				t.Fatal(err)
			}
			if err := del(s); err != nil {
				t.Fatal(err)
			}
			if accessSecretIn(cs, accessSecret) != nil {
				t.Error("password secret left behind")
			}
		})
	}
}

// The renamed env must keep its password: dropping the ref would publish
// it, and the old ref names a Secret that goes with the old env.
func TestEnvAccess_RenameKeepsPasswordAndMaintenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{Maintenance: &kube.KusoMaintenance{Enabled: true, Message: "m"}})
	if _, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{Username: "team", Password: "longenough"}); err != nil {
		t.Fatal(err)
	}
	users := string(accessSecretIn(cs, accessSecret).Data["users"])
	marker := accessSpec(t, s, "alpha-web-staging").BasicAuthMarker
	if _, err := s.RenameService(ctx, "alpha", "web", "shop"); err != nil {
		t.Fatal(err)
	}
	spec := accessSpec(t, s, "alpha-shop-staging")
	if spec.BasicAuthSecret != "alpha-shop-staging-ingress-auth" || spec.BasicAuthMarker != marker || !spec.InMaintenance() {
		t.Errorf("renamed env: %q maintenance %v", spec.BasicAuthSecret, spec.InMaintenance())
	}
	sec := accessSecretIn(cs, "alpha-shop-staging-ingress-auth")
	if sec == nil || string(sec.Data["users"]) != users || sec.OwnerReferences[0].Name != "alpha-shop-staging" || sec.Labels[labelService] != "shop" {
		t.Errorf("copied secret = %+v", sec)
	}
	if accessSecretIn(cs, accessSecret) != nil {
		t.Error("old secret left behind")
	}
}

// A clone starts with neither: a copied ref would name a Secret it doesn't
// own, and a copied maintenance flag would take the new env down.
func TestEnvAccess_ClonesStartWithNeither(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := accessFixture(t, kube.KusoEnvironmentSpec{})
	if _, err := s.SetEnvPassword(ctx, "alpha", "web", "production", SetEnvPasswordRequest{Password: "longenough"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetEnvMaintenance(ctx, "alpha", "web", "production", EnvMaintenance{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "qa"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "demo", Branch: "demo", ShareAddons: true}); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"alpha-web-qa-production", "alpha-web-demo"} {
		spec := accessSpec(t, s, env)
		if spec.BasicAuthSecret != "" || spec.BasicAuthMarker != "" || spec.Maintenance != nil {
			t.Errorf("%s inherited access settings: %q %v", env, spec.BasicAuthSecret, spec.Maintenance)
		}
	}
	// "web --env qa" reaches the group's clone.
	if _, err := s.SetEnvMaintenance(ctx, "alpha", "web", "qa", EnvMaintenance{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if sp := accessSpec(t, s, "alpha-web-qa-production"); !sp.InMaintenance() {
		t.Error("web --env qa did not reach the clone")
	}
}

func TestValidatePreviewAuthSecret_RefusesManagedPassword(t *testing.T) {
	t.Parallel()
	if err := validatePreviewAuthSecret(accessSecret); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
	if err := validatePreviewAuthSecret("alpha-preview-auth"); err != nil {
		t.Errorf("ordinary name refused: %v", err)
	}
}
