package builds

import (
	"context"
	"log/slog"
	"regexp"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// shaTagRE matches an image tag that starts with a commit's 12-char prefix.
var shaTagRE = regexp.MustCompile(`^([0-9a-f]{12})(-|$)`)

// supersededBy names the commit that makes building sha for a push
// pointless: one the service already built (or is building, or runs) for
// branch and that contains sha. Last-trigger-wins orders builds by when
// they were created, so a push delivered late, or redelivered after a
// failure, would otherwise replace the newer commit (CON-08). The branch
// head alone can't decide: its push may have touched none of this
// service's watch paths, and then sha must still build. "" when in doubt.
func (s *Service) supersededBy(ctx context.Context, ns, project, service, branch, sha, repoURL string, installationID int64, defaultBranch string) string {
	checker, ok := s.RepoAccess.(CommitOnBranchChecker)
	heads := s.branchResolver()
	owner, repo := splitGithubURL(repoURL)
	if !ok || heads == nil || owner == "" {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	newer := s.builtCommits(cctx, ns, project, service, branch, sha, defaultBranch)
	if len(newer) == 0 {
		return ""
	}
	log := slog.Default().With("project", project, "service", service, "branch", branch, "ref", sha)
	head, err := heads.ResolveBranchSHA(cctx, installationID, owner, repo, branch)
	if err != nil || head == "" {
		log.Warn("push build: branch head unknown, not checking for a newer build", "err", err)
		return ""
	}
	if head == sha {
		return ""
	}
	for _, c := range newer {
		on, err := checker.CommitOnBranch(cctx, installationID, owner, repo, c, sha)
		if err != nil {
			log.Warn("push build: compare with a newer build failed", "newer", c, "err", err)
			continue
		}
		if on {
			return c
		}
	}
	return ""
}

// builtCommits returns the commits other than sha that the service most
// recently built for branch and that its envs on branch run.
func (s *Service) builtCommits(ctx context.Context, ns, project, service, branch, sha, defaultBranch string) []string {
	fqn := project + "-" + service
	var out []string
	raw, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project, kube.LabelService: clampLabelValue(fqn)}),
	})
	if err != nil {
		slog.Default().Warn("push build: list builds", "project", project, "service", service, "err", err)
		return nil
	}
	var newest *kube.KusoBuild
	for i := range raw.Items {
		b := new(kube.KusoBuild)
		if runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Items[i].Object, b) != nil {
			continue
		}
		if b.Spec.Service != fqn || b.Spec.Branch != branch || b.Spec.DryRun || b.Annotations[AnnPreviewEnv] != "" || b.Annotations[AnnTargetEnv] != "" ||
			b.Spec.Ref == sha || !shaRE.MatchString(b.Spec.Ref) {
			continue
		}
		switch buildPhase(b) {
		case "failed", "cancelled", "release-failed":
			continue
		}
		if newest == nil || queuedBefore(newest, b) {
			newest = b
		}
	}
	if newest != nil {
		out = append(out, newest.Spec.Ref)
	}
	envs, err := s.serviceEnvs(ctx, ns, project, service)
	if err != nil {
		return out
	}
	seen := map[string]bool{sha[:12]: true}
	if newest != nil {
		seen[newest.Spec.Ref[:12]] = true
	}
	for i := range envs {
		e := &envs[i]
		if e.Spec.Kind == "preview" || e.Spec.Image == nil || !promotionBranchMatches(branch, e.Spec.Branch, defaultBranch) {
			continue
		}
		if m := shaTagRE.FindStringSubmatch(e.Spec.Image.Tag); m != nil && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}
