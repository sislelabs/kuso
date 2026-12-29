package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/projects"
)

// ux-3: deploying staged variables replaced a teammate's newer value
// without a word. A request that says what its author saw is refused when
// that is no longer true.
func TestApplyServiceChanges_RefusesVariableChangedSinceReview(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ana", "p1", db.ProjectRoleAdmin)
	seedUserWithProjectRole(t, d, "ed", "p1", db.ProjectRoleEditor)
	r, k := execDefaultsRouter(t, d)
	ctx := context.Background()
	svc := projects.New(k, "kuso")
	set := func(name, value string) {
		t.Helper()
		if _, err := svc.SetEnvValue(ctx, "p1", "web", name, value); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) *projects.EnvVar {
		t.Helper()
		vars, err := svc.GetEnvRevealed(ctx, "p1", "web")
		if err != nil {
			t.Fatal(err)
		}
		for i := range vars {
			if vars[i].Name == name {
				return &vars[i]
			}
		}
		return nil
	}
	apply := func(user string, req projects.ServiceChangesRequest) (int, string) {
		t.Helper()
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		hr := httptest.NewRequest(http.MethodPost, "/api/projects/p1/services/web/changes", strings.NewReader(string(b)))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, hr.WithContext(auth.WithClaimsForTest(ctx, &auth.Claims{UserID: user, Username: user})))
		return w.Code, w.Body.String()
	}
	to := func(name, value string, seen *projects.EnvVar) projects.ServiceChangesRequest {
		return projects.ServiceChangesRequest{
			EnvSet:  []projects.ServiceChangeEnvSet{{Name: name, Value: value}},
			EnvSeen: map[string]*projects.EnvVar{name: seen},
		}
	}

	set("NODE_ENV", "production")
	set("API_KEY", "sk-1")
	stale := read("NODE_ENV")
	set("NODE_ENV", "teammate")

	code, body := apply("ana", to("NODE_ENV", "staging-x", stale))
	if code != http.StatusConflict || !strings.Contains(body, `"env_changed"`) || !strings.Contains(body, "NODE_ENV") || strings.Contains(body, "teammate") {
		t.Fatalf("changed since: %d %s", code, body)
	}
	if v := read("NODE_ENV").Value; v != "teammate" {
		t.Fatalf("NODE_ENV = %q after a refused deploy", v)
	}
	if code, body := apply("ana", to("NODE_ENV", "staging-x", nil)); code != http.StatusConflict {
		t.Fatalf("seen as absent: %d %s", code, body)
	}
	if code, body := apply("ana", to("NODE_ENV", "staging-x", read("NODE_ENV"))); code != http.StatusOK {
		t.Fatalf("seen as it is: %d %s", code, body)
	}
	if code, body := apply("ana", to("NEW_VAR", "1", nil)); code != http.StatusOK {
		t.Fatalf("new variable: %d %s", code, body)
	}
	// Older clients send no envSeen.
	if code, body := apply("ana", projects.ServiceChangesRequest{EnvSet: []projects.ServiceChangeEnvSet{{Name: "NODE_ENV", Value: "old-client"}}}); code != http.StatusOK {
		t.Fatalf("without envSeen: %d %s", code, body)
	}

	// An editor reads a mask, so the right guess at a secret must look
	// exactly like a wrong one.
	guess := *read("API_KEY")
	wrong := guess
	wrong.Value = "sk-2"
	rightCode, rightBody := apply("ed", to("API_KEY", "x", &guess))
	wrongCode, wrongBody := apply("ed", to("API_KEY", "x", &wrong))
	if rightCode != http.StatusConflict || rightCode != wrongCode || rightBody != wrongBody {
		t.Fatalf("a guess tells: %d %s vs %d %s", rightCode, rightBody, wrongCode, wrongBody)
	}
}
