package handlers

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// Download on one cluster, restore on another that has its own key: refused
// without the old key, and the GitHub App Secret is back with it.
func TestClusterState_DownloadAndRestore(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	cluster := func(key string, extra ...runtime.Object) (chi.Router, *fake.Clientset) {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList",
			kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRCrons: "KusoCronList",
		})
		cs := fake.NewSimpleClientset(append(extra, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: kube.ControlPlaneBackupKeySecret, Namespace: "kuso"}, Data: map[string][]byte{"key": []byte(key)},
		})...)
		h := NewBackupHandler(nil, &kube.Client{Dynamic: dyn, Clientset: cs}, "kuso", slog.New(slog.DiscardHandler))
		h.Audit = &audit.Service{DB: d, Enabled: true}
		r := chi.NewRouter()
		h.Mount(r)
		return r, cs
	}
	admin := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	do := func(r chi.Router, claims *auth.Claims, method, path, key string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if key != "" {
			req.Header.Set("X-Kuso-Backup-Key", key)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithClaimsForTest(ctx, claims)))
		return rec
	}
	old, _ := cluster("old-key", &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-github-app", Namespace: "kuso"}, Data: map[string][]byte{"pem": []byte("PRIVATE")}})
	if rec := do(old, &auth.Claims{UserID: "x"}, http.MethodGet, "/api/admin/backup/state", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin download: %d", rec.Code)
	}
	rec := do(old, admin, http.MethodGet, "/api/admin/backup/state", "", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Fatalf("download: %d", rec.Code)
	}
	archive := rec.Body.Bytes()

	fresh, cs := cluster("new-key")
	const path = "/api/admin/restore/state"
	if rec := do(fresh, &auth.Claims{UserID: "x"}, http.MethodPost, path, "old-key", archive); rec.Code != http.StatusForbidden {
		t.Errorf("non-admin restore: %d", rec.Code)
	}
	if rec := do(fresh, admin, http.MethodPost, path, "", archive); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("this cluster's key: %d %s", rec.Code, rec.Body)
	}
	if rec := do(fresh, admin, http.MethodPost, path, "", []byte("not an archive")); rec.Code != http.StatusBadRequest {
		t.Errorf("garbage: %d", rec.Code)
	}
	if rec := do(fresh, admin, http.MethodPost, path+"?dryRun=true", "old-key", archive); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kuso-github-app") {
		t.Errorf("dry run: %d %s", rec.Code, rec.Body)
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(ctx, "kuso-github-app", metav1.GetOptions{}); err == nil {
		t.Error("the dry run wrote")
	}
	if rec := do(fresh, admin, http.MethodPost, path, "old-key", archive); rec.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	s, err := cs.CoreV1().Secrets("kuso").Get(ctx, "kuso-github-app", metav1.GetOptions{})
	if err != nil || string(s.Data["pem"]) != "PRIVATE" {
		t.Errorf("restored secret: %v %v", s, err)
	}
	k, _ := cs.CoreV1().Secrets("kuso").Get(ctx, kube.ControlPlaneBackupKeySecret, metav1.GetOptions{})
	if string(k.Data["key"]) != "new-key" {
		t.Error("the new cluster's own key was replaced")
	}
}
