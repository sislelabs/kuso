package projects

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A value written without --secret reads back in env list; a --secret
// value, a credential-looking name and a key from before the record stay
// masked, and a value another writer changed stops reading as plain.
func TestEnvListShowsPlainManagedValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	for name, value := range map[string]string{"GREETING": "hello", "API_KEY": "sk_live_1", "SWAPPED": "one"} {
		if _, err := s.SetEnvValue(ctx, "alpha", "web", name, value); err != nil {
			t.Fatal(err)
		}
	}
	secret := "hunter2"
	if _, err := s.SetEnvVar(ctx, "alpha", "web", "PASSPHRASE_X", SetEnvVarRequest{SecretValue: &secret}); err != nil {
		t.Fatal(err)
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets("kuso")
	sec, err := secrets.Get(ctx, "alpha-web-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sec.Data["LEGACY"] = []byte("old")
	sec.Data["SWAPPED"] = []byte("two")
	if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	list, err := s.GetEnv(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]EnvVar{}
	for _, e := range list {
		got[e.Name] = e
	}
	plain := func(e EnvVar) string {
		if e.Plain == nil {
			return "unknown"
		}
		if *e.Plain {
			return "plain"
		}
		return "secret"
	}
	for name, want := range map[string][2]string{
		"GREETING":     {"plain", "hello"},
		"API_KEY":      {"secret", ""},
		"PASSPHRASE_X": {"secret", ""},
		"SWAPPED":      {"secret", ""},
		"LEGACY":       {"unknown", ""},
	} {
		e := got[name]
		if plain(e) != want[0] || e.Value != want[1] || e.Source != managedSecretSource {
			t.Errorf("%s: %s %q (source %q), want %s %q", name, plain(e), e.Value, e.Source, want[0], want[1])
		}
	}
}
