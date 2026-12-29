package handlers

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

func TestOrphansDelete_ProjectNamespace(t *testing.T) {
	t.Parallel()
	newHandler := func(objs ...runtime.Object) *OrphansHandler {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList", kube.GVRServices: "KusoServiceList",
			kube.GVREnvironments: "KusoEnvironmentList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
			kube.GVRBuilds: "KusoBuildList",
		})
		return &OrphansHandler{
			Kube:      &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(objs...)},
			Namespace: "kuso",
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
	}
	gone := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kuso-gone",
		Annotations: map[string]string{kube.NamespaceCreatedByKusoAnnotation: "true"}}}
	admin := &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}
	del := func(h *OrphansHandler, query string) int {
		r := httptest.NewRequest(http.MethodDelete, "/api/admin/orphans?"+query, nil)
		r = r.WithContext(auth.WithClaimsForTest(r.Context(), admin))
		rr := httptest.NewRecorder()
		h.Delete(rr, r)
		return rr.Code
	}

	h := newHandler(gone)
	if code := del(h, "kind=orphan_project_namespace&namespace=kuso-gone&name=other"); code != http.StatusBadRequest {
		t.Errorf("name differs from namespace: %d, want 400", code)
	}
	if code := del(h, "kind=orphan_project_namespace&namespace=kuso&name=kuso"); code != http.StatusConflict {
		t.Errorf("home namespace: %d, want 409", code)
	}
	if code := del(h, "kind=orphan_project_namespace&namespace=kuso-gone&name=kuso-gone"); code != http.StatusNoContent {
		t.Fatalf("leftover namespace: %d, want 204", code)
	}
	if _, err := h.Kube.Clientset.CoreV1().Namespaces().Get(t.Context(), "kuso-gone", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("namespace still there: %v", err)
	}
}
