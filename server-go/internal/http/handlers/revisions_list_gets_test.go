package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

type countingProjectSvc struct {
	ProjectsAPI
	gets atomic.Int32
}

func (f *countingProjectSvc) Get(context.Context, string) (*kube.KusoProject, error) {
	f.gets.Add(1)
	return &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p1", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))}}, nil
}

// SCL-3: a member's revision list read the project once per revision.
func TestListRevisions_ReadsTheProjectOnce(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "u1", "p1", db.ProjectRoleViewer)
	ctx := context.Background()
	for i := range 20 {
		if err := d.InsertRevision(ctx, db.Revision{ID: fmt.Sprintf("r%d", i), Project: "p1", Kind: "project", Name: "p1", Snapshot: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &countingProjectSvc{}
	h := &ProjectsHandler{DB: d, Svc: svc}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("project", "p1")
	rc.URLParams.Add("kind", "project")
	rc.URLParams.Add("name", "p1")
	r = r.WithContext(context.WithValue(auth.WithClaimsForTest(r.Context(), &auth.Claims{UserID: "u1"}), chi.RouteCtxKey, rc))
	rr := httptest.NewRecorder()
	h.ListRevisions(rr, r)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if n := svc.gets.Load(); n > 1 {
		t.Errorf("%d project reads for one list", n)
	}
}
