// Package fixbrief answers "what changed between the last version that
// worked and the first one that didn't, and what to do about it": the
// commit range and files, the configuration changes (names only), the
// image, addon image updates and the node, plus one typed next action.
// Pure: the handler gathers the facts, Build decides.
package fixbrief

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Next action kinds. Wire strings: add, never rename.
const (
	ActionNone     = "none"
	ActionRollback = "rollback"
	ActionUndo     = "undo"
	ActionFixCode  = "fix-code"
	ActionSetEnv   = "set-env"
	// ActionSetBranch: the branch the build cloned is gone.
	ActionSetBranch = "set-branch"
	// ActionRetryRelease: the image built; run its release hook again.
	ActionRetryRelease = "retry-release"
	// ActionRebuild: the build failed on kuso's side or the network, not
	// on the code; build it again.
	ActionRebuild = "rebuild"
)

// Build is one build as the brief needs it.
type Build struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Branch    string    `json:"branch,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Message   string    `json:"message,omitempty"`
	Image     string    `json:"image,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	// FailureKind/FailureSummary come from the failure classifier.
	FailureKind    string `json:"failureKind,omitempty"`
	FailureSummary string `json:"failureSummary,omitempty"`
	// Verdict is the deploy check state of the build on the env. A check
	// starts once the build's pods serve, so "" on a build newer than a
	// checked one means it never did.
	Verdict string `json:"verdict,omitempty"`
}

func (b Build) failed() bool {
	switch b.Status {
	case "failed", "error", "release-failed":
		return true
	}
	return false
}

// Change is one configuration change of the service. Names only: no
// value ever reaches a brief.
type Change struct {
	At      time.Time `json:"at"`
	Actor   string    `json:"actor,omitempty"`
	Summary string    `json:"summary"`
	Names   []string  `json:"names,omitempty"`
}

// Commit is one commit of the range.
type Commit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
	Author  string `json:"author,omitempty"`
}

