package fixbrief

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func builds(bs ...Build) []Build { return bs }

func good(id string, at time.Duration) Build {
	return Build{ID: id, Status: "succeeded", Branch: "main", Commit: id + "00000000", Image: "reg/web:" + id, StartedAt: t0.Add(at)}
}

func TestMake(t *testing.T) {
	t.Parallel()
	failedBuild := Build{ID: "b3", Status: "failed", Branch: "main", Commit: "b3c0ffee99", StartedAt: t0.Add(3 * time.Hour),
		FailureKind: "build_command_failed", FailureSummary: "tsc: error in src/cart.ts"}
	for name, c := range map[string]struct {
		f        Facts
		kind     string
		target   string
		command  string
		bad      string
		lastGood string
	}{
		"nothing failing":                  {f: Facts{Builds: builds(good("b2", 2*time.Hour), good("b1", 0))}, kind: ActionNone},
		"a good build asked about by name": {f: Facts{Builds: builds(good("b2", 2*time.Hour), good("b1", 0)), Want: "b2"}, kind: ActionNone},
		"build failed names a changed file": {
			f:    Facts{Project: "shop", Service: "web", Builds: builds(failedBuild, good("b2", 2*time.Hour)), Files: []string{"README.md", "src/cart.ts"}},
			kind: ActionFixCode, target: "src/cart.ts", command: "kuso logs shop web --build b3", bad: "b3", lastGood: "b2",
		},
		"deleted branch points at the branch setting": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(
				Build{ID: "b3", Status: "failed", Branch: "gone", FailureKind: "clone_ref_missing", FailureSummary: "branch gone is not in the repository"}, good("b2", 0))},
			kind: ActionSetBranch, command: "kuso service set shop web --branch <branch>",
		},
		"deleted branch on staging": {
			f: Facts{Project: "shop", Service: "web", Env: "staging", Builds: builds(
				Build{ID: "b3", Status: "failed", Branch: "gone", FailureKind: "clone_ref_missing"}, good("b2", 0))},
			kind: ActionSetBranch, command: "kuso environment set-branch shop staging web <branch>",
		},
		"build cut off by a server restart": {
			f: Facts{Project: "shop", Service: "web", Env: "staging", Builds: builds(
				Build{ID: "b3", Status: "failed", Branch: "main", FailureKind: "build_interrupted"}, good("b2", 0)), Files: []string{"src/a.ts"}},
			kind: ActionRebuild, command: "kuso build trigger shop web --env staging --follow",
		},
		"clone can't reach the git host": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(
				Build{ID: "b3", Status: "failed", Branch: "main", FailureKind: "clone_unreachable"}, good("b2", 0)), Files: []string{"src/a.ts"}},
			kind: ActionRebuild, command: "kuso build trigger shop web --follow",
		},
		"skips a green build that never served": {
			f: Facts{Builds: builds(failedBuild, good("b2", 2*time.Hour),
				Build{ID: "b1", Status: "succeeded", Branch: "main", Verdict: "healthy"}, good("b0", 0))},
			kind: ActionFixCode, lastGood: "b1",
		},
		"missing variable": {
			f: Facts{Project: "shop", Service: "web", Env: "staging", Builds: builds(
				Build{ID: "b3", Status: "failed", Branch: "main", FailureKind: "missing_env", FailureSummary: "Missing env var: STRIPE_KEY"}, good("b2", 0))},
			kind: ActionSetEnv, target: "STRIPE_KEY", command: "kuso env set shop web STRIPE_KEY=<value> --env staging",
		},
		"release hook failed points at the migration": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(Build{ID: "b3", Status: "release-failed", Branch: "main", FailureSummary: "relation exists"}, good("b2", 0)),
				Files: []string{"src/a.ts", "db/migrations/0042_add.sql"}},
			kind: ActionRetryRelease, target: "db/migrations/0042_add.sql", command: "kuso build retry-release shop web b3 --follow",
		},
		"regressed deploy rolls back": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(good("b3", 3*time.Hour), good("b2", 2*time.Hour)),
				Verdict: &Verdict{Build: "b3", State: "regressed", Summary: "5xx at 12%"}, Commits: []Commit{{SHA: "x"}}, Files: []string{"a", "b"}},
			kind: ActionRollback, command: "kuso build rollback shop web --previous", bad: "b3", lastGood: "b2",
		},
		"failing rollout rolls back": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(good("b3", 3*time.Hour), good("b2", 2*time.Hour)),
				Rollout: Rollout{Failing: true, Cause: "the new version keeps crashing on start", Image: "reg/web:b3"}},
			kind: ActionRollback, bad: "b3",
		},
		"config change with the same image is undone": {
			f: Facts{Project: "shop", Service: "web", Builds: builds(good("b3", 3*time.Hour)),
				Verdict: &Verdict{Build: "b3", State: "regressed", Summary: "restarted"},
				Changes: []Change{{At: t0.Add(4 * time.Hour), Summary: "set PORT", Names: []string{"PORT"}}}},
			kind: ActionUndo, command: "kuso revision undo shop web",
		},
		"config change on staging is undone on staging": {
			f: Facts{Project: "shop", Service: "web", Env: "staging", Builds: builds(good("b3", 3*time.Hour)),
				Verdict: &Verdict{Build: "b3", State: "regressed", Summary: "restarted"},
				Changes: []Change{{At: t0.Add(4 * time.Hour), Summary: "set PORT", Names: []string{"PORT"}}}},
			kind: ActionUndo, command: "kuso revision undo shop web --env staging",
		},
		"skips a regressed build when picking the last good": {
			f:    Facts{Builds: builds(failedBuild, Build{ID: "b2", Status: "succeeded", Branch: "main", Verdict: "regressed"}, good("b1", 0))},
			kind: ActionFixCode, lastGood: "b1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := Make(c.f)
			if b.Next.Kind != c.kind || (c.target != "" && b.Next.Target != c.target) || (c.command != "" && b.Next.Command != c.command) {
				t.Fatalf("next = %+v, want %s %s %q", b.Next, c.kind, c.target, c.command)
			}
			// The brief is what `build why` prints; it can't send you back to it.
			if strings.Contains(b.Next.Command, "build why") {
				t.Errorf("next command %q is the command that printed it", b.Next.Command)
			}
			if c.bad != "" && (b.FirstBad == nil || b.FirstBad.ID != c.bad) {
				t.Errorf("first bad = %+v, want %s", b.FirstBad, c.bad)
			}
			if c.lastGood != "" && (b.LastGood == nil || b.LastGood.ID != c.lastGood) {
				t.Errorf("last good = %+v, want %s", b.LastGood, c.lastGood)
			}
		})
	}
}

