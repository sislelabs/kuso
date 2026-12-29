package addons

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// An archive from before the conversion holds a data directory whose
// superuser is still kuso; a restore that expects postgres can't sign in.
func TestRestoredAppRole_FollowsTheTarget(t *testing.T) {
	t.Parallel()
	a := &kube.KusoAddon{Spec: kube.KusoAddonSpec{AppRole: true}}
	const before, since, after = "2026-12-28T00:00:00.000000Z", "2026-12-29T00:00:00.000000Z", "2026-12-30T00:00:00.000000Z"
	if !restoredAppRole(a, before) {
		t.Error("an addon created with the plain role has had it all along")
	}
	metav1.SetMetaDataAnnotation(&a.ObjectMeta, AnnAppRoleSince, since)
	if restoredAppRole(a, before) || !restoredAppRole(a, since) || !restoredAppRole(a, after) {
		t.Error("the restored roles must be those of the target time")
	}
}

// argv is in the API server's audit log and in the pod's process list, which
// the app can read while it is superuser. The new superuser's password must
// also come after the last old session is gone.
func TestHardenRole_KeepsPasswordsOutOfThePod(t *testing.T) {
	t.Parallel()
	addon := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Database: "shop"}}
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", addon))
	s.Kube.Clientset = kubefake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso"},
		Data: map[string][]byte{"POSTGRES_DB": []byte("shop"), "POSTGRES_PASSWORD": []byte("app-password")}})
	var calls []string
	lockdowns := 0
	answer := func(argv []string, stdin string) (string, string, error) {
		sql := strings.Join(argv, " ") + stdin
		calls = append(calls, sql)
		switch {
		case strings.Contains(sql, "SELECT (SELECT rolname"):
			return "kuso|t|f|f", "", nil
		case strings.Contains(sql, "SELECT datname FROM pg_database WHERE datallowconn"):
			return "shop", "", nil
		case strings.Contains(sql, "json_build_object"):
			return "{}", "", nil
		case strings.Contains(sql, "pg_terminate_backend"):
			lockdowns++
			return []string{"false", "true"}[min(lockdowns-1, 1)], "", nil
		}
		return "", "", nil
	}
	s.execFn = func(_ context.Context, _, _, _ string, argv []string) (string, string, error) {
		return answer(argv, "")
	}
	s.execStdinFn = func(_ context.Context, _, _, _ string, argv []string, stdin string) (string, string, error) {
		if strings.Contains(strings.Join(argv, " "), "ALTER") {
			t.Errorf("SQL in argv: %q", argv)
		}
		return answer(argv, stdin)
	}
	if _, err := s.HardenRole(t.Context(), "alpha", "db", HardenRoleOptions{}); err != nil {
		t.Fatal(err)
	}
	adminPw := string(s.secretValue(t.Context(), "kuso", "alpha-db-admin", "ADMIN_PASSWORD"))
	if adminPw == "" {
		t.Fatal("no admin password")
	}
	for _, c := range calls {
		if strings.Contains(c, "app-password") || strings.Contains(c, adminPw) {
			t.Errorf("sent to the pod with a password in it: %.300s", c)
		}
	}
	last := func(what string) int {
		for i, c := range slices.Backward(calls) {
			if strings.Contains(c, what) {
				return i
			}
		}
		return -1
	}
	if set, locked := last("ALTER ROLE postgres PASSWORD 'SCRAM-SHA-256$"), last("pg_terminate_backend"); lockdowns != 2 || set < locked {
		t.Errorf("superuser password set in call %d, last of %d lockdowns in call %d", set, lockdowns, locked)
	}
}

// Taken from PostgreSQL 16.
func TestScramVerifier_IsPostgres(t *testing.T) {
	t.Parallel()
	const want = "SCRAM-SHA-256$4096:fEo9q7Aw+rq4uXsh2A65kw==$Wk2KFAjzcd9Kt1faAd09azc8HKmldh4LX4BA68A1uJk=:susnlEd7HYx99z47DXESP30x31pec8LKD5YI/fky6yQ="
	salt, err := base64.StdEncoding.DecodeString(strings.Split(strings.Split(want, "$")[1], ":")[1])
	if err != nil {
		t.Fatal(err)
	}
	if got, err := scramVerifierWith("app pw'1", salt); err != nil || got != want {
		t.Errorf("got %s %v", got, err)
	}
	if _, err := scramVerifier("пароль"); err == nil {
		t.Error("took a password PostgreSQL would normalise first")
	}
}
