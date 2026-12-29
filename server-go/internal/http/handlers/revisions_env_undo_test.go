package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"kuso/server/internal/db"
)

// A token limited to qa can find its own qa variable change by
// ?env=qa and undo it; production keeps its variables.
func TestEnvLimitedTokenUndoesItsEnvVarChange(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	f.svc.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snap []byte) {
		if err := f.d.InsertRevision(ctx, db.Revision{Project: project, Kind: kind, Name: name, Summary: summary, Snapshot: snap}); err != nil {
			t.Fatal(err)
		}
	}
	qa := []string{"qa"}
	if w := f.do(qa, "PUT", "/services/web/envs/qa/env-vars/AGENTVAR", `{"value":"1"}`); w.Code != http.StatusNoContent {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	has := func(env string) bool {
		for _, v := range f.env(t, env).Spec.EnvVars {
			if v.Name == "AGENTVAR" {
				return true
			}
		}
		return false
	}
	if !has("qa") {
		t.Fatal("qa never got AGENTVAR")
	}

	w := f.do(qa, "GET", "/revisions/service/web?env=qa", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var revs []db.Revision
	if err := json.Unmarshal(w.Body.Bytes(), &revs); err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 || revs[0].Kind != "environment" || revs[0].Name != "web-qa" || !revs[0].Undoable {
		t.Fatalf("qa revisions = %+v, want the one undoable env set", revs)
	}
	if w := f.do(qa, "GET", "/revisions/service/web?env=production", ""); w.Code != http.StatusForbidden {
		t.Errorf("production's list through a qa token: %d, want 403", w.Code)
	}

	if w := f.do(qa, "POST", "/revisions/"+revs[0].ID+"/revert?mode=undo", ""); w.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	if has("qa") {
		t.Error("AGENTVAR is still on qa after the undo")
	}
	prod := f.env(t, "production").Spec.EnvVars
	if len(prod) != 1 || prod[0].Name != "SECRET" || prod[0].Value != "value-of-production" {
		t.Errorf("production vars = %+v, want them untouched", prod)
	}
}
