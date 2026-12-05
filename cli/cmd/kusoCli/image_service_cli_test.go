package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// fakeShop serves an image service "img" and a built service "web" whose
// repo has the branches main and dev, and records env-create bodies.
func fakeShop(t *testing.T) (created *[]kusoApi.CreateEnvRequest, paths *[]string) {
	t.Helper()
	created, paths = &[]kusoApi.CreateEnvRequest{}, &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects/shop/services/img":
			_, _ = w.Write([]byte(`{"spec":{"runtime":"image"}}`))
		case "GET /api/projects/shop/services/web":
			_, _ = w.Write([]byte(`{"spec":{"runtime":"dockerfile","repo":{"defaultBranch":"main"}}}`))
		case "GET /api/projects/shop/services/web/branches":
			_, _ = w.Write([]byte(`{"defaultBranch":"main","branches":["main","dev"]}`))
		case "POST /api/projects/shop/services/img/envs":
			var req kusoApi.CreateEnvRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			*created = append(*created, req)
			_, _ = w.Write([]byte(`{"spec":{"runtime":"image"}}`))
		default:
			w.WriteHeader(http.StatusTeapot)
			_, _ = w.Write([]byte(`{"error":"unexpected"}`))
		}
	}))
	old := api
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api = old; srv.Close() })
	return created, paths
}

func TestImageServiceNeedsNoBranchOrBuild(t *testing.T) {
	created, _ := fakeShop(t)
	if _, err := runRoot(t, "environment", "add", "shop", "img", "staging"); err != nil {
		t.Fatalf("environment add of an image service without --branch: %v", err)
	}
	if len(*created) != 1 || (*created)[0].Branch != "main" {
		t.Errorf("created %+v", *created)
	}
	if _, err := runRoot(t, "environment", "add", "shop", "web", "staging"); err == nil || !strings.Contains(err.Error(), "--branch is required") {
		t.Errorf("built service without --branch: %v", err)
	}

	_, paths := fakeShop(t)
	_, err := runRoot(t, "build", "wait", "shop", "img", "--commit", "abcdef1")
	if err == nil || !strings.Contains(err.Error(), "kuso rollout wait shop img") || len(*paths) != 1 {
		t.Errorf("build wait --commit on an image service: %v (requests %v)", err, *paths)
	}
}

func TestBuildTriggerNamesAMissingBranch(t *testing.T) {
	fakeShop(t)
	_, err := runRoot(t, "build", "trigger", "shop", "web", "--branch", "nope", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "branch nope not found") {
		t.Errorf("dry run: %v", err)
	}
	_, err = runRoot(t, "build", "trigger", "shop", "web", "--branch", "nope")
	if err == nil || !strings.Contains(err.Error(), "branch nope not found") {
		t.Errorf("trigger: %v", err)
	}
	if _, err = runRoot(t, "build", "trigger", "shop", "web", "--branch", "dev", "--dry-run"); err != nil {
		t.Errorf("dry run of an existing branch: %v", err)
	}
}
