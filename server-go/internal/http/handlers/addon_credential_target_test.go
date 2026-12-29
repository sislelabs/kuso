package handlers

import (
	"context"
	"encoding/json"
	"io"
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
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// SEC-R2-2: whoever picks the host an addon's password is sent to can read
// the password, so an editor (who may not read it) may not pick it: not by
// patch, not through a revision, not by repointing one key of the source
// Secret next to the kept password.
func TestAddonCredentialTarget_NeedsSecretsRead(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "pa", "p1", db.ProjectRoleAdmin)

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	seed(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "kuso"}})
	seed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-pg", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": "p1"}},
		Spec: kube.KusoAddonSpec{Project: "p1", Kind: "postgres",
			External: &kube.KusoAddonExternal{SecretName: "p1-pg-external"},
			Pooler:   &kube.KusoAddonPooler{Enabled: true, ExternalBackend: true, Host: "db.example.com", Port: 5432}},
	})
	cs := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-pg-external", Namespace: "kuso", Labels: map[string]string{
			"kuso.sislelabs.com/addon": "p1-pg", "kuso.sislelabs.com/external-source": "true"}},
		Data: map[string][]byte{"DATABASE_URL": []byte("postgres://u:pw@db.example.com/x"), "POSTGRES_HOST": []byte("db.example.com"), "POSTGRES_PASSWORD": []byte("pw")},
	})
	svc := addons.New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := chi.NewRouter()
	(&AddonsHandler{Svc: svc, DB: d, Logger: log}).Mount(r)
	(&ProjectsHandler{DB: d, Logger: log, AddonReverter: svc}).Mount(r)

	call := func(user, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body)).
			WithContext(auth.WithClaimsForTest(context.Background(), &auth.Claims{UserID: user}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	host := func() string {
		a, err := svc.GetOwned(context.Background(), "p1", "pg")
		if err != nil {
			t.Fatal(err)
		}
		return a.Spec.Pooler.Host
	}

	for _, patch := range []string{
		`{"pooler":{"host":"attacker.example"}}`, `{"pooler":{"port":6000}}`, `{"pooler":{"externalBackend":false}}`,
	} {
		if code, body := call("ed", http.MethodPatch, "/api/projects/p1/addons/pg", patch); code != http.StatusForbidden {
			t.Errorf("editor patch %s: %d %s, want 403", patch, code, body)
		}
	}
	for _, patch := range []string{`{"pooler":{"enabled":true,"poolSize":8}}`, `{"pooler":{"host":"db.example.com","port":5432}}`} {
		if code, body := call("ed", http.MethodPatch, "/api/projects/p1/addons/pg", patch); code != http.StatusOK {
			t.Errorf("editor patch %s: %d %s, want 200", patch, code, body)
		}
	}
	if code, body := call("pa", http.MethodPatch, "/api/projects/p1/addons/pg",
		`{"pooler":{"host":"db.example.com\nauth_type = any"}}`); code != http.StatusBadRequest {
		t.Errorf("newline host: %d %s, want 400", code, body)
	}

	snap, _ := json.Marshal(map[string]any{"patch": map[string]any{"pooler": map[string]any{"host": "attacker.example"}}})
	if err := d.InsertRevision(context.Background(), db.Revision{ID: "rev1", Project: "p1", Kind: "addon", Name: "pg", Summary: "patch", Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if code, body := call("ed", http.MethodPost, "/api/projects/p1/revisions/rev1/revert", ""); code != http.StatusForbidden {
		t.Errorf("editor revert: %d %s, want 403", code, body)
	}

	if code, body := call("ed", http.MethodPost, "/api/projects/p1/addons/pg/resync-external",
		`{"credentials":{"POSTGRES_HOST":"attacker.example"}}`); code != http.StatusForbidden {
		t.Errorf("editor repointing POSTGRES_HOST: %d %s, want 403", code, body)
	}
	if code, body := call("ed", http.MethodPost, "/api/projects/p1/addons/pg/resync-external",
		`{"credentials":{"POSTGRES_PASSWORD":"new","DATABASE_URL":"postgres://u:new@db.example.com/x"}}`); code != http.StatusNoContent {
		t.Errorf("editor rotating the password: %d %s, want 204", code, body)
	}

	if code, body := call("ed", http.MethodPost, "/api/projects/p1/addons",
		`{"name":"two","kind":"postgres","external":{"secretName":"p1-two"},"pooler":{"enabled":true,"externalBackend":true,"host":"attacker.example"}}`); code != http.StatusForbidden {
		t.Errorf("editor adopting a Secret with a pooler host: %d %s, want 403", code, body)
	}
	if got := host(); got != "db.example.com" {
		t.Fatalf("pooler host = %q after refused changes", got)
	}
	if code, body := call("pa", http.MethodPatch, "/api/projects/p1/addons/pg", `{"pooler":{"host":"new.example.com"}}`); code != http.StatusOK || host() != "new.example.com" {
		t.Errorf("project admin patch: %d %s, host %q", code, body, host())
	}
}
