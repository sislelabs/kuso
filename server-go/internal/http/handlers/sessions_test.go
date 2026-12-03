package handlers

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"kuso/server/internal/actor"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

func TestPlanUndoCollapsesVariableChanges(t *testing.T) {
	at := func(m int) time.Time { return time.Unix(1700000000, 0).Add(time.Duration(m) * time.Minute) }
	revs := []db.Revision{ // newest first, as ListSessionRevisions returns them
		{ID: "v2", Project: "p", Kind: "service", Name: "web", Summary: "set B", CreatedAt: at(4), Snapshot: []byte(`{"op":"service.envVars","undo":"u2"}`)},
		{ID: "cfg", Project: "p", Kind: "service", Name: "web", Summary: "port", CreatedAt: at(3), Snapshot: []byte(`{"patch":{"port":9000},"before":{"port":8080}}`)},
		{ID: "info", Project: "p", Kind: "service", Name: "web", Summary: "renamed", CreatedAt: at(2), Snapshot: []byte(`{"informational":true}`)},
		{ID: "v1", Project: "p", Kind: "service", Name: "web", Summary: "set A", CreatedAt: at(1), Snapshot: []byte(`{"op":"service.envVars","undo":"u1"}`)},
	}
	steps := planUndo(revs)
	var got []string
	for _, s := range steps {
		got = append(got, s.Revision+"/"+s.Status+"/"+strconv.Itoa(s.Covers))
	}
	if strings.Join(got, " ") != "v1/planned/2 cfg/planned/1 info/refused/1" {
		t.Fatalf("steps = %v", got)
	}
}

func TestNotUndoable(t *testing.T) {
	for action, undoable := range map[string]bool{
		"service.applyChanges": true, "service.setEnv": true, "mcp.tool": true, "addon.sql_query": true,
		"addon.delete": false, "addon.sql_write": false, "build.rollback": false, "secret.generate": false,
		"run.create": false, "service.restart": false, "addon.pitr_restore": false, "environment.overrides.set": false,
	} {
		if (notUndoable(action) == "") != undoable {
			t.Errorf("%s: notUndoable = %q", action, notUndoable(action))
		}
	}
}

// The undo of a session goes through the ordinary revert route newest
// first, collapses its variable changes, leaves a resource someone else
// changed afterwards alone, and lists what it can't take back.
func TestSessionUndo(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project := "sess" + strconv.FormatInt(time.Now().UnixNano(), 36)
	session := "claude-code:" + project
	agentCtx := actor.With(ctx, actor.Info{Kind: actor.KindAgent, Agent: "claude-code", Session: session})
	start := time.Now().Add(-time.Hour).UTC()
	for i, r := range []struct {
		ctx            context.Context
		id, name, snap string
	}{
		{agentCtx, "a-v1", "web", `{"op":"service.envVars","envVars":[],"undo":"u1"}`},
		{agentCtx, "a-cfg", "web", `{"patch":{"port":9000},"before":{"port":8080}}`},
		{agentCtx, "a-v2", "web", `{"op":"service.envVars","envVars":[],"undo":"u2"}`},
		{agentCtx, "a-api", "api", `{"patch":{"port":9000},"before":{"port":8080}}`},
		{ctx, "h-api", "api", `{"patch":{"port":7000},"before":{"port":9000}}`},
	} {
		if err := d.InsertRevision(r.ctx, db.Revision{ID: project + r.id, Project: project, Kind: "service", Name: r.name, Actor: "admin", Summary: r.id, Snapshot: []byte(r.snap), CreatedAt: start.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	au := &audit.Service{DB: d, Enabled: true}
	au.Log(agentCtx, audit.Entry{User: "a", Action: "service.setEnv", Pipeline: project, App: "web", Message: "set A"})
	au.Log(agentCtx, audit.Entry{User: "a", Action: "addon.delete", Pipeline: project, Message: "deleted db"})

	claims := &auth.Claims{UserID: "a", Username: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}}
	inner := 0
	withClaims := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/revert") {
				inner++
			}
			if r.Header.Get(actor.SessionHeader) != "" {
				t.Errorf("an undo step carried the session header")
			}
			next.ServeHTTP(w, r.WithContext(auth.WithClaimsForTest(r.Context(), claims)))
		})
	}
	rec := &undoRecorder{}
	api := chi.NewRouter()
	api.Use(withClaims)
	api.Post("/api/projects/{project}/revisions/{id}/revert", (&ProjectsHandler{Svc: rec, DB: d}).RevertRevision)
	sh := &SessionsHandler{Audit: au, DB: d, Logger: slog.New(slog.DiscardHandler), API: api}
	r := chi.NewRouter()
	r.Use(withClaims)
	sh.Mount(r)

	call := func(method, path string) (int, undoReport) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		var rep undoReport
		if method == http.MethodPost {
			_ = json.Unmarshal(w.Body.Bytes(), &rep)
		} else {
			var v sessionView
			_ = json.Unmarshal(w.Body.Bytes(), &v)
			if v.Undo != nil {
				rep = *v.Undo
			}
		}
		return w.Code, rep
	}
	steps := func(rep undoReport) string {
		var out []string
		for _, s := range rep.Steps {
			out = append(out, strings.TrimPrefix(s.Revision, project)+"/"+s.Status)
		}
		return strings.Join(out, " ")
	}

	code, rep := call(http.MethodGet, "/api/sessions/"+session)
	if code != http.StatusOK || steps(rep) != "a-api/refused a-v1/planned a-cfg/planned" || rec.applied != 0 || rec.replay != "" {
		t.Fatalf("show: %d %s applied=%d replay=%q %+v", code, steps(rep), rec.applied, rec.replay, rep.Steps)
	}
	if inner != 0 {
		t.Fatalf("showing a session sent %d revert requests", inner)
	}
	if !strings.Contains(rep.Steps[0].Reason, "afterwards") || len(rep.NotUndone) != 1 || rep.NotUndone[0].Action != "addon.delete" {
		t.Fatalf("report: %+v", rep)
	}
	code, rep = call(http.MethodPost, "/api/sessions/"+session+"/undo")
	if code != http.StatusOK || steps(rep) != "a-api/refused a-v1/undone a-cfg/undone" || rep.Undone != 3 || rec.applied != 1 || rec.replay != `{"patch":{"port": 8080}}` {
		t.Fatalf("undo: %d %s undone=%d applied=%d replay=%q", code, steps(rep), rep.Undone, rec.applied, rec.replay)
	}
	if code, _ := call(http.MethodGet, "/api/sessions/not%20a%20session"); code != http.StatusBadRequest {
		t.Fatalf("bad id: %d", code)
	}
	claims = &auth.Claims{UserID: "b", Username: "bob"}
	if code, _ := call(http.MethodGet, "/api/sessions/"+session); code != http.StatusNotFound {
		t.Fatalf("another user's session: %d", code)
	}
}

// The router gzips a JSON answer when the caller accepts it; the reason of
// a refused step must still read as text.
func TestSessionUndoStepReasonIsText(t *testing.T) {
	api := chimw.Compress(5, "application/json")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"the variables already are as they were"}`))
	}))
	from := httptest.NewRequest(http.MethodPost, "/api/sessions/claude-code:x/undo", nil)
	from.Header.Set("Accept-Encoding", "gzip")
	code, msg := (&SessionsHandler{API: api}).revert(from, undoStep{Project: "p", Revision: "r"})
	if code != http.StatusUnprocessableEntity || msg != "the variables already are as they were" {
		t.Fatalf("%d %q", code, msg)
	}
}
