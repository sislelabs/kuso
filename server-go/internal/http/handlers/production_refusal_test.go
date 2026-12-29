package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The production refusal says what the request did and names a command
// that works for it elsewhere (AG-7: a read-only query was told it would
// change production, and service settings were sent to env-group create
// with no word on what that gives them).
func TestProductionRefusalFitsTheRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, pattern string
		want, not       []string
	}{
		{"POST", "/api/projects/{project}/addons/{addon}/sql/query",
			[]string{"reading production's data", "kuso db sql shop ADDON"}, []string{"would change production", "env-group"}},
		{"GET", "/api/projects/{project}/addons/{addon}/sql/tables",
			[]string{"reading production's data"}, []string{"would change production"}},
		{"PATCH", "/api/projects/{project}/services/{service}",
			[]string{"would change production", "kuso environment create shop staging", "kuso service set shop web --env staging"}, nil},
		{"PUT", "/api/projects/{project}/services/{service}/env-vars/{key}",
			[]string{"would change production", "kuso env set shop web KEY=VALUE --env staging"}, nil},
	} {
		rc := chi.NewRouteContext()
		rc.RoutePatterns, rc.RouteMethod = []string{tc.pattern}, tc.method
		rc.URLParams.Add("project", "shop")
		if strings.Contains(tc.pattern, "{service}") {
			rc.URLParams.Add("service", "web")
		}
		ctx := context.WithValue(context.Background(), chi.RouteCtxKey, rc)
		r := httptest.NewRequest(tc.method, "/", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		refuseProduction(r.Context(), rec, "shop")
		body := rec.Body.String()
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s %s: no %q in %s", tc.method, tc.pattern, w, body)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(body, n) {
				t.Errorf("%s %s: %q in %s", tc.method, tc.pattern, n, body)
			}
		}
	}
}

// The refusal of a production image deploy names an environment the
// project has, and only says create staging when it has none.
func TestProductionRefusalNamesAnEnvironmentThatExists(t *testing.T) {
	t.Parallel()
	refuse := func(envs []string) string {
		rc := chi.NewRouteContext()
		rc.RoutePatterns, rc.RouteMethod = []string{"/api/projects/{project}/services/{service}/envs/{env}/image"}, "PUT"
		rc.URLParams.Add("project", "shop")
		rc.URLParams.Add("service", "web")
		ctx := context.WithValue(context.Background(), chi.RouteCtxKey, rc)
		ctx = context.WithValue(ctx, otherEnvsKey{}, func(context.Context, string) []string { return envs })
		rec := httptest.NewRecorder()
		refuseProduction(ctx, rec, "shop")
		return rec.Body.String()
	}
	if body := refuse([]string{"qa"}); !strings.Contains(body, "kuso deploy image shop web --env qa --tag TAG") || strings.Contains(body, "staging") {
		t.Errorf("with qa: %s", body)
	}
	if body := refuse(nil); !strings.Contains(body, "kuso environment create shop staging, then kuso deploy image shop web --env staging") {
		t.Errorf("with none: %s", body)
	}
}
