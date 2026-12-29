package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// Bringing back kept data takes a project admin and the typed name; data
// kuso can't tie to this project takes an instance admin.
func TestReattachAddon_Authorization(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "pa", "p1", db.ProjectRoleAdmin)

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRServices: "KusoServiceList", addons.GVRCNPGCluster: "ClusterList",
	})
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "kuso", UID: "u1"}})
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRProjects.GroupVersion().WithKind("KusoProject"))
	if err := dyn.Tracker().Create(kube.GVRProjects, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	kept := func(name, record string) []runtime.Object {
		l := map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": name, kube.LabelProject: "p1", "kuso.sislelabs.com/addon-kind": "postgres"}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-conn", Namespace: "kuso", Labels: l}}
		if record != "" {
			sec.Annotations = map[string]string{"kuso.sislelabs.com/retained-spec": record}
		}
		return []runtime.Object{sec, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-" + name + "-0", Namespace: "kuso", Labels: l}}}
	}
	cs := fake.NewSimpleClientset(append(kept("p1-a", `{"spec":{"project":"p1","kind":"postgres","version":"16"},"projectUID":"u1"}`),
		kept("p1-b", `{"spec":{"project":"p1","kind":"postgres","version":"16"},"projectUID":"older"}`)...)...)
	h := &AddonsHandler{Svc: addons.New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso"), DB: d, Logger: slog.New(slog.DiscardHandler)}
	r := chi.NewRouter()
	h.Mount(r)
	post := func(claims *auth.Claims, addon, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/projects/p1/addons/"+addon+"/reattach", strings.NewReader(body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithClaimsForTest(context.Background(), claims)))
		return rec.Code
	}
	pa := &auth.Claims{UserID: "pa"}
	root := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	for _, tc := range []struct {
		name   string
		claims *auth.Claims
		addon  string
		body   string
		want   int
	}{
		{"editor", &auth.Claims{UserID: "ed"}, "a", `{"confirm":"a"}`, http.StatusForbidden},
		{"unconfirmed", pa, "a", `{"confirm":"b"}`, http.StatusBadRequest},
		{"nothing kept", pa, "zzz", `{"confirm":"zzz"}`, http.StatusNotFound},
		{"an older project's data", pa, "b", `{"confirm":"b"}`, http.StatusForbidden},
		{"project admin", pa, "a", `{"confirm":"a"}`, http.StatusCreated},
		{"instance admin", root, "b", `{"confirm":"b"}`, http.StatusCreated},
		{"already back", pa, "a", `{"confirm":"a"}`, http.StatusConflict},
	} {
		if got := post(tc.claims, tc.addon, tc.body); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}
