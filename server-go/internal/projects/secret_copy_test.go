package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// R8-REL-2: a Secret deleted seconds after an env set must come back with
// that set in it. The copy is refreshed by the write itself, carries the
// plain/secret marks, and the variable history names what an older copy
// would lose.
func TestEnvWriteRefreshesSecretCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	captureRevisions(s)
	const name = "alpha-web-secrets"
	copyOf := func() (map[string][]byte, map[string]string) {
		t.Helper()
		hist, err := s.Kube.LoadConfigHistory(ctx, "kuso", "alpha", "web")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := hist.LiveSecret(name)
		return data, hist.LiveSecretAnnotations(name)
	}

	if _, err := s.SetEnvValue(ctx, "alpha", "web", "OPTEST", "one"); err != nil {
		t.Fatal(err)
	}
	old, _ := copyOf()
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "OPTEST2", "hello"); err != nil {
		t.Fatal(err)
	}
	data, ann := copyOf()
	if string(data["OPTEST"]) != "one" || string(data["OPTEST2"]) != "hello" {
		t.Fatalf("copy after the write = %q, want both variables", data)
	}
	if ann[envValueKindsAnnotation] == "" {
		t.Fatalf("copy annotations = %v, want the value kinds", ann)
	}

	behind, err := s.VarsMissingFromCopy(ctx, "kuso", "alpha", "web", name, old)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(behind, []string{"OPTEST2"}) {
		t.Fatalf("older copy is behind on %v, want [OPTEST2]", behind)
	}
	if behind, _ := s.VarsMissingFromCopy(ctx, "kuso", "alpha", "web", name, data); len(behind) != 0 {
		t.Fatalf("current copy reported behind on %v", behind)
	}
}
