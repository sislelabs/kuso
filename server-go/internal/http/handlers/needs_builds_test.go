package handlers

import (
	"strings"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func TestBuildNeed_SaysWhatServesAndFixesAMissingBranch(t *testing.T) {
	envs := map[string]needsEnv{
		"kuso/shop-web-production": {project: "shop", service: "web", env: "production",
			spec: &kube.KusoEnvironmentSpec{Image: &kube.KusoImage{Repository: "reg/shop-web", Tag: "abc"}}},
		"kuso/shop-new-production": {project: "shop", service: "new", env: "production", spec: &kube.KusoEnvironmentSpec{}},
	}
	failed := db.BuildRecord{BuildName: "b1", Project: "shop", Status: "failed", Branch: "main", ErrorMessage: "npm ERR! missing script: build"}

	web := failed
	web.Service = "shop-web"
	if it := buildNeed(web, envs); it.Impact != impactOldServes || it.Fixes[1].Label != "Build again" {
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
