package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

type undoRecorder struct {
	ProjectsAPI
	planned [][]string
	replay  string
	applied int
	legacy  int
}

func (u *undoRecorder) Get(context.Context, string) (*kube.KusoProject, error) {
	return &kube.KusoProject{}, nil
}

func (u *undoRecorder) PlanVarUndo(_ context.Context, _, service, env string, revs []projects.VarRevision) (*projects.VarUndo, error) {
	ids := []string{service + "@" + env}
	for _, r := range revs {
		if _, _, id, _ := projects.RevisionUndoRef(r.Snapshot); id == "" {
			return nil, fmt.Errorf("%w: not stored", projects.ErrNotRevertable)
		}
		ids = append(ids, r.ID)
	}
	u.planned = append(u.planned, ids)
	return &projects.VarUndo{}, nil
}

func (u *undoRecorder) VarUndoChanges(context.Context, *projects.VarUndo) ([]projects.VarUndoChange, error) {
	return []projects.VarUndoChange{{Name: "B", Action: "remove"}}, nil
}

func (u *undoRecorder) ApplyVarUndo(context.Context, *projects.VarUndo) error {
	u.applied++
	return nil
}

func (u *undoRecorder) RevisionExecFields(context.Context, string, string, string, string, []byte) ([]string, error) {
	return nil, nil
}

func (u *undoRecorder) RevertServiceSnapshot(_ context.Context, _, _ string, snap []byte) error {
	u.replay = string(snap)
	u.legacy++
	return nil
}

func TestRevertRevisionUndoMode(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour).UTC()
	for i, r := range []struct{ id, snap string }{
		{"legacy", `{"op":"service.envVars","envVars":[]}`},
		{"good", `{"op":"service.envSecret","informational":true,"keys":["A"],"undo":"u1"}`},
		{"port", `{"patch":{"port":8080}}`},
		{"port2", `{"patch":{"port":9000},"before":{"port":8080}}`},
		{"set-a", `{"op":"service.envVars","envVars":[],"undo":"u2"}`},
		{"set-b", `{"op":"service.envSecret","informational":true,"keys":["B"],"undo":"u2"}`},
	} {
		if err := d.InsertRevision(ctx, db.Revision{ID: r.id, Project: "acme", Kind: "service", Name: "web", Summary: r.id, Snapshot: []byte(r.snap), CreatedAt: start.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(id, query string) (int, *undoRecorder) {
		rec := &undoRecorder{}
		h := &ProjectsHandler{Svc: rec, DB: d}
		r := chi.NewRouter()
		r.Post("/p/{project}/revisions/{id}/revert", h.RevertRevision)
		req := httptest.NewRequest(http.MethodPost, "/p/acme/revisions/"+id+"/revert"+query, nil)
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "a", Permissions: []string{string(auth.PermSettingsAdmin)}}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, rec
	}

	code, rec := call("set-a", "?mode=undo")
	if code != http.StatusOK || rec.applied != 1 || fmt.Sprint(rec.planned) != "[[web@ set-b set-a]]" {
		t.Errorf("undo set-a: %d %+v", code, rec)
	}
	if code, rec = call("set-a", "?mode=undo&dryRun=true"); code != http.StatusOK || rec.applied != 0 || len(rec.planned) != 1 {
		t.Errorf("a dry run must plan and change nothing: %d %+v", code, rec)
	}
	// A plain revert to a variable revision takes back what came after it,
	// secrets included, instead of replaying a list with masked values.
	code, rec = call("good", "")
	if code != http.StatusOK || rec.applied != 1 || rec.legacy != 0 || fmt.Sprint(rec.planned[0]) != "[web@ set-b set-a]" {
		t.Errorf("revert to good: %d %+v", code, rec)
	}
	if code, rec = call("legacy", "?mode=undo"); code != http.StatusUnprocessableEntity || rec.applied != 0 {
		t.Errorf("undo of a row without history: %d %+v", code, rec)
	}
	if code, rec = call("port", "?mode=undo"); code != http.StatusUnprocessableEntity || rec.applied != 0 {
		t.Errorf("undo of a settings change: %d %+v", code, rec)
	}
	if code, rec = call("port2", "?mode=undo"); code != http.StatusOK || rec.applied != 0 || rec.replay != `{"patch":{"port": 8080}}` {
		t.Errorf("undo of a settings change with its earlier value: %d %+v", code, rec)
	}
	if code, rec = call("port2", "?mode=undo&dryRun=true"); code != http.StatusOK || rec.replay != "" {
		t.Errorf("a dry run of a settings undo must change nothing: %d %+v", code, rec)
	}
	if code, rec = call("good", "?dryRun=true&mode=revert"); rec.legacy != 0 || (rec.applied != 0 && code == http.StatusOK) {
		t.Errorf("a dry run of a plain revert must change nothing: %d %+v", code, rec)
	}
	// The newest set has nothing after it, so a plain revert replays it as before.
	if code, rec = call("set-a", ""); code != http.StatusOK || rec.applied != 0 || rec.legacy != 1 {
		t.Errorf("revert to the current set: %d %+v", code, rec)
	}
}
