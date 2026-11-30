package projects

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func addTraefik(t *testing.T, cs *k8sfake.Clientset, etp corev1.ServiceExternalTrafficPolicy, args ...string) {
	t.Helper()
	l := map[string]string{"app.kubernetes.io/name": "traefik"}
	if err := cs.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik", Labels: l},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Args: args}}}, Status: corev1.PodStatus{PodIP: "10.42.0.2"}}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Tracker().Add(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, ExternalTrafficPolicy: etp, Selector: l}}); err != nil {
		t.Fatal(err)
	}
}

func TestSetEnvIPAllowList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{})
	addTraefik(t, cs, corev1.ServiceExternalTrafficPolicyLocal)
	req := SetEnvIPAllowListRequest{Ranges: []string{"203.0.113.9", "198.51.100.4/24"}}
	out, err := s.SetEnvIPAllowList(ctx, "alpha", "web", "staging", req)
	if err != nil || out.Applied {
		t.Fatalf("%+v %v (no Ingress carries it yet)", out, err)
	}
	spec := accessSpec(t, s, "alpha-web-staging")
	if spec.IPAllowList == nil || !slices.Equal(spec.IPAllowList.Ranges, []string{"198.51.100.0/24", "203.0.113.9/32"}) || len(spec.BasicAuthMarker) != 32 {
		t.Fatalf("spec %+v marker %q", spec.IPAllowList, spec.BasicAuthMarker)
	}
	if p := accessSpec(t, s, "alpha-web-production"); p.IPAllowList != nil {
		t.Error("production got the list too")
	}
	ing := func(name, mw string) *networkingv1.Ingress {
		return &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "alpha-web-staging"},
			Annotations: map[string]string{"traefik.ingress.kubernetes.io/router.middlewares": mw}}}
	}
	_ = cs.Tracker().Add(ing("a", "kuso-x-redirect@kubernetescrd,kuso-x-allow@kubernetescrd"))
	if a, err := s.GetEnvAccess(ctx, "alpha", "web", "staging"); err != nil || !a.IPAllowList.Enabled || !a.IPAllowList.Applied || a.IPAllowList.ProxyReason == "" || a.IPAllowList.DirectReason != "" {
		t.Errorf("access %+v %v", a, err)
	}
	_ = cs.Tracker().Add(ing("b", "kuso-x-redirect@kubernetescrd"))
	if a, _ := s.GetEnvAccess(ctx, "alpha", "web", "staging"); a.IPAllowList.Applied {
		t.Error("applied although one Ingress lacks the rule")
	}

	// A password on top shares the mark; removing either keeps it.
	if _, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearEnvPassword(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatal(err)
	}
	if got := accessSpec(t, s, "alpha-web-staging"); got.IPAllowList == nil || got.BasicAuthMarker != spec.BasicAuthMarker {
		t.Errorf("clearing the password touched the allowlist: %+v %q", got.IPAllowList, got.BasicAuthMarker)
	}
	if err := s.ClearEnvIPAllowList(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatal(err)
	}
	if got := accessSpec(t, s, "alpha-web-staging"); got.IPAllowList != nil || got.BasicAuthMarker != "" {
		t.Errorf("after clear: %+v %q", got.IPAllowList, got.BasicAuthMarker)
	}
}

