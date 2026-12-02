package builds

import (
	"context"
	"strings"

	"kuso/server/internal/kube"
)

// BuildFacts is what a deploy report says about the build behind it.
type BuildFacts struct {
	// Target is where its commit status goes (State and the rest unset);
	// HasTarget is false when the build's repo can't take one.
	Target    CommitStatus
	HasTarget bool
	// VulnGate is the vulnerability gate's word: "passed", "failed-open"
	// or "" when the gate didn't run.
	VulnGate string
	Commit   string
}

// BuildFacts reads buildName in ns. The GitLab token is read from the
// service's Secret, as for commit statuses.
func (s *Service) BuildFacts(ctx context.Context, ns, buildName string) (BuildFacts, error) {
	b, err := s.Kube.GetKusoBuild(ctx, ns, buildName)
	if err != nil {
		return BuildFacts{}, err
	}
	out := BuildFacts{VulnGate: b.Annotations[annVulnGate], Commit: b.Spec.Ref}
	short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
	out.Target.Context = CommitStatusContextPrefix + short + " deploy check"
	if inst, owner, repo, sha, ok := githubCommitTarget(b); ok {
		out.Target.Provider, out.Target.InstallationID, out.Target.Owner, out.Target.Repo, out.Target.SHA = kube.ProviderGitHub, inst, owner, repo, sha
		out.HasTarget = true
		return out, nil
	}
	if repoURL, tokenSecret, sha, ok := gitlabCommitTarget(b); ok {
		token, err := s.readRepoToken(ctx, ns, tokenSecret)
		if err != nil {
			return out, nil
		}
		out.Target.Provider, out.Target.RepoURL, out.Target.Token, out.Target.SHA = kube.ProviderGitLab, repoURL, token, sha
		out.HasTarget = true
	}
	return out, nil
}
