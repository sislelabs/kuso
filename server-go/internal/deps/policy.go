// Package deps decides which repos kuso's self-hosted Renovate covers and
// renders the Renovate global config for one GitHub App installation run.
package deps

import (
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/builds"
	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

const (
	AutomergeOff   = "off"
	AutomergeMinor = "minor"
	AutomergeAll   = "all"
)

var automergeStrictness = map[string]int{AutomergeOff: 0, AutomergeMinor: 1, AutomergeAll: 2}

type RepoPolicy struct {
	Owner, Repo string
	// Automerge is minor | all | off, the strictest across the repo's
	// enabled services.
	Automerge string
	// IgnorePaths are the build paths of opted-out services in a repo
	// that other services keep included.
	IgnorePaths []string
	// Labels go on every PR so a previews.requireLabel gate lets the
	// preview (and its deploy check) run.
	Labels []string
}

type Run struct {
	InstallationID int64
	// Repos are sorted by owner/repo.
	Repos []RepoPolicy
}

type repoKey struct {
	installation int64
	owner, repo  string
}

type repoAcc struct {
	automerge     string
	enabledPaths  []string
	disabledPaths []string
	// unpreviewed: an enabled service would ship a merged bump without a
	// preview, so nothing but other CI would gate the merge.
	unpreviewed bool
	labels      []string
}

// Plan groups every GitHub-hosted, App-installed service repo into one Run
// per installation, sorted by installation ID. resolve finds the
// installation of a service that pins none, as builds do; nil = such
// services are left out.
//
// A repo automerges only when every enabled service on it gets a preview
// for a PR into its default branch. Renovate counts a PR with no commit
// statuses and green check runs as green, so a repo whose bumps get no
// kuso deploy check would merge on CI alone.
func Plan(projects []kube.KusoProject, services []kube.KusoService, resolve func(owner, repo string) int64) []Run {
	byName := make(map[string]*kube.KusoProject, len(projects))
	for i := range projects {
		byName[projects[i].Name] = &projects[i]
	}

	acc := map[repoKey]*repoAcc{}
	for i := range services {
		svc := &services[i]
		proj := byName[svc.Spec.Project]
		if proj == nil {
			continue
		}
		ref := svc.Spec.Repo
		if (ref == nil || ref.URL == "") && proj.Spec.DefaultRepo != nil {
			// Mirror builds: borrow only the URL, keep the service's own path.
			merged := *proj.Spec.DefaultRepo
			merged.Path = ""
			if ref != nil {
				merged.Path = ref.Path
			}
			ref = &merged
		}
		if ref == nil || ref.URL == "" {
			continue
		}
		if kube.RepoProviderForRef(ref) != kube.ProviderGitHub {
			continue
		}
		owner, repo := github.ParseGithubRepoURL(ref.URL)
		if owner == "" {
			continue
		}
		inst := builds.GithubInstallationID(proj, svc)
		if inst <= 0 && resolve != nil {
			inst = resolve(owner, repo)
		}
		if inst <= 0 {
			continue
		}

		k := repoKey{inst, strings.ToLower(owner), strings.ToLower(repo)}
		a := acc[k]
		if a == nil {
			a = &repoAcc{}
			acc[k] = a
		}
		path := normalizePath(ref.Path)
		enabled, automerge := effective(proj.Spec.DependencyUpdates, svc.Spec.DependencyUpdates)
		if !enabled {
			a.disabledPaths = append(a.disabledPaths, path)
			continue
		}
		a.enabledPaths = append(a.enabledPaths, path)
		if label := requireLabel(proj); label != "" && !slices.Contains(a.labels, label) {
			a.labels = append(a.labels, label)
		}
		if !getsBumpPreview(proj, svc) {
			a.unpreviewed = true
		}
		if a.automerge == "" || automergeStrictness[automerge] < automergeStrictness[a.automerge] {
			a.automerge = automerge
		}
	}

	runs := map[int64]*Run{}
	for k, a := range acc {
		if len(a.enabledPaths) == 0 {
			continue
		}
		r := runs[k.installation]
		if r == nil {
			r = &Run{InstallationID: k.installation}
			runs[k.installation] = r
		}
		automerge := a.automerge
		if a.unpreviewed {
			automerge = AutomergeOff
		}
		slices.Sort(a.labels)
		r.Repos = append(r.Repos, RepoPolicy{
			Owner:       k.owner,
			Repo:        k.repo,
			Automerge:   automerge,
			IgnorePaths: ignorePaths(a.enabledPaths, a.disabledPaths),
			Labels:      a.labels,
		})
	}

	var out []Run
	for _, r := range runs {
		sort.Slice(r.Repos, func(i, j int) bool {
			return r.Repos[i].Owner+"/"+r.Repos[i].Repo < r.Repos[j].Owner+"/"+r.Repos[j].Repo
		})
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstallationID < out[j].InstallationID })
	return out
}

// getsBumpPreview reports whether a bump PR into svc's default branch gets
// a preview, by the dispatcher's static gates. Env-group clones never get
// one and don't deploy production, so they don't count against the repo.
// A missing base env isn't checked here: the dispatcher posts a failing
// status for it, which keeps the PR red.
func getsBumpPreview(proj *kube.KusoProject, svc *kube.KusoService) bool {
	if env := svc.Labels[kube.LabelEnv]; env != "" && env != "production" {
		return true
	}
	if proj.Spec.Previews == nil || !proj.Spec.Previews.Enabled {
		return false
	}
	if svc.Spec.Previews != nil && svc.Spec.Previews.Disabled {
		return false
	}
	_, ok := github.PreviewTrigger(proj.Spec.Previews, builds.EffectiveDefaultBranch(proj, svc))
	return ok
}

func requireLabel(proj *kube.KusoProject) string {
	if proj.Spec.Previews == nil || !proj.Spec.Previews.Enabled {
		return ""
	}
	return strings.TrimSpace(proj.Spec.Previews.RequireLabel)
}

// effective merges the service block over the project block field by field.
// Enabled defaults to true, automerge to minor; unknown automerge values
// are treated as unset.
func effective(proj, svc *kube.KusoDependencyUpdates) (bool, string) {
	enabled, automerge := true, AutomergeMinor
	for _, du := range []*kube.KusoDependencyUpdates{proj, svc} {
		if du == nil {
			continue
		}
		if du.Enabled != nil {
			enabled = *du.Enabled
		}
		if _, ok := automergeStrictness[du.Automerge]; ok {
			automerge = du.Automerge
		}
	}
	return enabled, automerge
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	p = strings.Trim(p, "/")
	if p == "." {
		return ""
	}
	return p
}

// ignorePaths turns opted-out build paths into Renovate globs. A path is
// skipped when it is the repo root (can't ignore the root while keeping
// subdirectories) or when an enabled service builds at or below it.
func ignorePaths(enabled, disabled []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range disabled {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		covered := false
		for _, e := range enabled {
			if e == d || strings.HasPrefix(e, d+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, d+"/**")
		}
	}
	sort.Strings(out)
	return out
}
