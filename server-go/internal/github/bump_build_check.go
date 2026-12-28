package github

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// BumpGetsPreview reports whether a bump PR into svc's default branch gets
// a preview, by the dispatcher's static gates. A missing base env isn't
// checked: the dispatcher posts a failing status for it, which keeps the
// PR red. Env-group clones are the caller's to skip.
func BumpGetsPreview(proj *kube.KusoProject, svc *kube.KusoService) bool {
	if proj.Spec.Previews == nil || !proj.Spec.Previews.Enabled {
		return false
	}
	if svc.Spec.Previews != nil && svc.Spec.Previews.Disabled {
		return false
	}
	_, ok := PreviewTrigger(proj.Spec.Previews, builds.EffectiveDefaultBranch(proj, svc))
	return ok
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// bumpBuildCheckEvent reports whether pr is a same-repo bump PR event that
// build-checks its unpreviewed services.
func bumpBuildCheckEvent(pr *PullRequestEvent) bool {
	switch pr.Action {
	case PRActionOpened, PRActionSynchronize, PRActionReopened:
	default:
		return false
	}
	return kube.IsBumpBranch(pr.HeadRef) && !pr.Fork && fullSHA.MatchString(pr.HeadSHA)
}

// runBumpBuildChecks dry-run builds the bump PR's head for every service
// on its repo that gets no preview, so the PR carries a kuso verdict for
// each of them. The pending status goes up as soon as the build exists:
// with no status at all Renovate reads a PR as green.
func (d *Dispatcher) runBumpBuildChecks(ctx context.Context, proj *kube.KusoProject, svcItems []unstructured.Unstructured, pr *PullRequestEvent) error {
	if d.Builds == nil || !bumpBuildCheckEvent(pr) {
		return nil
	}
	var forge Forge
	var failed []error
	for i := range svcItems {
		u := &svcItems[i]
		if !serviceRepoIDMatches(u, proj, pr.RepoID) || isEnvGroupCloneService(u) || kube.InBin(u.GetAnnotations()) {
			continue
		}
		var svc kube.KusoService
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &svc); err != nil {
			d.Logger.Warn("bump build check: decode service", "service", u.GetName(), "err", err)
			continue
		}
		if builds.EffectiveDefaultBranch(proj, &svc) != pr.BaseRef || BumpGetsPreview(proj, &svc) {
			continue
		}
		short := strings.TrimPrefix(u.GetName(), proj.Name+"-")
		statusCtx := builds.BuildCheckContext(short)
		_, err := d.Builds.Create(ctx, proj.Name, short, builds.CreateBuildRequest{
			DryRun:              true,
			Ref:                 pr.HeadSHA,
			Branch:              pr.HeadRef,
			TriggeredBy:         "webhook",
			TriggeredByUser:     pr.Author,
			CommitMessage:       firstLine(pr.Title),
			CommitStatusContext: statusCtx,
			// Renovate labels a PR after opening it, so an opened event
			// can miss this; its rebases carry the label.
			BumpMajor: majorBump(pr.Labels, pr.Title, pr.HeadRef),
		})
		switch {
		case errors.Is(err, builds.ErrConflict):
			continue
		case err != nil:
			d.Logger.Warn("bump build check", "project", proj.Name, "service", short, "pr", pr.Number, "err", err)
			if permanentBuildError(err) {
				d.notifyBuildRefused(proj.Name, short, fmt.Sprintf("the check of pull request #%d", pr.Number), err)
			} else {
				failed = append(failed, fmt.Errorf("build check of %s/%s: %w", proj.Name, short, err))
			}
			continue
		}
		d.Logger.Info("bump build check started", "project", proj.Name, "service", short, "pr", pr.Number)
		if forge == nil {
			forge = d.forgeFor(proj, pr)
		}
		if err := forge.PostStatus(ctx, pr.HeadSHA, CommitStatusInput{
			State:       CIStatePending,
			Context:     statusCtx,
			Description: builds.BuildCheckPendingDescription,
		}); err != nil {
			d.Logger.Warn("bump build check: pending status", "project", proj.Name, "service", short, "pr", pr.Number, "err", err)
		}
	}
	return errors.Join(failed...)
}
