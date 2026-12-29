package kube

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// seedObj pairs an unstructured CR with the GVR the fake tracker should
// index it under. We seed via tracker.Create rather than the constructor's
// objs varargs because Add() routes through meta.UnsafeGuessKindToResource,
// which mispluralizes Kuso → "kusos" instead of "kusoes".
type seedObj struct {
	gvr schema.GroupVersionResource
	obj *unstructured.Unstructured
}

// fakeClient builds a *Client backed by dynamic/fake and seeds it with the
// given objects under their explicit GVRs.
func fakeClient(t *testing.T, seeds ...seedObj) *Client {
	t.Helper()
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		GVRKuso:         "KusoList",
		GVRProjects:     "KusoProjectList",
		GVRServices:     "KusoServiceList",
		GVREnvironments: "KusoEnvironmentList",
		GVRAddons:       "KusoAddonList",
		GVRBuilds:       "KusoBuildList",
		GVRCrons:        "KusoCronList",
		// Must cover every GVR NewCache informs on — the fake dynamic
		// client panics on a LIST for an unregistered resource. Keep in
		// sync with the gvrs slice in cache.go.
		GVRRuns: "KusoRunList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds)
	for _, s := range seeds {
		if err := dyn.Tracker().Create(s.gvr, s.obj, s.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s/%s: %v", s.gvr.Resource, s.obj.GetName(), err)
		}
	}
	return &Client{Dynamic: dyn}
}

// seed builds a seedObj from a GVR + a typed-spec map, with kind derived
// by stripping the trailing "s" or "es" — but explicit kind is required
// because Kuso/kusoes is not a standard plural pair. We pass kind in.
func seed(gvr schema.GroupVersionResource, kind, namespace, name string, spec map[string]any) seedObj {
	return seedObj{gvr: gvr, obj: crd(gvr, kind, namespace, name, spec)}
}

// crd builds an *unstructured.Unstructured CR for seeding the fake client.
// Using unstructured directly (instead of typed structs) keeps the test
// code agnostic of how runtime.DefaultUnstructuredConverter encodes types
// — exactly the same path the real API server returns.
func crd(gvr schema.GroupVersionResource, kind, namespace, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   gvr.Group,
		Version: gvr.Version,
		Kind:    kind,
	})
	u.SetNamespace(namespace)
	u.SetName(name)
	if spec != nil {
		_ = unstructured.SetNestedField(u.Object, spec, "spec")
	}
	return u
}

func TestListKusoEnvironments_DecodesTypedFields(t *testing.T) {
	t.Parallel()
	want := map[string]any{
		"project":          "alpha",
		"service":          "web",
		"kind":             "preview",
		"branch":           "feat/x",
		"host":             "alpha-pr-7.example.com",
		"replicaCount":     int64(2),
		"tlsEnabled":       true,
		"clusterIssuer":    "letsencrypt-prod",
		"ingressClassName": "traefik",
		"secretsRev":       "rev-1",
		"envFromSecrets":   []any{"shared", "scoped-web"},
		"image": map[string]any{
			"repository": "registry.local/alpha-web",
			"tag":        "abc123def456",
			"pullPolicy": "IfNotPresent",
		},
		"pullRequest": map[string]any{
			"number":  int64(7),
			"headRef": "feat/x",
		},
		"autoscaling": map[string]any{
			"enabled":                        true,
			"minReplicas":                    int64(2),
			"maxReplicas":                    int64(5),
			"targetCPUUtilizationPercentage": int64(70),
		},
	}
	c := fakeClient(t, seed(GVREnvironments, "KusoEnvironment", "kuso", "alpha-web-pr7", want))

	got, err := c.ListKusoEnvironments(context.Background(), "kuso")
	if err != nil {
		t.Fatalf("ListKusoEnvironments: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 env, got %d", len(got))
	}
	env := got[0]

	if env.Name != "alpha-web-pr7" {
		t.Errorf("Name: got %q, want alpha-web-pr7", env.Name)
	}
	if env.Spec.Project != "alpha" || env.Spec.Service != "web" {
		t.Errorf("project/service: got %q/%q", env.Spec.Project, env.Spec.Service)
	}
	if env.Spec.Kind != "preview" || env.Spec.Branch != "feat/x" {
		t.Errorf("kind/branch: got %q/%q", env.Spec.Kind, env.Spec.Branch)
	}
	if env.Spec.SecretsRev != "rev-1" {
		t.Errorf("secretsRev: got %q, want rev-1", env.Spec.SecretsRev)
	}
	if env.Spec.ReplicaCountValue() != 2 {
		t.Errorf("replicaCount: got %d, want 2", env.Spec.ReplicaCountValue())
	}
	if env.Spec.Image == nil || env.Spec.Image.Tag != "abc123def456" {
		t.Errorf("image.tag: %+v", env.Spec.Image)
	}
	if env.Spec.PullRequest == nil || env.Spec.PullRequest.Number != 7 {
		t.Errorf("pullRequest.number: %+v", env.Spec.PullRequest)
	}
	if env.Spec.Autoscaling == nil || !env.Spec.Autoscaling.Enabled || env.Spec.Autoscaling.MaxReplicas != 5 {
		t.Errorf("autoscaling: %+v", env.Spec.Autoscaling)
	}
	if got, want := env.Spec.EnvFromSecrets, []string{"shared", "scoped-web"}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("envFromSecrets: %v", got)
	}
}

