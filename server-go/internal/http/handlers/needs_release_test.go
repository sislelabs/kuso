package handlers

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
)

// An image deploy whose release hook failed was in no needs list: the
// build-based release-failed item reads build records, which image
// deploys never write.
func TestNeedsReleaseHooks_ImageDeployHeldBack(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
	})
	env := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "production"},
			Annotations: map[string]string{imagerelease.AnnFailedImage: "r/web:v2", imagerelease.AnnFailedAttempts: "2",
				imagerelease.AnnFailedReason: "exit code 3", imagerelease.AnnFailedAt: "2026-12-05T10:00:00Z"}},
		Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: "production",
			Image: &kube.KusoImage{Repository: "r/web", Tag: "v1"}, PendingImage: &kube.KusoImage{Repository: "r/web", Tag: "v2"}},
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(env)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVREnvironments.GroupVersion().WithKind("KusoEnvironment"))
	if err := dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	h := &ProjectsHandler{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	envs, err := h.needsEnvs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	items := needsReleaseHooks(envs)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	it := items[0]
	if it.Severity != needs.High || it.Service != "web" || it.Env != "production" || it.Since == nil ||
		!strings.Contains(it.Cause, "release hook of r/web:v2 failed (exit code 3, attempt 2)") {
		t.Fatalf("item = %+v", it)
	}
	if len(it.Fixes) == 0 || it.Fixes[0].CLI != "kuso deploy image shop web --tag <fixed tag> --wait" {
		t.Fatalf("fixes = %+v", it.Fixes)
	}
}
