package reconcilehealth

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A <addon>-conn Secret with no KusoAddon behind it is the fingerprint
// of a leaked addon: the CR is gone, but the credential (and, for an
// instance-pg addon, the logical database it names) is still there.
//
// This is how 16 databases hid on the production cluster. Each still
// had a live-looking *-conn Secret, so a "does anything reference it?"
// check said yes, while nothing actually consumed them. Detection has
// to key off the ABSENCE of the owning CR, not the presence of a
// reference.
func TestDetectOrphanConnSecrets(t *testing.T) {
	t.Parallel()
	secrets := []corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{
			Name: "novella-db-conn", Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "novella"},
		}},
		{ObjectMeta: metav1.ObjectMeta{
			Name: "novella-db-staging-conn", Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "novella"},
		}},
		// Not a conn secret at all — must be ignored.
		{ObjectMeta: metav1.ObjectMeta{Name: "novella-novella30-secrets", Namespace: "kuso"}},
	}
	// Only the production addon still exists.
	live := map[string]bool{"novella-db": true}

	got := detectOrphanConnSecrets(secrets, live)

	if len(got) != 1 {
		t.Fatalf("found %d orphans, want 1: %+v", len(got), got)
	}
	if got[0].Resource != "novella-db-staging-conn" {
		t.Errorf("Resource = %q, want novella-db-staging-conn", got[0].Resource)
	}
	if got[0].Project != "novella" {
		t.Errorf("Project = %q, want novella", got[0].Project)
	}
	if got[0].Kind != KindOrphanConnSecret {
		t.Errorf("Kind = %q, want %q", got[0].Kind, KindOrphanConnSecret)
	}
	// Must never auto-remediate: dropping a credential could orphan a
	// database an operator still wants to recover.
	if got[0].Safe {
		t.Error("orphan cleanup must not be marked Safe for unattended auto-remediation")
	}
	if got[0].RunbookCmd == "" {
		t.Error("an operator needs a concrete command to act on this")
	}
}

// A live addon's conn secret must never be reported.
func TestDetectOrphanConnSecrets_IgnoresLiveAddons(t *testing.T) {
	t.Parallel()
	secrets := []corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "gadgets-psdb-conn", Namespace: "kuso"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "orchid-db-conn", Namespace: "kuso-orchid"}},
	}
	live := map[string]bool{"gadgets-psdb": true, "orchid-db": true}

	if got := detectOrphanConnSecrets(secrets, live); len(got) != 0 {
		t.Fatalf("reported %d orphans for live addons: %+v", len(got), got)
	}
}

// kuso-postgres-conn is the CONTROL-PLANE database credential, mounted
// by kuso-server and kuso-pgbouncer. No KusoAddon is named
// "kuso-postgres" — it is platform infrastructure, not a tenant addon —
// so a naive "conn Secret with no CR" rule flags it, and acting on that
// would delete the credential the server itself runs on.
//
// Any platform-owned conn Secret must be excluded by name.
func TestDetectOrphanConnSecrets_SkipsPlatformSecrets(t *testing.T) {
	t.Parallel()
	secrets := []corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "kuso-postgres-conn", Namespace: "kuso"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "kuso-instance-pg-conn", Namespace: "kuso"}},
		// A genuine orphan alongside them, to prove the filter is not
		// simply dropping everything.
		{ObjectMeta: metav1.ObjectMeta{Name: "novella-db-staging-conn", Namespace: "kuso"}},
	}
	got := detectOrphanConnSecrets(secrets, map[string]bool{})

	for _, iss := range got {
		if iss.Resource == "kuso-postgres-conn" {
			t.Fatal("kuso-postgres-conn reported as an orphan — it is the " +
				"control-plane DB credential mounted by kuso-server and " +
				"kuso-pgbouncer; deleting it takes down the platform")
		}
		if iss.Resource == "kuso-instance-pg-conn" {
			t.Error("kuso-instance-pg-conn reported as an orphan — it is the " +
				"shared instance-pg admin credential")
		}
	}
	if len(got) != 1 || got[0].Resource != "novella-db-staging-conn" {
		t.Fatalf("expected exactly the real orphan, got %+v", got)
	}
}
