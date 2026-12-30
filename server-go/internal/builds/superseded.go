package builds

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// shaTagRE matches an image tag that starts with a commit's 12-char prefix.
var shaTagRE = regexp.MustCompile(`^([0-9a-f]{12})(-|$)`)

// SupersededError refuses a push build of a commit that a newer, already
// built commit of the branch contains. It is an ErrConflict.
type SupersededError struct {
	Ref, Newer, Branch string
}

func (e *SupersededError) Error() string {
	return fmt.Sprintf("%v: %s is older than %s, which is already built for branch %s", ErrConflict, shortRef(e.Ref), shortRef(e.Newer), e.Branch)
}

func (e *SupersededError) Unwrap() error { return ErrConflict }

// supersededBy names the commit that makes building sha for a push
// pointless: one the service already built (or is building, or runs) for
// branch and that contains sha. Last-trigger-wins orders builds by when
// they were created, so a push delivered late, or redelivered after a
// failure, would otherwise replace the newer commit (CON-08). The branch
// head alone can't decide: its push may have touched none of this
// service's watch paths, and then sha must still build. "" when in doubt.
func (s *Service) supersededBy(ctx context.Context, ns, project, service, branch, sha, repoURL string, installationID int64, defaultBranch string, svc *kube.KusoService) string {
	if installationID == 0 {
		return s.supersededOnRemote(ctx, ns, project, service, branch, sha, repoURL, defaultBranch, svc)
	}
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

// AncestryChecker reports whether commit ancestor is in descendant's
// history, for a repo no GitHub App covers. false = not shown to be.
type AncestryChecker interface {
	IsAncestor(ctx context.Context, repoURL, provider, token, ancestor, descendant string) (bool, error)
}

// supersededOnRemote is supersededBy for a repo that reaches kuso through
// a deploy hook: the branch head comes from the git remote, ancestry from
// the host's API where it has one.
func (s *Service) supersededOnRemote(ctx context.Context, ns, project, service, branch, sha, repoURL, defaultBranch string, svc *kube.KusoService) string {
	if s.Remote == nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	newer := s.builtCommits(cctx, ns, project, service, branch, sha, defaultBranch)
	if len(newer) == 0 {
		return ""
	}
	log := slog.Default().With("project", project, "service", service, "branch", branch, "ref", sha)
	var login kube.RepoLogin
	if name := repoTokenSecretOf(svc); name != "" {
		l, err := s.readRepoLogin(cctx, ns, name)
		if err != nil {
			log.Warn("push build: repo token unreadable, not checking for a newer build", "err", err)
			return ""
		}
		login = l
	}
	headURL, headToken := login.Into(repoURL)
	head, err := s.Remote.HeadSHA(cctx, headURL, branch, headToken)
	if err != nil || !shaRE.MatchString(head) {
		log.Warn("push build: branch head unknown, not checking for a newer build", "err", err)
		return ""
	}
	if head == sha {
		return ""
	}
	for _, c := range newer {
		// The head is built and this commit is not the head.
		if strings.HasPrefix(head, c) {
			return c
		}
	}
	lineage, ok := s.Remote.(AncestryChecker)
	if !ok {
		return ""
	}
	for _, c := range newer {
		on, err := lineage.IsAncestor(cctx, repoURL, repoProviderOf(svc), login.Token, sha, c)
		if err != nil {
			log.Info("push build: compare with a newer build failed", "newer", c, "err", err)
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