func TestSetEnvIPAllowList_Refuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ok := []string{"203.0.113.9"}
	trusted := []string{"--entryPoints.web.forwardedHeaders.trustedIPs=173.245.48.0/20", "--entryPoints.websecure.forwardedHeaders.trustedIPs=173.245.48.0/20"}
	for _, c := range []struct {
		name    string
		staging kube.KusoEnvironmentSpec
		etp     corev1.ServiceExternalTrafficPolicy
		args    []string
		req     SetEnvIPAllowListRequest
		want    error
		msg     string
	}{
		{"source NAT", kube.KusoEnvironmentSpec{}, corev1.ServiceExternalTrafficPolicyCluster, nil, SetEnvIPAllowListRequest{Ranges: ok}, ErrConflict, "externalTrafficPolicy: Local"},
		{"proxy not trusted", kube.KusoEnvironmentSpec{}, corev1.ServiceExternalTrafficPolicyLocal, nil, SetEnvIPAllowListRequest{Ranges: ok, BehindProxy: true}, ErrConflict, "trusts no proxy"},
		{"proxy trusted", kube.KusoEnvironmentSpec{}, corev1.ServiceExternalTrafficPolicyLocal, trusted, SetEnvIPAllowListRequest{Ranges: ok, BehindProxy: true}, nil, ""},
		{"everyone", kube.KusoEnvironmentSpec{}, corev1.ServiceExternalTrafficPolicyLocal, nil, SetEnvIPAllowListRequest{Ranges: []string{"0.0.0.0/0"}}, ErrInvalid, "every address"},
		{"preview", kube.KusoEnvironmentSpec{Kind: "preview"}, corev1.ServiceExternalTrafficPolicyLocal, nil, SetEnvIPAllowListRequest{Ranges: ok}, ErrConflict, "previews protect"},
		{"worker", kube.KusoEnvironmentSpec{Runtime: "worker"}, corev1.ServiceExternalTrafficPolicyLocal, nil, SetEnvIPAllowListRequest{Ranges: ok}, ErrInvalid, "no public endpoint"},
		{"nginx", kube.KusoEnvironmentSpec{IngressClassName: "nginx"}, corev1.ServiceExternalTrafficPolicyLocal, nil, SetEnvIPAllowListRequest{Ranges: ok}, ErrConflict, "traefik ingress class"},
	} {
		s, cs := accessFixture(t, c.staging)
		addTraefik(t, cs, c.etp, c.args...)
		_, err := s.SetEnvIPAllowList(ctx, "alpha", "web", "staging", c.req)
		if !errors.Is(err, c.want) || (c.want == nil) != (err == nil) || err != nil && !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := accessSpec(t, s, "alpha-web-staging"); (got.IPAllowList != nil) != (c.want == nil) {
			t.Errorf("%s: spec %+v", c.name, got.IPAllowList)
		}
	}
}

func TestPreviewPassword(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{Kind: "preview"})
	const name = "previews-auth-alpha"
	if st, err := s.GetPreviewPassword(ctx, "alpha"); err != nil || st.Enabled || st.Total != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	out, err := s.SetPreviewPassword(ctx, "alpha", SetEnvPasswordRequest{Username: "team"})
	if err != nil || len(out.Password) != 32 || !out.Generated {
		t.Fatalf("%+v %v", out, err)
	}
	sec := accessSecretIn(cs, name)
	if sec == nil || !strings.HasPrefix(string(sec.Data["users"]), "team:$2") || strings.Contains(string(sec.Data["users"]), out.Password) || sec.Labels[labelProject] != "alpha" {
		t.Fatalf("secret %+v", sec)
	}
	proj, err := s.Get(ctx, "alpha")
	if err != nil || proj.Spec.Previews.BasicAuthSecret != name || validatePreviewAuthSecret(name) != nil {
		t.Fatalf("project %+v %v", proj, err)
	}
	// The live preview is behind it at once; other envs aren't.
	if got := accessSpec(t, s, "alpha-web-staging"); got.BasicAuthSecret != name || len(got.BasicAuthMarker) != 32 {
		t.Errorf("preview %q %q", got.BasicAuthSecret, got.BasicAuthMarker)
	}
	if got := accessSpec(t, s, "alpha-web-production"); got.BasicAuthSecret != "" {
		t.Error("production is behind the preview password")
	}
	if st, err := s.GetPreviewPassword(ctx, "alpha"); err != nil || !st.Enabled || st.Username != "team" || st.Source != "generated" || st.Previews != 1 {
		t.Errorf("%+v %v", st, err)
	}
	if _, err := s.SetPreviewPassword(ctx, "alpha", SetEnvPasswordRequest{Password: "short"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("short password: %v", err)
	}
	if err := s.ClearPreviewPassword(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if got := accessSpec(t, s, "alpha-web-staging"); got.BasicAuthSecret != "" || got.BasicAuthMarker != "" || accessSecretIn(cs, name) != nil {
		t.Errorf("after clear: %q, secret %v", got.BasicAuthSecret, accessSecretIn(cs, name))
	}
}

// A Secret somebody made by hand is unlinked, never overwritten or deleted.
func TestPreviewPassword_KeepsForeignSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "previews-auth-alpha", Namespace: "kuso"}, Data: map[string][]byte{"users": []byte("a:b")}}
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{Kind: "preview"}, foreign)
	if _, err := s.SetPreviewPassword(ctx, "alpha", SetEnvPasswordRequest{}); !errors.Is(err, ErrConflict) {
		t.Errorf("overwrote a foreign secret: %v", err)
	}
	if got := accessSpec(t, s, "alpha-web-staging"); got.BasicAuthSecret != "" {
		t.Error("pointed a preview at a foreign secret")
	}
	if err := s.ClearPreviewPassword(ctx, "alpha"); err != nil || accessSecretIn(cs, "previews-auth-alpha") == nil {
		t.Errorf("clear: %v", err)
	}
}
