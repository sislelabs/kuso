package handlers

import (
	"context"
	"strings"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func TestBuildNeed_SaysWhatServesAndFixesAMissingBranch(t *testing.T) {
	t.Parallel()
	envs := map[string]needsEnv{
		"kuso/shop-web-production": {project: "shop", service: "web", env: "production",
			spec: &kube.KusoEnvironmentSpec{Image: &kube.KusoImage{Repository: "reg/shop-web", Tag: "abc"}}},
		"kuso/shop-new-production": {project: "shop", service: "new", env: "production", spec: &kube.KusoEnvironmentSpec{}},
	}
	failed := db.BuildRecord{BuildName: "b1", Project: "shop", Status: "failed", Branch: "main", ErrorMessage: "npm ERR! missing script: build"}

	web := failed
	web.Service = "shop-web"
	if it := buildNeed(web, envs); it.Impact != impactOldServes || it.Fixes[1].Label != "Build again" ||
		!strings.HasSuffix(it.Fixes[0].Link, "&build=b1") {
		t.Fatalf("deployed service = %+v", it)
	}

	fresh := failed
	fresh.Service = "shop-new"
	if it := buildNeed(fresh, envs); it.Impact != impactNoneServing {
		t.Fatalf("never-deployed service claims a version serves: %q", it.Impact)
	}
	if it := buildNeed(fresh, nil); it.Impact != impactUnknown {
		t.Fatalf("unreadable envs = %q", it.Impact)
	}

	gone := fresh
	gone.ErrorMessage = `Branch "main" no longer exists in the repository.`
	it := buildNeed(gone, envs)
	if it.Fixes[0].Label != "Change branch" || !strings.Contains(it.Fixes[0].CLI, "--branch") {
		t.Fatalf("missing branch fixes = %+v", it.Fixes)
	}
	for _, f := range it.Fixes {
		if f.Label == "Build again" {
			t.Fatal("building again clones the same missing branch")
		}
	}
	gone.ErrorMessage = "fatal: couldn't find remote ref refs/heads/main"
	if it := buildNeed(gone, envs); it.Fixes[0].Label != "Change branch" {
		t.Fatalf("raw git line = %+v", it.Fixes)
	}
}

// Records archived before the classified summary was kept carry only the
// clone's exit code; the archived log still says the branch is gone.
func TestRefineBuildCauses_BareExitGetsTheLoggedCause(t *testing.T) {
	t.Parallel()
	recs := []db.BuildRecord{
		{BuildName: "b1", Project: "tools", Service: "tools-reports", Status: "failed", Branch: "feature-csv-export",
			ErrorMessage: "container exited with code 1 (clone)"},
		{BuildName: "b2", Project: "tools", Service: "tools-api", Status: "failed", Branch: "main",
			ErrorMessage: "container exited with code 1 (build)"},
	}
	logs := map[string]string{
		"b1": "--- container: clone ---\nfatal: couldn't find remote ref refs/heads/feature-csv-export\n",
		"b2": "--- container: build ---\nsomething odd happened\n",
	}
	refineBuildCauses(context.Background(), recs, func(_ context.Context, project, build string) (string, error) {
		if project != "tools" {
			t.Fatalf("log fetched for project %q", project)
		}
		return logs[build], nil
	})
	it := buildNeed(recs[0], nil)
	if it.Fixes[0].Label != "Change branch" || strings.Contains(it.Cause, "exited with code") {
		t.Fatalf("missing branch with a bare exit message = %+v", it)
	}
	if recs[1].ErrorMessage != "container exited with code 1 (build)" {
		t.Fatalf("unclassifiable failure rewritten to %q", recs[1].ErrorMessage)
	}
}

func TestIsBumpCheck(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	tracked := map[string]bool{"shop/web/renovate/previewed": true}
	for name, tc := range map[string]struct {
		rec  db.BuildRecord
		want bool
	}{
		"recorded check":             {db.BuildRecord{Service: "web", Branch: "renovate/a", BuildCheck: &yes}, true},
		"manual build of the branch": {db.BuildRecord{Service: "web", Branch: "renovate/a", BuildCheck: &no}, false},
		"old row, branch untracked":  {db.BuildRecord{Service: "shop-web", Branch: "renovate/a"}, true},
		"old row, branch deployed":   {db.BuildRecord{Service: "shop-web", Branch: "renovate/previewed"}, false},
		"old row, preview":           {db.BuildRecord{Service: "web", Branch: "renovate/a", PreviewEnv: "shop-web-pr-1"}, false},
		"old row, own branch":        {db.BuildRecord{Service: "web", Branch: "main"}, false},
	} {
		tc.rec.Project = "shop"
		if got := isBumpCheck(tc.rec, tracked); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
