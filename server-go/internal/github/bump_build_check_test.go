package github

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

func bumpPR(forge Forge) *PullRequestEvent {
	pr := monoPR(PRActionOpened, forge)
	pr.HeadRef = "renovate/react-19.x"
	return pr
}

// buildChecks returns, per service, the dry-run builds pinned to the
// service's build check context.
func buildChecks(t *testing.T, d *Dispatcher, project string, services ...string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, s := range services {
		bs, err := d.Builds.List(context.Background(), project, s)
		if err != nil {
			t.Fatalf("list builds %s: %v", s, err)
		}
		for _, b := range bs {
			if b.Spec.DryRun && b.Annotations["kuso.sislelabs.com/commit-status-context"] == "kuso/"+s+" build check" {
				if b.Spec.Ref != sha40 || b.Spec.Branch != "renovate/react-19.x" {
					t.Errorf("%s build check ref=%q branch=%q", s, b.Spec.Ref, b.Spec.Branch)
				}
				out[s]++
			}
		}
	}
	return out
}

func TestBumpBuildCheck_PreviewsOff(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("mono", "https://github.com/example/mono", "main", false, 0),
		seedSvc("mono", "web"),
	)
	f := &fakeForge{}
	if err := d.handlePullRequest(context.Background(), bumpPR(f)); err != nil {
		t.Fatal(err)
	}
	if got := buildChecks(t, d, "mono", "web"); got["web"] != 1 {
		t.Fatalf("build checks = %v, want one for web", got)
	}
	if len(f.statuses) != 1 || f.statuses[0].Context != "kuso/web build check" ||
		f.statuses[0].State != CIStatePending || f.statuses[0].Description != "Building the bump" {
		t.Fatalf("statuses = %+v, want one pending build check", f.statuses)
	}

	// A redelivery finds the build already there and posts nothing over
	// whatever the build has reported since.
	if err := d.handlePullRequest(context.Background(), bumpPR(f)); err != nil {
		t.Fatal(err)
	}
	if got := buildChecks(t, d, "mono", "web"); got["web"] != 1 {
		t.Fatalf("after redelivery build checks = %v, want one", got)
	}
	if len(f.statuses) != 1 {
		t.Fatalf("redelivery posted %+v", f.statuses[1:])
	}
}

func TestBumpBuildCheck_OnlyServicesWithoutPreview(t *testing.T) {
	t.Parallel()
	noPreview := seedSvc("mono", "worker")
	noPreview.obj.Object["spec"].(map[string]any)["previews"] = map[string]any{"disabled": true}
	clone := seedSvc("mono", "web-qa")
	clone.obj.SetLabels(map[string]string{kube.LabelProject: "mono", kube.LabelService: "web-qa", kube.LabelEnv: "qa"})
	d := newDispatcher(t,
		seedProj("mono", "https://github.com/example/mono", "main", true, 5),
		seedSvc("mono", "web"),
		noPreview,
		clone,
	)
	if err := d.handlePullRequest(context.Background(), bumpPR(&fakeForge{})); err != nil {
		t.Fatal(err)
	}
	got := buildChecks(t, d, "mono", "web", "worker", "web-qa")
	if got["worker"] != 1 || got["web"] != 0 || got["web-qa"] != 0 {
		t.Fatalf("build checks = %v, want only worker", got)
	}
	if !envExists(d, "mono-web-pr-12") {
		t.Error("web lost its preview")
	}
}

func TestBumpBuildCheck_TriggerMissingBaseBranch(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{
			Triggers: []kube.KusoPreviewTrigger{{Branch: "develop"}},
		}),
		seedSvc("mono", "web"),
	)
	if err := d.handlePullRequest(context.Background(), bumpPR(&fakeForge{})); err != nil {
		t.Fatal(err)
	}
	if got := buildChecks(t, d, "mono", "web"); got["web"] != 1 {
		t.Fatalf("build checks = %v, want one for web", got)
	}
}

func TestBumpBuildCheck_Skipped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*PullRequestEvent)
	}{
		{"fork", func(pr *PullRequestEvent) { pr.Fork = true }},
		{"not a bump branch", func(pr *PullRequestEvent) { pr.HeadRef = "feat/x" }},
		{"base is not the default branch", func(pr *PullRequestEvent) { pr.BaseRef = "develop" }},
		{"labeled", func(pr *PullRequestEvent) { pr.Action = PRActionLabeled; pr.AddedLabels = []string{"deps"} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDispatcher(t,
				seedProj("mono", "https://github.com/example/mono", "main", false, 0),
				seedSvc("mono", "web"),
			)
			f := &fakeForge{}
			pr := bumpPR(f)
			c.edit(pr)
			if err := d.handlePullRequest(context.Background(), pr); err != nil {
				t.Fatal(err)
			}
			bs, err := d.Builds.List(context.Background(), "mono", "web")
			if err != nil {
				t.Fatal(err)
			}
			if len(bs) != 0 || len(f.statuses) != 0 {
				t.Fatalf("builds = %d, statuses = %+v, want none", len(bs), f.statuses)
			}
		})
	}
}

func TestBumpBuildCheck_MarksMajorBumps(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("mono", "https://github.com/example/mono", "main", false, 0),
		seedSvc("mono", "web"),
	)
	pr := bumpPR(&fakeForge{})
	pr.Action = PRActionSynchronize
	pr.Labels = []string{"dependencies", "major"}
	if err := d.handlePullRequest(context.Background(), pr); err != nil {
		t.Fatal(err)
	}
	bs, err := d.Builds.List(context.Background(), "mono", "web")
	if err != nil || len(bs) != 1 {
		t.Fatalf("builds = %d, err %v", len(bs), err)
	}
	if bs[0].Annotations["kuso.sislelabs.com/bump-major"] != "true" {
		t.Fatalf("annotations = %v, want the major mark", bs[0].Annotations)
	}
}
