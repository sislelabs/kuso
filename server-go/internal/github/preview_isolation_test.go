package github

import (
	"context"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// stubPreviewDB returns a fixed source-conn -> clone-conn map, the shape
// previewdb.Cloner.EnsurePRAddons hands the dispatcher.
type stubPreviewDB struct{ pairs map[string]string }

func (s stubPreviewDB) EnsurePRAddons(context.Context, string, int, string) ([]string, map[string]string, error) {
	var conns []string
	for _, c := range s.pairs {
		conns = append(conns, c)
	}
	return conns, s.pairs, nil
}

func (s stubPreviewDB) EnsureBranchAddons(ctx context.Context, project, _ string, seedFrom string) ([]string, map[string]string, error) {
	return s.EnsurePRAddons(ctx, project, 0, seedFrom)
}

func (stubPreviewDB) DeletePRAddons(context.Context, string, int, func(context.Context) bool) error {
	return nil
}

const prOpened7 = `{
	"action": "opened",
	"number": 7,
	"pull_request": {
		"author_association": "OWNER",
		"head": {"ref": "feat/x", "sha": "abcdef0123456789abcdef0123456789abcdef01"},
		"base": {"ref": "main"},
		"state": "open"
	},
	"repository": {"full_name": "example/alpha"}
}`

// e2eShapedService is the api service from the e2e run: subscribed to both
// addons and to one shared key (per-key opt-in, not mount-all).
func e2eShapedService(sharedEnvKeys []string) seed {
	return typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api"},
		},
		Spec: kube.KusoServiceSpec{
			Project:          "alpha",
			Port:             3000,
			SubscribedAddons: []string{"cache", "db"},
			SharedEnvKeys:    sharedEnvKeys,
		},
	})
}

// e2eShapedBaseEnv is the preview's staging base as a shared-addon staging
// env renders it: both source conns, the per-service secret, and
// SHARED_TOKEN as a per-key secretKeyRef instead of a blanket shared mount.
func e2eShapedBaseEnv() seed {
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api-staging", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api", kube.LabelEnv: "staging"},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-api", Kind: "custom",
			EnvFromSecrets: []string{"alpha-cache-conn", "alpha-db-conn", "alpha-api-secrets"},
			EnvVars: []kube.KusoEnvVar{{
				Name:      "SHARED_TOKEN",
				ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "SHARED_TOKEN"}},
			}},
			SharedEnvKeys:    []string{"SHARED_TOKEN"},
			SubscribedAddons: []string{"cache", "db"},
		},
	})
}

func e2eShapedDispatcher(t *testing.T, sharedEnvKeys []string, extra ...seed) *Dispatcher {
	t.Helper()
	seeds := append([]seed{
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5),
		e2eShapedService(sharedEnvKeys),
		e2eShapedBaseEnv(),
	}, extra...)
	d := newDispatcher(t, seeds...)
	d.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"alpha-cache-conn", "alpha-db-conn"}, nil
	}
	d.PreviewDB = stubPreviewDB{pairs: map[string]string{
		"alpha-db-conn":    "alpha-db-pr-7-conn",
		"alpha-cache-conn": "alpha-cache-pr-7-conn",
	}}
	return d
}

func dispatchPR7(t *testing.T, d *Dispatcher) *kube.KusoEnvironment {
	t.Helper()
	if err := d.Dispatch(context.Background(), "pull_request", []byte(prOpened7)); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	env, err := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-api-pr-7")
	if err != nil {
		t.Fatalf("preview env: %v", err)
	}
	return env
}

func assertNoSourceConns(t *testing.T, envFrom []string) {
	t.Helper()
	for _, src := range []string{"alpha-db-conn", "alpha-cache-conn"} {
		if slices.Contains(envFrom, src) {
			t.Errorf("preview mounts source conn %s next to its clone: %v — any key only in the source (POOLER_*, DIRECT_URL) leaks production credentials", src, envFrom)
		}
	}
	for _, clone := range []string{"alpha-db-pr-7-conn", "alpha-cache-pr-7-conn"} {
		if !slices.Contains(envFrom, clone) {
			t.Errorf("preview missing clone conn %s: %v", clone, envFrom)
		}
	}
}

