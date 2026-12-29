package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

type auditTrailSvc struct {
	undoRecorder
	imaged string
}

func (f *auditTrailSvc) SetEnvironmentImage(_ context.Context, _, service, env, repo, tag string) error {
	f.imaged = service + "/" + env + "=" + repo + ":" + tag
	return nil
}

func (f *auditTrailSvc) AddService(_ context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error) {
	s := &kube.KusoService{Spec: kube.KusoServiceSpec{Project: project, Runtime: "image"}}
	s.Name = project + "-" + req.Name
	return s, nil
}

func (f *auditTrailSvc) EnrichServiceWithManagedSecretKeys(context.Context, string, string, *kube.KusoService) {
}

// A rollback and a service create must land in the service's own trail
// (the Deployments tab's audit card reads by app), not only as a generic
// route row with no service.
func TestRevertAndCreateAuditTheService(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	aud := audit.New(ctx, d)
	start := time.Now().Add(-time.Hour).UTC()
	for i, r := range []struct{ id, snap string }{
		{"img", `{"patch":{"image":{"repository":"traefik/whoami","tag":"v1.10"}}}`},
		{"vars", `{"op":"service.envSecret","informational":true,"keys":["A"],"undo":"u1"}`},
	} {
		if err := d.InsertRevision(ctx, db.Revision{ID: r.id, Project: "acme", Kind: "service", Name: "web", Summary: "change " + r.id, Snapshot: []byte(r.snap), CreatedAt: start.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &auditTrailSvc{}
	h := &ProjectsHandler{Svc: svc, DB: d, Audit: aud, Logger: slog.Default(), Namespace: "kuso"}
	r := chi.NewRouter()
	r.Post("/api/projects/{project}/revisions/{id}/revert", h.RevertRevision)
	r.Post("/api/projects/{project}/services", h.AddService)
	do := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "a", Permissions: []string{string(auth.PermSettingsAdmin)}}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code >= 300 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	do("/api/projects/acme/revisions/img/revert?env=production", "")
	if svc.imaged != "web/production=traefik/whoami:v1.10" {
		t.Fatalf("image not rolled back: %q", svc.imaged)
	}
	do("/api/projects/acme/revisions/vars/revert?mode=undo", "")
	do("/api/projects/acme/services?skipImageCheck=true", `{"name":"api","runtime":"image","image":{"repository":"traefik/whoami","tag":"v1.10"}}`)

	rows, _, _, err := aud.GetForApp(ctx, "acme", "*", "web", time.Time{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]audit.Entry{}
	for _, e := range rows {
		got[e.Action] = e
	}
	if e, ok := got["revision.revert"]; !ok || e.Phase != "production" || !strings.Contains(e.Message, "change img") {
		t.Errorf("rollback not in web's trail: %+v", rows)
	}
	if _, ok := got["revision.undo"]; !ok {
		t.Errorf("undo not in web's trail: %+v", rows)
	}
	created, _, _, err := aud.GetForApp(ctx, "acme", "*", "api", time.Time{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].Action != "service.create" {
		t.Errorf("service create not in api's trail: %+v", created)
	}
}