// Sanity: verify our GVR constants line up with a fixture object's GVK.
func TestGVRs_MatchKindNamingConvention(t *testing.T) {
	t.Parallel()
	cases := []struct {
		gvr  schema.GroupVersionResource
		kind string
	}{
		{GVRKuso, "Kuso"},
		{GVRProjects, "KusoProject"},
		{GVRServices, "KusoService"},
		{GVREnvironments, "KusoEnvironment"},
		{GVRAddons, "KusoAddon"},
		{GVRBuilds, "KusoBuild"},
	}
	for _, tc := range cases {
		// Seed → list round-trip via the dynamic client. If the GVR/Kind
		// pair is wrong, the fake will silently return zero items, so we
		// assert exactly one comes back.
		c := fakeClient(t, seed(tc.gvr, tc.kind, "kuso", "x", map[string]any{}))
		raw, err := c.Dynamic.Resource(tc.gvr).Namespace("kuso").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Errorf("list %s: %v", tc.gvr.Resource, err)
			continue
		}
		if len(raw.Items) != 1 {
			t.Errorf("%s: got %d items, want 1", tc.gvr.Resource, len(raw.Items))
		}
	}
}

// TestProjectOwnerRefsForChild guards the cross-namespace ownerReference
// fix: a child in a custom execution namespace (kuso-<proj>) must NOT get
// an ownerRef to a KusoProject CR that lives in the home namespace, or
// the GC deletes it seconds after create (OwnerRefInvalidNamespace). The
// ref is only valid — and only stamped — when child ns == project ns.
func TestProjectOwnerRefsForChild(t *testing.T) {
	t.Parallel()
	t.Run("same namespace stamps the ref", func(t *testing.T) {
		refs := ProjectOwnerRefsForChild("orchid", "uid-123", "kuso", "kuso")
		if len(refs) != 1 {
			t.Fatalf("expected 1 owner ref for same-ns child, got %d", len(refs))
		}
		r := refs[0]
		if r.Kind != "KusoProject" || r.Name != "orchid" || string(r.UID) != "uid-123" {
			t.Errorf("unexpected ref: %+v", r)
		}
		// Must not block project deletion or claim controller — helm-
		// operator reconciles, and a blocking ref deadlocks terminating.
		if r.BlockOwnerDeletion == nil || *r.BlockOwnerDeletion {
			t.Errorf("BlockOwnerDeletion must be explicit false, got %v", r.BlockOwnerDeletion)
		}
		if r.Controller == nil || *r.Controller {
			t.Errorf("Controller must be explicit false, got %v", r.Controller)
		}
	})

	t.Run("cross namespace skips the ref", func(t *testing.T) {
		// child in kuso-orchid, project CR in home kuso — the bug case.
		refs := ProjectOwnerRefsForChild("orchid", "uid-123", "kuso-orchid", "kuso")
		if len(refs) != 0 {
			t.Fatalf("cross-ns child must get NO owner ref (would be GC-churned), got %d", len(refs))
		}
	})

	t.Run("empty uid skips the ref", func(t *testing.T) {
		if refs := ProjectOwnerRefsForChild("orchid", "", "kuso", "kuso"); len(refs) != 0 {
			t.Fatalf("empty project UID must yield no ref, got %d", len(refs))
		}
	})
}