func TestMakeDiff(t *testing.T) {
	t.Parallel()
	updated := t0.Add(150 * time.Minute)
	old := t0.Add(-time.Hour)
	b := Make(Facts{
		Builds:  builds(Build{ID: "b3", Status: "failed", Branch: "main", Commit: "3333333333", Image: "reg/web:3", StartedAt: t0.Add(3 * time.Hour)}, good("b2", 2*time.Hour)),
		Changes: []Change{{At: t0.Add(160 * time.Minute), Summary: "set API_KEY", Names: []string{"API_KEY"}}, {At: old, Summary: "before"}},
		Addons:  []Addon{{Name: "db", UpdatedAt: &updated}, {Name: "cache", UpdatedAt: &old}, {Name: "queue"}},
		Nodes:   []string{"worker-2"},
	})
	if b.CommitRange != "b200000..3333333" || b.ImageFrom != "reg/web:b2" || b.ImageTo != "reg/web:3" {
		t.Errorf("range %q image %q→%q", b.CommitRange, b.ImageFrom, b.ImageTo)
	}
	if len(b.ConfigChanges) != 1 || b.ConfigChanges[0].Names[0] != "API_KEY" {
		t.Errorf("config changes %+v, want only the one after the last good build", b.ConfigChanges)
	}
	if len(b.AddonUpdates) != 1 || b.AddonUpdates[0].Name != "db" {
		t.Errorf("addon updates %+v", b.AddonUpdates)
	}
	if !strings.Contains(b.Problem, "build b3 failed") || len(b.Nodes) != 1 {
		t.Errorf("problem %q nodes %v", b.Problem, b.Nodes)
	}
}
