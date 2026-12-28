package kusoCli

import "testing"

func TestPreviousBuild(t *testing.T) {
	t.Parallel()
	items := []buildRow{ // newest first
		{ID: "b5", Branch: "main", Status: "failed"},
		{ID: "b4", Branch: "main", Status: "succeeded", ImageTag: "t4", LiveEnvs: []string{"production"}},
		{ID: "b3", Branch: "feature", Status: "succeeded", ImageTag: "t3", LiveEnvs: []string{"preview-pr-2"}},
		{ID: "b2", Branch: "main", Status: "succeeded"}, // archived, image pruned
		{ID: "b1", Branch: "main", Status: "succeeded", ImageTag: "t1"},
	}
	got, err := previousBuild(items, "production")
	if err != nil || got != "b1" {
		t.Errorf("production: got %q, %v; want b1", got, err)
	}
	if _, err := previousBuild(items, "preview-pr-2"); err == nil {
		t.Error("preview-pr-2 has no earlier feature build; want an error")
	}
	if _, err := previousBuild(items, "staging"); err == nil {
		t.Error("nothing live on staging; want an error")
	}

	// Two crashing deploys in a row: b2 never served, so it got no check.
	served := func(state string) []buildDeployCheck {
		return []buildDeployCheck{{Environment: "staging", State: "healthy"}, {Environment: "production", State: state}}
	}
	crashed := []buildRow{
		{ID: "b5", Branch: "main", Status: "succeeded", ImageTag: "t5", LiveEnvs: []string{"production"}},
		{ID: "b4", Branch: "main", Status: "succeeded", ImageTag: "t4"},
		{ID: "b3", Branch: "main", Status: "succeeded", ImageTag: "t3", DeployChecks: served("regressed")},
		{ID: "b2", Branch: "main", Status: "succeeded", ImageTag: "t2", DeployChecks: served("inconclusive")},
	}
	if got, err := previousBuild(crashed, "production"); err != nil || got != "b2" {
		t.Errorf("after crashing deploys: got %q, %v; want b2", got, err)
	}

	// Production promoted from staging runs the copy's build: what it ran
	// before is production's own build, whatever branch staging builds.
	promoted := []buildRow{
		{ID: "s2", Branch: "develop", Status: "succeeded", ImageTag: "s2", LiveEnvs: []string{"production"}, PromotedFrom: "web-staging"},
		{ID: "b1", Branch: "main", Status: "succeeded", ImageTag: "t1"},
	}
	if got, err := previousBuild(promoted, "production"); err != nil || got != "b1" {
		t.Errorf("promoted production: got %q, %v; want b1", got, err)
	}
	if got := rowReason(promoted[0]); got != "promoted from web-staging" {
		t.Errorf("reason = %q", got)
	}
}
