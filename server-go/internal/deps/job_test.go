package deps

import (
	"strings"
	"testing"
	"time"
)

func TestBuildJob_TokenNotInSpec(t *testing.T) {
	t.Parallel()
	j := buildJob(jobSpec{
		Name:           jobName(7, time.Unix(1700000000, 0)),
		Namespace:      testNS,
		Image:          "renovate:test",
		InstallationID: 7,
		Kind:           runScheduled,
		Config:         []byte(`{"repositories":["o/r"]}`),
	})
	if j.Name != "kuso-deps-7-1700000000" {
		t.Fatalf("name = %s", j.Name)
	}
	pod := j.Spec.Template.Spec
	var tokenFromSecret bool
	for _, c := range pod.Containers {
		for _, e := range c.Env {
			if strings.HasPrefix(e.Value, "ghs_") {
				t.Fatalf("env %s carries a token literal", e.Name)
			}
			if e.Name == "RENOVATE_TOKEN" {
				if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil ||
					e.ValueFrom.SecretKeyRef.Name != j.Name || e.ValueFrom.SecretKeyRef.Key != tokenKey {
					t.Fatalf("RENOVATE_TOKEN = %+v, want secretKeyRef %s/%s", e, j.Name, tokenKey)
				}
				tokenFromSecret = true
			}
		}
	}
	if !tokenFromSecret {
		t.Fatal("RENOVATE_TOKEN missing")
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("service account token must not be mounted")
	}
	if pod.SecurityContext == nil || pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatal("pod must run as non-root")
	}
	if *j.Spec.BackoffLimit != 0 || *j.Spec.ActiveDeadlineSeconds != 3300 || *j.Spec.TTLSecondsAfterFinished != 86400 {
		t.Fatalf("job limits = %d/%d/%d", *j.Spec.BackoffLimit, *j.Spec.ActiveDeadlineSeconds, *j.Spec.TTLSecondsAfterFinished)
	}
	for k, v := range map[string]string{
		"app.kubernetes.io/name":       "kuso-deps",
		"app.kubernetes.io/managed-by": "kuso-server",
		labelInstallation:              "7",
	} {
		if j.Labels[k] != v || j.Spec.Template.Labels[k] != v {
			t.Fatalf("label %s = %q/%q, want %q", k, j.Labels[k], j.Spec.Template.Labels[k], v)
		}
	}
}

// Renovate gets a GitHub App token, so it must not follow a tag.
func TestRenovateImageIsPinnedByDigest(t *testing.T) {
	t.Setenv("KUSO_DEPS_IMAGE", "")
	if img := ImageFromEnv(); !strings.Contains(img, "@sha256:") {
		t.Errorf("image = %s, want a digest", img)
	}
}