// F8a: the base env's envFromSecrets carries the SOURCE conns. The clone
// swap only ran over the project addon list, so the base copy survived and
// the preview mounted prod + clone, winning only by envFrom order.
func TestDispatch_PROpened_ReplacesSourceConnWithClone(t *testing.T) {
	t.Parallel()
	env := dispatchPR7(t, e2eShapedDispatcher(t, []string{"SHARED_TOKEN"}))
	assertNoSourceConns(t, env.Spec.EnvFromSecrets)
	// The base's Secret can hold a DATABASE_URL of its own; the clone wins.
	from := env.Spec.EnvFromSecrets
	if last := from[len(from)-2:]; !slices.Contains(last, "alpha-db-pr-7-conn") || !slices.Contains(last, "alpha-cache-pr-7-conn") {
		t.Errorf("mounts are %v, want the preview's own addons last", from)
	}
}

// F8a, resync: an env created before the fix keeps its envFromSecrets across
// PR pushes (to preserve reviewer-set per-env secrets), so the stale source
// conn must be scrubbed on update too, or existing previews never heal.
func TestDispatch_PRSynced_ScrubsSourceConnFromExistingPreview(t *testing.T) {
	t.Parallel()
	stale := typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api-pr-7", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api", kube.LabelEnv: "preview-pr-7"},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-api", Kind: "preview",
			PullRequest: &kube.KusoPullRequest{Number: 7},
			EnvFromSecrets: []string{
				"alpha-cache-conn", "alpha-db-conn", "alpha-api-pr-7-secrets",
				"alpha-db-pr-7-conn", "alpha-shared", "kuso-instance-shared",
			},
		},
	})
	env := dispatchPR7(t, e2eShapedDispatcher(t, []string{"SHARED_TOKEN"}, stale))
	assertNoSourceConns(t, env.Spec.EnvFromSecrets)
	if !slices.Contains(env.Spec.EnvFromSecrets, "alpha-api-pr-7-secrets") {
		t.Errorf("resync dropped the preview's own per-env secret: %v", env.Spec.EnvFromSecrets)
	}
	for _, shared := range kube.SharedSecretNames("alpha") {
		if slices.Contains(env.Spec.EnvFromSecrets, shared) {
			t.Errorf("resync kept blanket shared mount %s despite sharedEnvKeys: %v", shared, env.Spec.EnvFromSecrets)
		}
	}
}

// ISO-2: a preview inherits no shared-secret key, neither as a blanket
// mount nor as the base env's per-key secretKeyRef, unless the service opts
// it in through previews.previewEnvVars.
func TestDispatch_PROpened_DropsInheritedSharedKeys(t *testing.T) {
	t.Parallel()
	env := dispatchPR7(t, e2eShapedDispatcher(t, []string{"SHARED_TOKEN"}))
	for _, shared := range kube.SharedSecretNames("alpha") {
		if slices.Contains(env.Spec.EnvFromSecrets, shared) {
			t.Errorf("preview blanket-mounts %s: %v", shared, env.Spec.EnvFromSecrets)
		}
	}
	for _, v := range env.Spec.EnvVars {
		if v.Name == "SHARED_TOKEN" {
			t.Errorf("preview inherited the shared SHARED_TOKEN ref: %+v", v)
		}
	}

	optIn := e2eShapedService([]string{"SHARED_TOKEN"})
	ref := map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "SHARED_TOKEN"}}
	_ = unstructured.SetNestedSlice(optIn.obj.Object, []any{map[string]any{"name": "SHARED_TOKEN", "valueFrom": ref}}, "spec", "previews", "previewEnvVars")
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), optIn, e2eShapedBaseEnv())
	env = dispatchPR7(t, d)
	if !slices.ContainsFunc(env.Spec.EnvVars, func(v kube.KusoEnvVar) bool { return v.Name == "SHARED_TOKEN" && v.ValueFrom != nil }) {
		t.Errorf("previewEnvVars opt-in for SHARED_TOKEN was dropped: %+v", env.Spec.EnvVars)
	}
}

