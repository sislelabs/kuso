package deps

import "encoding/json"

var nonMajorUpdateTypes = []string{"minor", "patch", "pin", "digest"}

type packageRule struct {
	MatchUpdateTypes []string `json:"matchUpdateTypes"`
	GroupName        string   `json:"groupName,omitempty"`
	Automerge        *bool    `json:"automerge,omitempty"`
	AddLabels        []string `json:"addLabels,omitempty"`
}

type managerToggle struct {
	Enabled bool `json:"enabled"`
}

type repoOverride struct {
	Repository   string        `json:"repository"`
	IgnorePaths  []string      `json:"ignorePaths,omitempty"`
	PackageRules []packageRule `json:"packageRules,omitempty"`
	Labels       []string      `json:"labels,omitempty"`
}

type renovateConfig struct {
	Onboarding     bool   `json:"onboarding"`
	RequireConfig  string `json:"requireConfig"`
	PlatformCommit string `json:"platformCommit"`
	GitAuthor      string `json:"gitAuthor,omitempty"`
	// Schedule is all of Monday UTC, so new PRs open weekly whatever the
	// worker's hour; automerge runs on every run.
	Schedule          []string `json:"schedule"`
	Timezone          string   `json:"timezone"`
	AutomergeSchedule []string `json:"automergeSchedule"`
	RebaseWhen        string   `json:"rebaseWhen"`
	// PlatformAutomerge must stay false: GitHub native auto-merge only waits
	// for required checks, which these repos don't have, so it would merge
	// without kuso's deploy check going green.
	PlatformAutomerge bool          `json:"platformAutomerge"`
	GithubActions     managerToggle `json:"github-actions"`
	// Constraints caps npm below 12: npm 12's allow-remote=none default
	// refuses registry tarballs of bundleDependencies packages (e.g.
	// @tailwindcss/oxide-wasm32-wasi), failing every lockfile update.
	Constraints  map[string]string `json:"constraints"`
	PackageRules []packageRule     `json:"packageRules"`
	// Repositories mixes plain "owner/repo" strings with repoOverride
	// objects, both of which Renovate's self-hosted config accepts.
	Repositories []any `json:"repositories"`
}

// RenovateConfig renders the global config (RENOVATE_CONFIG) for one run.
// Automerge is expressed only as per-repo packageRules, so an "off" repo
// with no ignores stays a plain string.
func RenovateConfig(r Run, author string) ([]byte, error) {
	cfg := renovateConfig{
		Onboarding:        false,
		RequireConfig:     "optional",
		PlatformCommit:    "enabled",
		GitAuthor:         author,
		Schedule:          []string{"* * * * 1"},
		Timezone:          "UTC",
		AutomergeSchedule: []string{"at any time"},
		RebaseWhen:        "behind-base-branch",
		PlatformAutomerge: false,
		GithubActions:     managerToggle{Enabled: false},
		Constraints:       map[string]string{"npm": "<12"},
		PackageRules: []packageRule{
			{MatchUpdateTypes: nonMajorUpdateTypes, GroupName: "all non-major dependencies"},
			// kuso deps list tells majors by this label.
			{MatchUpdateTypes: []string{"major"}, AddLabels: []string{"major"}},
		},
		Repositories: make([]any, 0, len(r.Repos)),
	}
	for _, p := range r.Repos {
		name := p.Owner + "/" + p.Repo
		rules := automergeRules(p.Automerge)
		if len(rules) == 0 && len(p.IgnorePaths) == 0 && len(p.Labels) == 0 {
			cfg.Repositories = append(cfg.Repositories, name)
			continue
		}
		cfg.Repositories = append(cfg.Repositories, repoOverride{
			Repository:   name,
			IgnorePaths:  p.IgnorePaths,
			PackageRules: rules,
			Labels:       p.Labels,
		})
	}
	return json.Marshal(cfg)
}

func automergeRules(automerge string) []packageRule {
	on := true
	switch automerge {
	case AutomergeMinor:
		return []packageRule{{MatchUpdateTypes: nonMajorUpdateTypes, Automerge: &on}}
	case AutomergeAll:
		return []packageRule{
			{MatchUpdateTypes: nonMajorUpdateTypes, Automerge: &on},
			{MatchUpdateTypes: []string{"major"}, Automerge: &on},
		}
	default:
		return nil
	}
}