// Addon is an addon of the project; UpdatedAt is when kuso last rolled a
// new image of it.
type Addon struct {
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Version   string     `json:"version,omitempty"`
	Image     string     `json:"image,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

// Rollout is the env's current rollout when its new pods fail.
type Rollout struct {
	Failing bool   `json:"failing"`
	Cause   string `json:"cause,omitempty"`
	Image   string `json:"image,omitempty"`
	Node    string `json:"node,omitempty"`
}

// Verdict is the env's newest deploy check.
type Verdict struct {
	Build   string `json:"build"`
	State   string `json:"state"`
	Summary string `json:"summary"`
}

// Facts is everything the brief is made from.
type Facts struct {
	Project, Service, Env string
	// Builds are newest first.
	Builds []Build
	// Want names the build to explain; "" picks the first bad one.
	Want    string
	Verdict *Verdict
	Rollout Rollout
	// Changes are newest first.
	Changes []Change
	Commits []Commit
	Files   []string
	// CompareNote says why Commits/Files are empty, if they are.
	CompareNote string
	Addons      []Addon
	Nodes       []string
}

// Action is the one thing to do next.
type Action struct {
	Kind string `json:"kind"`
	// Target is the variable or file the action is about.
	Target  string `json:"target,omitempty"`
	Command string `json:"command,omitempty"`
	Why     string `json:"why"`
}

// Brief is the answer.
type Brief struct {
	// Status is "ok" when nothing is failing, else "failing".
	Status   string `json:"status"`
	Problem  string `json:"problem,omitempty"`
	FirstBad *Build `json:"firstBad,omitempty"`
	LastGood *Build `json:"lastGood,omitempty"`
	// CommitRange is "<good>..<bad>", empty without both commits.
	CommitRange   string   `json:"commitRange,omitempty"`
	Commits       []Commit `json:"commits"`
	Files         []string `json:"files"`
	CompareNote   string   `json:"compareNote,omitempty"`
	ConfigChanges []Change `json:"configChanges"`
	ImageFrom     string   `json:"imageFrom,omitempty"`
	ImageTo       string   `json:"imageTo,omitempty"`
	AddonUpdates  []Addon  `json:"addonUpdates"`
	Nodes         []string `json:"nodes"`
	Next          Action   `json:"next"`
}

// Pick finds the first bad build and the last good one before it.
func Pick(f Facts) (bad, good *Build, problem string) {
	for i := range f.Builds {
		b := &f.Builds[i]
		switch {
		case f.Want != "":
			if b.ID != f.Want {
				continue
			}
			regressed := f.Verdict != nil && f.Verdict.Build == b.ID && f.Verdict.State == "regressed"
			if !b.failed() && !regressed && !(f.Rollout.Failing && f.Rollout.Image != "" && b.Image == f.Rollout.Image) {
				// The build asked about is fine: there is nothing to fix.
				return nil, nil, ""
			}
			problem = describe(*b, f)
		case b.failed():
			problem = describe(*b, f)
		case f.Verdict != nil && f.Verdict.Build == b.ID && f.Verdict.State == "regressed":
			problem = "the deploy check found a regression: " + f.Verdict.Summary
		case f.Rollout.Failing && f.Rollout.Image != "" && b.Image == f.Rollout.Image:
			problem = "the new version's pods fail: " + f.Rollout.Cause
		default:
			continue
		}
		bad = b
		for j := i + 1; j < len(f.Builds); j++ {
			g := &f.Builds[j]
			if g.Status != "succeeded" || g.Verdict == "regressed" || (b.Branch != "" && g.Branch != b.Branch) {
				continue
			}
			if g.Verdict != "" {
				good = g
				break
			}
			if good == nil {
				good = g // no check on record at all: the newest green build
			}
		}
		return bad, good, problem
	}
	return nil, nil, ""
}

func describe(b Build, f Facts) string {
	switch {
	case b.Status == "release-failed" && b.FailureSummary != "":
		return "the release hook failed: " + b.FailureSummary
	case b.failed() && b.FailureSummary != "":
		return "the build failed: " + b.FailureSummary
	case b.failed():
		return "build " + b.ID + " " + b.Status
	case f.Verdict != nil && f.Verdict.Build == b.ID && f.Verdict.State == "regressed":
		return "the deploy check found a regression: " + f.Verdict.Summary
	case f.Rollout.Failing && b.Image == f.Rollout.Image:
		return "the new version's pods fail: " + f.Rollout.Cause
	}
	return "build " + b.ID + " (" + b.Status + ")"
}

// Make builds the brief.
func Make(f Facts) Brief {
	out := Brief{Status: "ok", Commits: []Commit{}, Files: []string{}, ConfigChanges: []Change{}, AddonUpdates: []Addon{}, Nodes: []string{}}
	bad, good, problem := Pick(f)
	if bad == nil {
		out.Next = Action{Kind: ActionNone, Why: "no failed build, regressed deploy or failing rollout"}
		return out
	}
	out.Status, out.Problem, out.FirstBad, out.LastGood = "failing", problem, bad, good
	if good != nil && good.Commit != "" && bad.Commit != "" && good.Commit != bad.Commit {
		out.CommitRange = short(good.Commit) + ".." + short(bad.Commit)
	}
	out.Commits = append(out.Commits, f.Commits...)
	out.Files = append(out.Files, f.Files...)
	out.CompareNote = f.CompareNote
	since := bad.StartedAt
	if good != nil {
		since = good.StartedAt
	}
	for _, c := range f.Changes {
		if c.At.After(since) {
			out.ConfigChanges = append(out.ConfigChanges, c)
		}
	}
	if good != nil && good.Image != bad.Image {
		out.ImageFrom, out.ImageTo = good.Image, bad.Image
	}
	for _, a := range f.Addons {
		if a.UpdatedAt != nil && a.UpdatedAt.After(since) {
			out.AddonUpdates = append(out.AddonUpdates, a)
		}
	}
	out.Nodes = append(out.Nodes, f.Nodes...)
	out.Next = next(f, *bad, good, out)
	return out
}

func next(f Facts, bad Build, good *Build, b Brief) Action {
	env := ""
	if f.Env != "" && f.Env != "production" {
		env = " --env " + f.Env
	}
	if name, ok := missingName(bad.FailureSummary); ok && (bad.FailureKind == "missing_env" || bad.FailureKind == "missing_build_arg") {
		return Action{Kind: ActionSetEnv, Target: name, Why: bad.FailureSummary,
			Command: fmt.Sprintf("kuso env set %s %s %s=<value>%s", f.Project, f.Service, name, env)}
	}
	if bad.failed() {
		file := likelyFile(bad, b.Files)
		why := bad.FailureSummary
		if why == "" {
			why = "build " + bad.ID + " " + bad.Status
		}
		switch {
		case bad.FailureKind == "clone_ref_missing":
			cmd := fmt.Sprintf("kuso service set %s %s --branch <branch>", f.Project, f.Service)
			if env != "" {
				cmd = fmt.Sprintf("kuso environment set-branch %s %s %s <branch>", f.Project, f.Env, f.Service)
			}
			return Action{Kind: ActionSetBranch, Command: cmd, Why: why}
		case slices.Contains([]string{"build_interrupted", "build_daemon_lost", "clone_unreachable", "registry_unreachable"}, bad.FailureKind):
			return Action{Kind: ActionRebuild, Why: why,
				Command: fmt.Sprintf("kuso build trigger %s %s%s --follow", f.Project, f.Service, env)}
		case bad.Status == "release-failed":
			why = "the release hook failed on the new image: " + why
			if file != "" {
				why += "; if it fails the same way again, fix " + file
			}
			return Action{Kind: ActionRetryRelease, Target: file, Why: why,
				Command: fmt.Sprintf("kuso build retry-release %s %s %s --follow", f.Project, f.Service, bad.ID)}
		}
		cmd := fmt.Sprintf("kuso logs %s %s --build %s", f.Project, f.Service, bad.ID)
		return Action{Kind: ActionFixCode, Target: file, Command: cmd, Why: why}
	}
	// It deployed and doesn't work. A config change after the last good
	// build with the same image is the change to take back.
	sameImage := good == nil || good.Image == bad.Image
	if len(b.ConfigChanges) > 0 && sameImage {
		c := b.ConfigChanges[0]
		why := "the image is the same as the last good version; the configuration changed: " + c.Summary
		return Action{Kind: ActionUndo, Command: fmt.Sprintf("kuso revision undo %s %s%s", f.Project, f.Service, env), Why: why}
	}
	if good != nil {
		why := fmt.Sprintf("%s; build %s worked", b.Problem, good.ID)
		if n := len(b.Commits); n > 0 {
			why += fmt.Sprintf(" and %d commits changed %d files since", n, len(b.Files))
		}
		return Action{Kind: ActionRollback, Command: fmt.Sprintf("kuso build rollback %s %s --previous%s", f.Project, f.Service, env), Why: why}
	}
	return Action{Kind: ActionFixCode, Target: likelyFile(bad, b.Files), Why: b.Problem + "; no earlier good build to go back to",
		Command: fmt.Sprintf("kuso logs %s %s%s", f.Project, f.Service, env)}
}

func missingName(summary string) (string, bool) {
	for _, p := range []string{"Missing env var: ", "Missing build arg: "} {
		if n, ok := strings.CutPrefix(summary, p); ok && n != "" && !strings.ContainsAny(n, " \t") {
			return n, true
		}
	}
	return "", false
}

// likelyFile is the changed file the failure most likely comes from: one
// the failure names, a migration for a failed release hook, else the only
// file changed.
func likelyFile(bad Build, files []string) string {
	for _, f := range files {
		if base := f[strings.LastIndex(f, "/")+1:]; base != "" && strings.Contains(bad.FailureSummary, base) {
			return f
		}
	}
	if bad.Status == "release-failed" {
		if i := slices.IndexFunc(files, func(f string) bool { return strings.Contains(strings.ToLower(f), "migrat") }); i >= 0 {
			return files[i]
		}
	}
	if len(files) == 1 {
		return files[0]
	}
	return ""
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
