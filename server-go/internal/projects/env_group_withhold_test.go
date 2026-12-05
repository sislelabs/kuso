package projects

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// A caller who may not read the project's secrets gets a group with none of
// production's values: they could otherwise point the copy at a host of
// their own and collect them (ROLES.md: copying another environment's data
// needs a project admin).
func TestCreateEnvGroup_WithholdsProductionSecretsFromNonReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: kube.ServiceSecretName("acme", "web"), Namespace: "kuso"},
		Data: map[string][]byte{
			"ELASTIC_PASSWORD": []byte("prod-pw"),
			"OPENAI_API_KEY":   []byte("sk-prod"),
			"UNSET":            []byte(""),
		},
	}
	shared := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "acme-shared", Namespace: "kuso"},
		Data: map[string][]byte{"STRIPE_KEY": []byte("sk_live")}}
	s := fakeServiceWithSecrets(t, []runtime.Object{src, shared},
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080, SharedEnvKeys: []string{"STRIPE_KEY"}}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
	)

	sum, err := s.CreateEnvGroup(ctx, "acme", CreateEnvGroupRequest{Name: "stg2"})
	if err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	copied, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, kube.ServiceSecretName("acme", "web-stg2"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("clone secret: %v", err)
	}
	for k, v := range copied.Data {
		if len(v) != 0 {
			t.Errorf("clone secret %s = %q, want it left empty", k, v)
		}
	}
	if _, ok := copied.Data["OPENAI_API_KEY"]; !ok {
		t.Errorf("clone secret dropped OPENAI_API_KEY; it should stay as a key that needs a value: %v", copied.Data)
	}
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "acme-web-stg2")
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.Spec.SharedEnvKeys) != 0 {
		t.Errorf("clone inherits shared keys %v", svc.Spec.SharedEnvKeys)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-web-stg2-production")
	if err != nil {
		t.Fatal(err)
	}
	// The env's own copy of the subscription is what an addon refresh reads.
	if env.Spec.SharedEnvKeys == nil || len(env.Spec.SharedEnvKeys) != 0 {
		t.Errorf("clone env subscribes shared keys %#v", env.Spec.SharedEnvKeys)
	}
	for _, v := range env.Spec.EnvVars {
		if v.Name == "STRIPE_KEY" {
			t.Errorf("clone env references STRIPE_KEY: %+v", v)
		}
	}
	for _, n := range kube.SharedSecretNames("acme") {
		if slices.Contains(env.Spec.EnvFromSecrets, n) {
			t.Errorf("clone env mounts %s: %v", n, env.Spec.EnvFromSecrets)
		}
	}
	has := func(parts ...string) bool {
		return slices.ContainsFunc(sum.Warnings, func(w string) bool {
			return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(w, p) })
		})
	}
	if !has("web-stg2: 2 secret(s) left empty (ELASTIC_PASSWORD, OPENAI_API_KEY)", "project admin", "kuso secret set acme web-stg2") {
		t.Errorf("no warning naming the emptied secrets: %q", sum.Warnings)
	}
	if !has("web-stg2: 1 project shared secret(s) not inherited (STRIPE_KEY)", "project admin") {
		t.Errorf("no warning naming the shared keys not inherited: %q", sum.Warnings)
	}
	if has("copied with production's value") || has("inherited with production's value") {
		t.Errorf("warns of production values it didn't copy: %q", sum.Warnings)
	}
}

// The flag survives a create another server takes up: the request's JSON
// leaves it out.
func TestEnvGroupOp_KeepsReadSecrets(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, []runtime.Object{&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: kube.ServiceSecretName("acme", "web"), Namespace: "kuso"},
		Data:       map[string][]byte{"API_KEY": []byte("prod")},
	}},
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
	)
	ctx := context.Background()
	req := CreateEnvGroupRequest{Name: "qa"}
	op := newEnvGroupOp(EnvGroupOpCreate, 1)
	op.Request, op.ReadSecrets = &req, true
	if err := s.saveEnvGroupOp(ctx, "acme", "qa", op); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	var stored envGroupOp
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	s.resumeEnvGroupOp(ctx, "acme", "qa", &stored)
	copied, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, kube.ServiceSecretName("acme", "web-qa"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("clone secret: %v", err)
	}
	if string(copied.Data["API_KEY"]) != "prod" {
		t.Errorf("resumed admin create emptied API_KEY: %q", copied.Data["API_KEY"])
	}
}

// A plain production value is copied as plain: it is no secret, so the
// clone lists it as plain and the copy warning leaves it out.
func TestCreateEnvGroup_KeepsPlainValuesPlain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: kube.ServiceSecretName("acme", "web"), Namespace: "kuso"},
		Data: map[string][]byte{
			"API_KEY":  []byte("sk-prod"),
			"GREETING": []byte("hello"),
		},
	}
	markEnvValueKind(src, "API_KEY", "sk-prod", false)
	markEnvValueKind(src, "GREETING", "hello", true)
	s := fakeServiceWithSecrets(t, []runtime.Object{src},
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
	)
	sum, err := s.CreateEnvGroup(ctx, "acme", CreateEnvGroupRequest{Name: "stg", ReadSecrets: true})
	if err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	copied, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, kube.ServiceSecretName("acme", "web-stg"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("clone secret: %v", err)
	}
	kinds := envValueKinds(copied)
	if p := plainState(kinds, "GREETING", string(copied.Data["GREETING"])); p == nil || !*p {
		t.Errorf("GREETING in the clone is not plain: kinds %v", kinds)
	}
	if p := plainState(kinds, "API_KEY", string(copied.Data["API_KEY"])); p == nil || *p {
		t.Errorf("API_KEY in the clone is not a secret: kinds %v", kinds)
	}
	if !slices.Contains(sum.Warnings, "web-stg: 1 secret(s) copied with production's value (API_KEY); give the group its own values, PR previews based on it won't receive these") {
		t.Errorf("copy warning should name API_KEY alone: %q", sum.Warnings)
	}
}
