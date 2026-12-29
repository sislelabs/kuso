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
	"kuso/server/internal/db/dbtest"
)

func TestPlanUndoCollapsesVariableChanges(t *testing.T) {
	t.Parallel()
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

// Undo leaves what a session created; the plan must name each one with the
// command that deletes it, the project and the addon included.
func TestSessionUndoNamesWhatItCreated(t *testing.T) {
	t.Parallel()
	steps := planUndo([]db.Revision{
		{ID: "c", Project: "p", Kind: "cron", Name: "web-nightly", Summary: "cron create (0 3 * * *)", Snapshot: []byte(`{"informational":true}`)},
		{ID: "s", Project: "p", Kind: "service", Name: "web", Summary: "create", Snapshot: []byte(`{}`)},
	})
	if len(steps) != 2 || !strings.Contains(steps[0].Reason, "kuso cron delete p <service> <name>") ||
		!strings.Contains(steps[0].Reason, "web-nightly is <service>-<name>") || !strings.Contains(steps[1].Reason, "kuso service delete p web") {
		t.Fatalf("steps = %+v", steps)
	}
	// r9e B: with the names `kuso cron list` shows, the hint is the exact command.
	steps = planUndo([]db.Revision{
		{ID: "c", Project: "p", Kind: "cron", Name: "web-bad", Summary: "cron create (0 3 * * *)", Snapshot: []byte(`{"informational":true,"service":"web","cron":"bad"}`)},
		{ID: "r", Project: "p", Kind: "cron", Name: "report", Summary: "cron create (http, 0 1 * * *)", Snapshot: []byte(`{"informational":true,"cron":"report"}`)},
	})
	if len(steps) != 2 || !strings.Contains(steps[0].Reason, "'kuso cron delete p web bad'") ||
		!strings.Contains(steps[1].Reason, "'kuso cron delete-project p report'") {
		t.Fatalf("steps = %+v", steps)
	}
	// Created and deleted in the same session: nothing is left to delete.
	steps = planUndo([]db.Revision{
		{ID: "d", Project: "p", Kind: "cron", Name: "web-bad", Summary: "cron delete"},
		{ID: "e", Project: "p", Kind: "cron", Name: "web-good", Summary: "cron create (0 4 * * *)", Snapshot: []byte(`{"informational":true,"service":"web","cron":"good"}`)},
		{ID: "c", Project: "p", Kind: "cron", Name: "web-bad", Summary: "cron create (0 3 * * *)", Snapshot: []byte(`{"informational":true,"service":"web","cron":"bad"}`)},
	})
	if len(steps) != 1 || steps[0].Revision != "e" {
		t.Fatalf("steps = %+v", steps)
	}
	for _, c := range []struct {
		e    audit.Entry
		want string
	}{
		{audit.Entry{Action: "project.create", Pipeline: "p"}, "kuso project delete p"},
		{audit.Entry{Action: "addon.create", Pipeline: "p", App: "db"}, "kuso project addon delete p db"},
		{audit.Entry{Action: "environment.create", Pipeline: "p", App: "web", Phase: "qa"}, "kuso environment delete p p-web-qa"},
		{audit.Entry{Action: "envgroup.create", Pipeline: "p", Phase: "staging"}, "kuso environment delete p staging"},
		{audit.Entry{Action: "project.apply", Pipeline: "p"}, "kuso project delete p"},
	} {
		if got := createdHint(c.e); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", c.e.Action, got)
		}
	}
}

