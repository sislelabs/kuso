package github

import (
	"encoding/json"
	"path"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// Monorepo push filtering: a push builds a service only when a changed
// file matches its watch paths, and a HEAD commit carrying a skip
// directive builds nothing.
//
// The rule that governs every branch here: never skip on uncertainty.
// If the push payload can't tell us the full set of changed files, the
// service builds. A redundant build costs minutes; a skipped one ships
// stale code silently.
//
// PR previews apply the same watch paths to the PR's whole changed-file
// list, which the git host is asked for (Forge.ChangedFiles). They ignore
// skip directives: the pull_request payload carries no commit message.

// GitHub truncates push payloads (commit list and per-push file list).
// Hitting either cap means the list we see may be partial, so the push
// is treated as "files unknown". Treating a merely-large push as
// truncated only costs a build.
const (
	pushCommitCap = 20
	pushFileCap   = 3000
)

var skipCIDirectives = []string{"[skip ci]", "[ci skip]", "[skip kuso]"}

// PushChanges is the changed-file set of a push.
type PushChanges struct {
	// Known is true only when Files is believed to be the complete set of
	// paths the push changed.
	Known  bool
	Files  []string
	Reason string // why Known is false
	// ForceUnknown: the payload doesn't say whether the push rewrote
	// history (GitLab and Gitea have no "forced" field). Files then holds
	// only what the added commits touched, which is the complete set only
	// if Before is an ancestor of the pushed commit.
	ForceUnknown bool
	Before       string
}

// Unconfirmed is ch when nobody could confirm that a ForceUnknown push only
// added commits: its files are unknown.
func (ch PushChanges) Unconfirmed() PushChanges {
	return PushChanges{Reason: "the git host does not say whether the push rewrote history"}
}

// ParsePushChanges extracts the changed-file set from a GitHub, GitLab or
// Gitea push webhook body. It decodes separately from pushEvent so the
// filter owns its own wire shape.
func ParsePushChanges(body []byte) PushChanges {
	var p struct {
		Created bool   `json:"created"`
		Forced  *bool  `json:"forced"`
		Before  string `json:"before"`
		// GitLab's and Gitea's counts: their commit lists are cut too.
		TotalCommitsCount int `json:"total_commits_count"`
		TotalCommits      int `json:"total_commits"`
		Commits           []struct {
			Added    []string `json:"added"`
			Modified []string `json:"modified"`
			Removed  []string `json:"removed"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return PushChanges{Reason: "push payload commits undecodable"}
	}
	switch {
	case p.Created, p.Before != "" && strings.Trim(p.Before, "0") == "":
		// A new branch's commit list is relative to an unknown base.
		return PushChanges{Reason: "branch created"}
	case p.Forced != nil && *p.Forced:
		return PushChanges{Reason: "force push"}
	case len(p.Commits) == 0:
		return PushChanges{Reason: "no commits in payload"}
	case len(p.Commits) >= pushCommitCap, max(p.TotalCommitsCount, p.TotalCommits) > len(p.Commits):
		return PushChanges{Reason: "commit list may be truncated"}
	}
	seen := map[string]bool{}
	total := 0
	for _, c := range p.Commits {
		for _, list := range [][]string{c.Added, c.Modified, c.Removed} {
			total += len(list)
			for _, f := range list {
				seen[f] = true
			}
		}
	}
	if total >= pushFileCap {
		return PushChanges{Reason: "file list may be truncated"}
	}
	if len(seen) == 0 {
		// Empty commits are a common "redeploy please" gesture.
		return PushChanges{Reason: "push lists no changed files"}
	}
	files := make([]string, 0, len(seen))
	for f := range seen {
		files = append(files, f)
	}
	sort.Strings(files)
	return PushChanges{Known: true, Files: files, ForceUnknown: p.Forced == nil, Before: p.Before}
}

// SkipCIDirective reports whether a commit message asks kuso to skip
// the push, returning the matched directive.
func SkipCIDirective(message string) (string, bool) {
	lower := strings.ToLower(message)
	for _, d := range skipCIDirectives {
		if strings.Contains(lower, d) {
			return d, true
		}
	}
	return "", false
}

// effectiveWatchPaths returns the patterns gating push builds for a
// service. nil means "every push". Filtering is opt-in: a monorepo
// service without watch paths still rebuilds on every push, because a
// default of <path>/** would silently stop rebuilds when shared code
// outside the service's directory (packages/, the lockfile) changes.
func effectiveWatchPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// serviceWatchPaths decodes a listed KusoService and returns its
// effective watch paths. A service that fails to decode watches
// everything (build rather than skip).
func serviceWatchPaths(u *unstructured.Unstructured) []string {
	var svc kube.KusoService
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &svc); err != nil {
		return nil
	}
	return effectiveWatchPaths(svc.Spec.WatchPaths)
}

func serviceAutoDeployPaused(u *unstructured.Unstructured) bool {
	paused, _, _ := unstructured.NestedBool(u.Object, "spec", "autoDeployPaused")
	return paused
}

// pushTouchesService decides whether a push should build a service with
// the given watch patterns. A false result always carries a reason.
func pushTouchesService(patterns []string, ch PushChanges) (bool, string) {
	if len(patterns) == 0 || !ch.Known {
		return true, ""
	}
	for _, f := range ch.Files {
		for _, p := range patterns {
			if matchWatchGlob(p, f) {
				return true, ""
			}
		}
	}
	return false, "no changed file matches watch paths " + strings.Join(patterns, ",")
}

// WatchPathsSkip says why a push with changes ch doesn't build a service with
// the given watch paths; "" = it does.
func WatchPathsSkip(watchPaths []string, ch PushChanges) string {
	_, reason := pushTouchesService(effectiveWatchPaths(watchPaths), ch)
	return reason
}

func normalizeWatchPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	return strings.TrimSuffix(p, "/")
}

// matchWatchGlob matches a repo-relative file path against a pattern
// where `**` spans any number of path segments (including zero) and
// other segments use path.Match syntax. A pattern with no glob
// characters also matches everything beneath it as a directory.
func matchWatchGlob(pattern, file string) bool {
	pattern = normalizeWatchPath(pattern)
	if pattern == "" {
		return false
	}
	if !strings.ContainsAny(pattern, "*?[") && strings.HasPrefix(file, pattern+"/") {
		return true
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			for i := 0; i <= len(segs); i++ {
				if matchSegments(rest, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], segs[0]); err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}
