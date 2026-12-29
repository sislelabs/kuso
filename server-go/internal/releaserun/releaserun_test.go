package releaserun

import (
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// TestBuildJob_WaitForAddonsInitContainer is the regression test for Bug B:
// the release Job must include a wait-for-addons initContainer so a
// freshly-provisioned addon that is still bootstrapping (or an addon whose
// Service is briefly re-applied during a reconcile) does not permanently
// fail the release with `connection refused`. backoffLimit stays 0 — we
// never retry a genuinely-failed migration — so the readiness wait must
// live in an initContainer that gates the migration container.
func TestBuildJob_WaitForAddonsInitContainer(t *testing.T) {
	t.Parallel()

	r := New(nil)
	env := &kube.KusoEnvironment{
		Spec: kube.KusoEnvironmentSpec{
			Project:        "alpha",
			Service:        "alpha-api",
			EnvVars:        []kube.KusoEnvVar{{Name: "ENVIRONMENT", Value: "production"}},
			EnvFromSecrets: []string{"alpha-db-conn"},
			Release:        &kube.KusoReleaseSpec{Command: []string{"sh", "-c", "migrate up"}},
		},
	}
	img := &kube.KusoImage{Repository: "registry/alpha/api", Tag: "abc"}

	job := r.buildJob(env, img, "alpha-api-production-release-abc", 600)

	pod := job.Spec.Template.Spec

	// 1. The wait-for-addons initContainer must exist and run first.
	if len(pod.InitContainers) == 0 {
		t.Fatalf("release Job is missing the wait-for-addons initContainer; got none")
	}
	wait := pod.InitContainers[0]
	if wait.Name != "wait-for-addons" {
		t.Fatalf("expected first initContainer to be wait-for-addons, got %q (all: %v)", wait.Name, pod.InitContainers)
	}

	// 2. It must run a shell script that TCP-waits on the addon URLs.
	if len(wait.Command) < 3 || wait.Command[0] != "sh" || wait.Command[1] != "-c" {
		t.Fatalf("wait-for-addons command should be [sh -c <script>], got %v", wait.Command)
	}
	script := wait.Command[2]
	for _, want := range []string{"DATABASE_URL", "REDIS_URL", "NATS_URL", "nc -z"} {
		if !strings.Contains(script, want) {
			t.Errorf("wait script should reference %q; script:\n%s", want, script)
		}
	}

	// 3. It must see the same env (so $DATABASE_URL resolves) — both the
	//    inline EnvVars and the EnvFrom secret(s).
	if len(wait.EnvFrom) == 0 {
		t.Error("wait-for-addons initContainer should inherit envFrom (addon conn secrets)")
	}
	sawEnvVar := false
	for _, e := range wait.Env {
		if e.Name == "ENVIRONMENT" {
			sawEnvVar = true
		}
	}
	if !sawEnvVar {
		t.Error("wait-for-addons initContainer should inherit the env's inline envVars")
	}

	// 4. The migration container itself must still be present and unchanged
	//    in its one-shot semantics.
	if len(pod.Containers) != 1 || pod.Containers[0].Name != "release" {
		t.Fatalf("expected a single 'release' container, got %v", pod.Containers)
	}
	// backoffLimit MUST remain 0 — the readiness wait handles transient
	// not-ready; a genuine migration failure must not be retried.
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Errorf("release Job backoffLimit must stay 0 (never retry a failed migration), got %v", job.Spec.BackoffLimit)
	}
}

// TestJobName_DistinctForSyntheticRefs pins the P1 fix: synthetic refs put
// their uniqueness nonce at the END of the tag, so two deploys of the same
// long-branch env produce DIFFERENT tags. The Job name MUST differ, or Run()'s
// already-succeeded fast-path skips new migrations.
func TestJobName_DistinctForSyntheticRefs(t *testing.T) {
	t.Parallel()
	env := "acme-web-production"
	// Same branch slug, different trailing nonce (the synthetic-ref shape).
	a := JobName(env, "registry/acme/web", "deploy-kuso-lx8f92a3")
	b := JobName(env, "registry/acme/web", "deploy-kuso-lx8f92b7")
	if a == b {
		t.Fatalf("distinct tags produced same Job name: %q", a)
	}
	for _, n := range []string{a, b} {
		if len(n) > 63 {
			t.Errorf("Job name exceeds 63 chars: %q (%d)", n, len(n))
		}
	}
	// Same tag → same name (idempotency preserved).
	if JobName(env, "registry/acme/web", "deploy-kuso-lx8f92a3") != a {
		t.Error("same tag should yield same Job name")
	}
	// Very long env + tag still stays under 63 and keeps the uniqueness hash.
	long := JobName("very-long-environment-name-that-eats-budget-xyz", "registry/acme/web", "another-long-tag-value-9z")
	if len(long) > 63 {
		t.Errorf("long name not truncated: %q (%d)", long, len(long))
	}
}

// ISO-3: a stamped env's release Job pod carries the env's scope and addon
// subscriptions, so env isolation treats it as that env (a preview's hook
// can't reach production); an unstamped env's Job stays legacy-unlabelled.
func TestBuildJob_EnvIsolationLabels(t *testing.T) {
	t.Parallel()
	r := New(nil)
	env := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
		Project: "alpha", Service: "alpha-api", EnvScope: "preview-pr-7",
		EnvFromSecrets: []string{"alpha-db-pr-7-conn"},
		EnvVars: []kube.KusoEnvVar{{Name: "CACHE", ValueFrom: map[string]any{
			"secretKeyRef": map[string]any{"name": "alpha-cache-pr-7-conn", "key": "REDIS_URL"},
		}}},
		Release: &kube.KusoReleaseSpec{Command: []string{"migrate"}},
	}}
	img := &kube.KusoImage{Repository: "registry/alpha/api", Tag: "abc"}
	labels := r.buildJob(env, img, "j", 60).Spec.Template.Labels
	for k, v := range map[string]string{
		kube.LabelEnv: "preview-pr-7",
		kube.SubscriberLabelKey("alpha-db-pr-7-conn"):    "true",
		kube.SubscriberLabelKey("alpha-cache-pr-7-conn"): "true",
		"kuso.sislelabs.com/role":                        "release",
	} {
		if labels[k] != v {
			t.Errorf("pod label %s = %q, want %q (all: %v)", k, labels[k], v, labels)
		}
	}
	env.Spec.EnvScope = ""
	if got := r.buildJob(env, img, "j", 60).Spec.Template.Labels[kube.LabelEnv]; got != "" {
		t.Errorf("unstamped env's Job got env label %q", got)
	}
}

func TestJobName_RepushedTagIsAnotherHook(t *testing.T) {
	t.Parallel()
	plain := &kube.KusoImage{Repository: "r", Tag: "latest"}
	if jobNameFor("e", plain) != JobName("e", "r", "latest") {
		t.Error("an unpinned image must keep its Job name")
	}
	a := &kube.KusoImage{Repository: "r", Tag: "latest", Digest: "sha256:aa", DigestRef: "r:latest"}
	b := &kube.KusoImage{Repository: "r", Tag: "latest", Digest: "sha256:bb", DigestRef: "r:latest"}
	if jobNameFor("e", a) == jobNameFor("e", b) || jobNameFor("e", a) == jobNameFor("e", plain) {
		t.Error("a tag pushed again reuses the earlier hook")
	}
}