func TestNotUndoable(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	d := dbtest.Open(t)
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
	au.Log(agentCtx, audit.Entry{User: "a", Action: "addon.create", Pipeline: project, App: "cache", Message: "created cache"})
	au.Log(agentCtx, audit.Entry{User: "a", Action: "addon.delete", Pipeline: project, App: "queue", Message: "moved addon queue to the recycle bin until 2026-12-10T00:00:00Z"})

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
	if !strings.Contains(rep.Steps[0].Reason, "afterwards") || len(rep.NotUndone) != 3 || rep.NotUndone[0].Action != "addon.delete" ||
		!strings.Contains(rep.NotUndone[0].Reason, "can't bring it back") ||
		!strings.Contains(rep.NotUndone[1].Reason, "kuso project addon delete "+project+" cache") ||
		!strings.Contains(rep.NotUndone[2].Reason, "'kuso trash restore "+project+" addon/queue'") {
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
	t.Parallel()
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

// A token sees and undoes only its own changes of a session (the person's
// token.create from 'kuso setup agent' under the same label doesn't hide
// them), and an instance admin's undo takes back only their own changes
// unless they ask for everyone's.
func TestSessionUndoIsTheCallersOwn(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	project := "own" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tokOnly, mixed, shared, setup := "claude-code:"+project+"-t", "claude-code:"+project+"-m", "claude-code:"+project+"-s", "claude-code:"+project+"-u"
	au := &audit.Service{DB: d, Enabled: true}
	as := func(token, session string) context.Context {
		return actor.With(ctx, actor.Resolve(token != "", token, session))
	}
	au.Log(as("tok1", tokOnly), audit.Entry{User: "a", Action: "service.setEnv", Pipeline: project, App: "web"})
	au.Log(as("tok1", mixed), audit.Entry{User: "a", Action: "service.setEnv", Pipeline: project, App: "web"})
	au.Log(as("", mixed), audit.Entry{User: "a", Action: "service.setEnv", Pipeline: project, App: "web"})
	au.Log(as("", shared), audit.Entry{User: "a", Action: "service.applyChanges", Pipeline: project, App: "web"})
	au.Log(as("", shared), audit.Entry{User: "c", Action: "service.applyChanges", Pipeline: project, App: "api"})
	au.Log(as("", setup), audit.Entry{User: "a", Action: "token.create", Message: "agent token"})
	au.Log(as("tok1", setup), audit.Entry{User: "a", Action: "service.applyChanges", Pipeline: project, App: "web"})
	for _, s := range []string{setup, mixed} {
		if err := d.InsertRevision(as("tok1", s), db.Revision{ID: project + s, Project: project, Kind: "service", Name: "worker-" + s[len(s)-1:], Actor: "admin", Summary: "port",
			Snapshot: []byte(`{"patch":{"port":9000},"before":{"port":8080}}`), CreatedAt: time.Now().Add(-20 * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	for i, rv := range []struct{ by, name string }{{"admin", "web"}, {"carol", "api"}} {
		if err := d.InsertRevision(as("", shared), db.Revision{ID: project + rv.name, Project: project, Kind: "service", Name: rv.name, Actor: rv.by, Summary: "port",
			Snapshot: []byte(`{"patch":{"port":9000},"before":{"port":8080}}`), CreatedAt: time.Now().Add(time.Duration(i-10) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}

	var claims *auth.Claims
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithClaimsForTest(r.Context(), claims)))
		})
	})
	(&SessionsHandler{Audit: au, DB: d, Logger: slog.New(slog.DiscardHandler), API: http.NotFoundHandler()}).Mount(r)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	admin := []string{string(auth.PermSettingsAdmin)}

	claims = &auth.Claims{UserID: "a", Username: "admin", Strategy: "token", Permissions: admin}
	claims.ID = "tok1"
	var list []audit.Session
	if w := get("/api/sessions"); json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list) != 3 {
		t.Fatalf("token's list: %s", w.Body)
	}
	for _, x := range list {
		if x.Session == shared || x.Changes != 1 {
			t.Fatalf("token's list counts a change it didn't make: %+v", list)
		}
	}
	if w := get("/api/sessions/" + tokOnly); w.Code != http.StatusOK {
		t.Fatalf("token's own session: %d %s", w.Code, w.Body)
	}
	if w := get("/api/sessions/" + shared + "?anyone=1"); w.Code != http.StatusNotFound {
		t.Fatalf("token on a session it made no change in: %d %s", w.Code, w.Body)
	}
	tokenView := func(s string) sessionView {
		var v sessionView
		w := get("/api/sessions/" + s + "?anyone=1")
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("token on %s: %d %s", s, w.Code, w.Body)
		}
		for _, e := range v.Changes {
			if e.TokenID != "tok1" {
				t.Fatalf("token on %s sees a change it didn't make: %+v", s, e)
			}
		}
		return v
	}
	if v := tokenView(setup); len(v.Changes) != 1 || len(v.Undo.Steps) != 1 || v.Undo.Steps[0].Status != "planned" {
		t.Fatalf("token after setup agent: %+v", v)
	}
	if v := tokenView(mixed); len(v.Changes) != 1 || len(v.Undo.Steps) != 0 || len(v.Undo.NotUndone) != 1 || v.Undo.NotUndone[0].Reason != othersChanged {
		t.Fatalf("token on a session the person also changed: %+v", v)
	}

	claims = &auth.Claims{UserID: "a", Username: "admin", Permissions: admin}
	steps := func(path string) string {
		var v sessionView
		_ = json.Unmarshal(get(path).Body.Bytes(), &v)
		var out []string
		for _, s := range v.Undo.Steps {
			out = append(out, s.Name)
		}
		return strings.Join(out, " ")
	}
	if got := steps("/api/sessions/" + shared); got != "web" {
		t.Fatalf("admin's own plan: %q", got)
	}
	if got := steps("/api/sessions/" + shared + "?anyone=1"); got != "api web" {
		t.Fatalf("admin's plan for everyone: %q", got)
	}
}

// r9h A9H-1: a service-wide secret write is a variable revision the undo
// takes back, so the plan names what happens to each key instead of
// listing the secret as left as it is; an environment's own secret keeps
// no earlier value and still is.
func TestSessionUndoPlansSecretsPerKey(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	project := "sec" + strconv.FormatInt(time.Now().UnixNano(), 36)
	session := "claude-code:" + project
	agentCtx := actor.With(ctx, actor.Info{Kind: actor.KindAgent, Agent: "claude-code", Session: session})
	if err := d.InsertRevision(agentCtx, db.Revision{ID: project + "gen", Project: project, Kind: "service", Name: "web", Actor: "admin",
		Summary: "secret generate JWT_SECRET", Snapshot: []byte(`{"op":"service.envSecret","informational":true,"keys":["JWT_SECRET"],"undo":"u1"}`),
		CreatedAt: time.Now().Add(-time.Minute).UTC()}); err != nil {
		t.Fatal(err)
	}
	au := &audit.Service{DB: d, Enabled: true}
	au.Log(agentCtx, audit.Entry{User: "a", Action: "secret.generate", Pipeline: project, App: "web", Message: `generated key="JWT_SECRET" env="" format=hex length=32 fp`})
	au.Log(agentCtx, audit.Entry{User: "a", Action: "secret.set", Pipeline: project, App: "web", Message: `set key="TOKEN" env="staging" (value redacted)`})
	claims := &auth.Claims{UserID: "a", Username: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}}
	withClaims := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithClaimsForTest(r.Context(), claims)))
		})
	}
	rec := &undoRecorder{}
	sh := &SessionsHandler{Audit: au, DB: d, Logger: slog.New(slog.DiscardHandler), API: http.NotFoundHandler(), Vars: rec}
	r := chi.NewRouter()
	r.Use(withClaims)
	sh.Mount(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+session, nil))
	var v sessionView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Undo == nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rep := *v.Undo
	if len(rep.Steps) != 1 || rep.Steps[0].Status != "planned" || len(rep.Steps[0].Changes) != 1 || rep.Steps[0].Changes[0].Action != "remove" {
		t.Fatalf("steps: %+v", rep.Steps)
	}
	if len(rep.NotUndone) != 1 || !strings.Contains(rep.NotUndone[0].Message, `env="staging"`) {
		t.Fatalf("left as they are: %+v", rep.NotUndone)
	}
}