// ISO-2 legacy: nil sharedEnvKeys used to mount both shared Secrets whole,
// handing a preview kuso-instance-shared (the instance-PG admin DSN).
func TestDispatch_PROpened_NilSharedEnvKeysNoBlanketMount(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5),
		seedSvc("alpha", "api"),
	)
	env := dispatchPR7(t, d)
	for _, shared := range kube.SharedSecretNames("alpha") {
		if slices.Contains(env.Spec.EnvFromSecrets, shared) {
			t.Errorf("legacy preview blanket-mounts %s: %v", shared, env.Spec.EnvFromSecrets)
		}
	}
}

// F9: env-group clone services (label env=<group>) are a separate copy of
// the app for a named env. A PR must preview only the production service;
// previewing the clone too spawned api-qa-pr-N mounting the qa DB + prod cache.
func TestDispatch_PROpened_SkipsEnvGroupCloneServices(t *testing.T) {
	t.Parallel()
	clone := typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api-qa", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api-qa", kube.LabelEnv: "qa"},
			Annotations: map[string]string{
				"kuso.sislelabs.com/env-group-source-service": "alpha-api",
			},
		},
		Spec: kube.KusoServiceSpec{Project: "alpha", Port: 3000},
	})
	prodLabelled := typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-web", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"},
		},
		Spec: kube.KusoServiceSpec{Project: "alpha", Port: 3000},
	})
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5),
		seedSvc("alpha", "api"),
		clone,
		prodLabelled,
	)
	dispatchPR7(t, d)
	if _, err := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-api-qa-pr-7"); !apierrors.IsNotFound(err) {
		t.Errorf("env-group clone service got a PR preview (err=%v)", err)
	}
	if _, err := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-pr-7"); err != nil {
		t.Errorf("service explicitly labelled env=production lost its preview: %v", err)
	}
}

// A PR's clones are made per project, so a service that unsubscribed from
// db while the PR was open still finds alpha-db-pr-7-conn on its preview.
// A clone is no project addon conn, so the subscription filter alone lets
// it through; the preview must still lose its copy of production data.
func TestDispatch_PRSynced_DropsCloneOfUnsubscribedAddon(t *testing.T) {
	t.Parallel()
	svc := typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api"},
		},
		Spec: kube.KusoServiceSpec{Project: "alpha", Port: 3000, SubscribedAddons: []string{"cache"}},
	})
	stale := typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-api-pr-7", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api", kube.LabelEnv: "preview-pr-7"},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-api", Kind: "preview",
			PullRequest:    &kube.KusoPullRequest{Number: 7},
			EnvFromSecrets: []string{"alpha-cache-pr-7-conn", "alpha-db-pr-7-conn", "alpha-api-pr-7-secrets"},
		},
	})
	base := e2eShapedBaseEnv()
	_ = unstructured.SetNestedStringSlice(base.obj.Object, []string{"cache"}, "spec", "subscribedAddons")
	_ = unstructured.SetNestedStringSlice(base.obj.Object, []string{"alpha-cache-conn", "alpha-api-secrets"}, "spec", "envFromSecrets")
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), svc, base, stale)
	d.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"alpha-cache-conn", "alpha-db-conn"}, nil
	}
	d.PreviewDB = stubPreviewDB{pairs: map[string]string{
		"alpha-db-conn":    "alpha-db-pr-7-conn",
		"alpha-cache-conn": "alpha-cache-pr-7-conn",
	}}
	got := dispatchPR7(t, d).Spec.EnvFromSecrets
	for _, db := range []string{"alpha-db-pr-7-conn", "alpha-db-conn"} {
		if slices.Contains(got, db) {
			t.Errorf("preview of a service unsubscribed from db mounts %s: %v", db, got)
		}
	}
	if !slices.Contains(got, "alpha-cache-pr-7-conn") {
		t.Errorf("preview lost its subscribed cache clone: %v", got)
	}
}
