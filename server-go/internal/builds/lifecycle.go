// Cancel + Rollback for the build pipeline. Extracted from builds.go
// in the v0.12 refactor pass alongside admission.go and cards.go.
// Create() remains in builds.go because the bulk of that file's
// remaining surface is the multi-step Create flow it sits at the
// centre of.
package builds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

// Cancel marks an in-flight build as cancelled and tears down its
// kaniko Job. The CR itself is preserved (with phase=cancelled +
// build-state=done) so the deployments list still shows it in the
// history rather than a hole. Cancelling a finished build is a no-op
// 400 — the Job's already gone and the phase is fixed.
func (s *Service) Cancel(ctx context.Context, project, service, buildName string) error {
	if buildName == "" {
		return fmt.Errorf("%w: empty build name", ErrInvalid)
	}
	b, err := s.Kube.GetKusoBuild(ctx, s.nsFor(ctx, project), buildName)
	if apierrors.IsNotFound(err) || (err == nil && !buildOwnedBy(b, project, service)) {
		return fmt.Errorf("%w: build %s", ErrNotFound, buildName)
	}
	if err != nil {
		return fmt.Errorf("get build: %w", err)
	}
	return s.cancelBuild(ctx, project, buildName, "cancelled by user")
}

// deleteReleaseJobs removes this build's release hook (migration) Jobs on
// cancel, except ones whose command has started: killing a migration mid-flight
// can leave a non-transactional schema change half-applied. A running
// hook is left to finish; the cancelled phase already keeps the image
// from being promoted. Best-effort.
func (s *Service) deleteReleaseJobs(ctx context.Context, ns string, b *kube.KusoBuild) {
	if b.Spec.Image == nil || b.Spec.Image.Tag == "" {
		return
	}
	jobs := s.Kube.Clientset.BatchV1().Jobs(ns)
	list, err := jobs.List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(map[string]string{
		"kuso.sislelabs.com/role":        "release",
		"kuso.sislelabs.com/service":     b.Spec.Service,
		"kuso.sislelabs.com/release-tag": kube.LabelValueOf(b.Spec.Image.Tag),
	})})
	if err != nil {
		slog.Default().Warn("builds: list release jobs on cancel", "err", err, "build", b.Name)
		return
	}
	bg := metav1.DeletePropagationBackground
	for _, j := range list.Items {
		// Active also counts a pod that still pulls its image or waits for
		// the addons.
		if j.Status.Active > 0 && s.releaseMayHaveStarted(ctx, ns, j.Name) {
			slog.Default().Info("builds: release hook running on cancel; letting it finish, image will not be promoted",
				"job", j.Name, "build", b.Name)
			continue
		}
		if derr := jobs.Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); derr != nil && !apierrors.IsNotFound(derr) {
			slog.Default().Warn("builds: delete release job on cancel", "err", derr, "job", j.Name, "build", b.Name)
		}
	}
}

// releaseMayHaveStarted reports whether the hook's command ran in any pod of
// job, or that can't be told.
func (s *Service) releaseMayHaveStarted(ctx context.Context, ns, job string) bool {
	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil || len(pods.Items) == 0 {
		return true
	}
	for i := range pods.Items {
		for _, c := range pods.Items[i].Status.ContainerStatuses {
			if c.Name == "release" && (c.State.Waiting == nil || c.RestartCount > 0) {
				return true
			}
		}
	}
	return false
}

func envOwnedBy(e *kube.KusoEnvironment, project string) bool {
	if e.Spec.Project != "" {
		return e.Spec.Project == project
	}
	return e.Labels[kube.LabelProject] == project
}

// buildOwnedBy guards the user-facing build mutators: builds of all
// projects without a custom namespace share one namespace, so a name
// lookup alone reaches other projects' builds.
func buildOwnedBy(b *kube.KusoBuild, project, service string) bool {
	return b != nil && b.Spec.Project == project && b.Spec.Service == project+"-"+service
}

// isCopyOf reports whether service other is an env-group copy of service.
func (s *Service) isCopyOf(ctx context.Context, project, service, other string) (bool, error) {
	copies, err := s.Copies(ctx, project, service)
	if err != nil {
		return false, err
	}
	return slices.Contains(copies, other), nil
}

// cancelBuild is the shared cancel core behind the user-initiated
// Cancel, the webhook ref-deletion cleanup (CancelBuildsForRepoRef), and the
// poller's clone-ref-missing diversion. `reason` is stored as the build
// message and shown in `kuso build list` / `build why`. All cancel paths
// emit build.cancelled at severity=info — never the @here build.failed —
// so a vanished ref never pages the on-call.
func (s *Service) cancelBuild(ctx context.Context, project, buildName, reason string) error {
	if buildName == "" {
		return fmt.Errorf("%w: empty build name", ErrInvalid)
	}
	ns := s.nsFor(ctx, project)
	now := time.Now().UTC().Format(time.RFC3339)
	// Stamp metadata AND blank spec.image.tag so the helm chart's
	// `if and .Values.image.tag ...` guard short-circuits — the
	// chart renders zero objects, no Job, no ServiceAccount, no
	// helm-managed children.
	//
	// Why this matters: cancel deletes the Job + helm release secrets
	// directly, but if the operator is offline at cancel time (or
	// restarts later), its initial cache sync ignores the watch
	// selector and reconciles every CR — re-installing the helm
	// release and re-creating the Job. Defanging the chart at the
	// values level is the only way to make cancel idempotent against
	// future operator catch-ups.
	//
	// The resourceVersion precondition decides against a promotion starting
	// at the same moment: one that already claimed the build (annPromoting)
	// is going live and can't be cancelled.
	var b *kube.KusoBuild
	for attempt := 0; ; attempt++ {
		var err error
		b, err = s.Kube.GetKusoBuild(ctx, ns, buildName)
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: build %s", ErrNotFound, buildName)
		}
		if err != nil {
			return fmt.Errorf("get build: %w", err)
		}
		phase := buildPhase(b)
		if phase == "succeeded" || phase == "failed" || phase == "cancelled" || phase == "release-failed" {
			return fmt.Errorf("%w: build %s already in phase %q", ErrInvalid, buildName, phase)
		}
		if b.Annotations[annPromoting] != "" {
			return fmt.Errorf("%w: build %s is already being deployed; roll back to the previous build instead", ErrConflict, buildName)
		}
		perr := s.Kube.PatchCR(ctx, kube.GVRBuilds, ns, buildName, kube.CRPatch{
			ResourceVersion: b.ResourceVersion,
			// The promotion hold goes too: a cancelled build must not render
			// as "held" nor count as awaiting-the-wave to siblings.
			Annotations: map[string]any{annPhase: "cancelled", annCompletedAt: now, annMessage: reason, annPromoteHold: nil},
			Labels:      map[string]any{LabelBuildState: BuildStateDone},
			Spec:        map[string]any{"done": true, "image": map[string]any{"tag": ""}},
		})
		if perr == nil {
			break
		}
		if !apierrors.IsConflict(perr) || attempt >= 4 {
			return fmt.Errorf("patch build cancelled: %w", perr)
		}
	}
	s.deleteCloneTokenSecret(ns, buildName)
	bg := metav1.DeletePropagationBackground
	if jerr := s.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, buildName, metav1.DeleteOptions{
		PropagationPolicy: &bg,
	}); jerr != nil && !apierrors.IsNotFound(jerr) {
		// Don't fail the whole Cancel — the CR is already stamped, the
		// poller won't promote it. Worst case the kaniko Job runs for a
		// few more minutes producing an image nothing will use.
		slog.Default().Warn("builds: delete cancelled job", "err", jerr, "build", buildName)
	}
	s.deleteReleaseJobs(ctx, ns, b)
	// Wait briefly for the build pod to actually disappear so the
	// caller (and the deployments tab refetch) sees a clean state.
	awaitPodGone(ctx, s.Kube, ns, buildName, 5*time.Second)
	if s.Notifier != nil {
		short := strings.TrimPrefix(b.Spec.Service, project+"-")
		// b predates the patch; mirror the completion stamp so the card
		// gets its "Stopped after" duration.
		if b.Annotations == nil {
			b.Annotations = map[string]string{}
		}
		b.Annotations[annCompletedAt] = now
		targets := lookupBuildTargets(ctx, s.Kube, ns, s.Namespace, b)
		title, desc, fields := buildRichCard(b, short, "cancelled", reason, targets)
		s.Notifier.Emit(EventEnvelope{
			Type:        eventBuildCancelled,
			Title:       title,
			Description: desc,
			Project:     project,
			Service:     short,
			Env:         singleTargetEnv(targets),
			URL:         buildEventURL(project, short),
			Severity:    "info",
			DurationMs:  buildDurationMs(b),
			Fields:      fields,
			Links:       buildCardLinks(project, short, "cancelled", targets, nil),
		})
	}
	return nil
}

// CancelBuildsForRepoRef cancels every in-flight (queued / pending /
// running) build in a project that was cloning `branch` of the GitHub repo
// repoFullName (owner/name), transitioning them to cancelled with the
// given reason instead of letting them clone a vanished ref and fail.
// Called from the webhook dispatcher when a branch is deleted. A
// multi-repo project can have the same branch name in another repo, so
// builds of other repos are left alone. Returns the number cancelled.
// Best-effort: a per-build cancel error is logged, not propagated, so one
// stuck build doesn't block cancelling the rest.
func (s *Service) CancelBuildsForRepoRef(ctx context.Context, project, repoFullName, branch, reason string) (int, error) {
	if s.Kube == nil || branch == "" || repoFullName == "" {
		return 0, nil
	}
	wantRepo := "github.com/" + strings.ToLower(repoFullName)
	ns := s.nsFor(ctx, project)
	raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return 0, fmt.Errorf("list builds for ref cancel: %w", err)
	}
	n := 0
	for i := range raw {
		b := &raw[i]
		// Only in-flight builds — a `build-state=done` label means it
		// already reached a terminal phase (succeeded/failed/cancelled).
		if b.Labels["kuso.sislelabs.com/build-state"] == "done" {
			continue
		}
		if b.Spec.Branch != branch {
			continue
		}
		if b.Spec.Repo == nil || kube.RepoIdentity(b.Spec.Repo.URL) != wantRepo {
			continue
		}
		if cerr := s.cancelBuild(ctx, project, b.Name, reason); cerr != nil {
			// Already-terminal races are expected and benign.
			if errors.Is(cerr, ErrInvalid) || errors.Is(cerr, ErrConflict) {
				continue
			}
			slog.Default().Warn("builds: cancel for ref", "build", b.Name, "branch", branch, "err", cerr)
			continue
		}
		n++
	}
	return n, nil
}

// CancelBranchBuilds cancels the service's in-flight builds of branch, for
// a deploy hook that reports the branch deleted: any git host, where
// CancelBuildsForRepoRef knows GitHub repos only. Preview builds are left
// to their pull request. Returns the number cancelled.
func (s *Service) CancelBranchBuilds(ctx context.Context, project, service, branch, reason string) (int, error) {
	if s.Kube == nil || branch == "" {
		return 0, nil
	}
	fqn := project + "-" + service
	raw, err := s.Kube.ListKusoBuildsByLabels(ctx, s.nsFor(ctx, project), map[string]string{
		kube.LabelProject: project, kube.LabelService: clampLabelValue(fqn),
	})
	if err != nil {
		return 0, fmt.Errorf("list builds for branch cancel: %w", err)
	}
	n := 0
	for i := range raw {
		b := &raw[i]
		if b.Labels[LabelBuildState] == BuildStateDone || b.Spec.Service != fqn || b.Spec.Branch != branch || b.Annotations[AnnPreviewEnv] != "" {
			continue
		}
		if cerr := s.cancelBuild(ctx, project, b.Name, reason); cerr != nil {
			if !errors.Is(cerr, ErrInvalid) && !errors.Is(cerr, ErrConflict) {
				slog.Default().Warn("builds: cancel for deleted branch", "build", b.Name, "branch", branch, "err", cerr)
			}
			continue
		}
		n++
	}
	return n, nil
}

// CancelPreviewBuilds cancels every in-flight build made for one of the
// named preview envs (AnnPreviewEnv). The PR-close path uses this instead
// of CancelBuildsForRepoRef: a PR's head branch name says nothing about which
// builds belong to the PR (a fork PR from `mallory:main` shares its head
// name with production), but the preview env a build was made for does.
func (s *Service) CancelPreviewBuilds(ctx context.Context, project string, previewEnvs []string, reason string) (int, error) {
	if s.Kube == nil || len(previewEnvs) == 0 {
		return 0, nil
	}
	ns := s.nsFor(ctx, project)
	raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return 0, fmt.Errorf("list builds for preview cancel: %w", err)
	}
	n := 0
	for i := range raw {
		b := &raw[i]
		if b.Labels["kuso.sislelabs.com/build-state"] == "done" {
			continue
		}
		target := b.Annotations[AnnPreviewEnv]
		if target == "" || !slices.Contains(previewEnvs, target) {
			continue
		}
		if cerr := s.cancelBuild(ctx, project, b.Name, reason); cerr != nil {
			if errors.Is(cerr, ErrInvalid) || errors.Is(cerr, ErrConflict) {
				continue
			}
			slog.Default().Warn("builds: cancel preview build", "build", b.Name, "env", target, "err", cerr)
			continue
		}
		n++
	}
	return n, nil
}

// RollbackOptions tunes a Rollback. Force skips the branch and provenance
// checks (a deliberate cross-branch rollback); Actor names who asked, for the
// notification card.
type RollbackOptions struct {
	Force bool
	Actor string
}

// Rollback re-points an env at a previous build's image tag. The
// build must be in phase=succeeded — rolling to a failed build would
// land a broken pod — and, unless opts.Force, be one promotion could have
// put there: built from the branch the env tracks, and not for a pull
// request or another environment. The branch name alone proves nothing: a
// fork's head branch can be called "main". envName is the env-group label ("production",
// "staging", "preview-pr-7") or the CR name; empty means production.
// Returns the patched env.
func (s *Service) Rollback(ctx context.Context, project, service, envName, buildName string, opts RollbackOptions) (*kube.KusoEnvironment, error) {
	ns := s.nsFor(ctx, project)
	// Resolve the build's image. Prefer the live CR; if retention has
	// GC'd it, fall back to the archived BuildRecord (whose image may
	// still exist in the registry within imageRetentionWindow). Either
	// path yields (repo, tag) for a SUCCEEDED build, or an error.
	var imageRepo, imageTag, buildRef string
	var holdExpired bool
	// fromCopy: a build of one of the service's env-group copies, which an
	// env of the service runs after a promotion from that copy's env.
	var fromCopy bool
	provenanceKnown := true
	b := &kube.KusoBuild{}
	bRaw, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).Get(ctx, buildName, metav1.GetOptions{})
	switch {
	case err == nil:
		if derr := runtime.DefaultUnstructuredConverter.FromUnstructured(bRaw.Object, b); derr != nil {
			return nil, fmt.Errorf("decode build: %w", derr)
		}
		if !buildOwnedBy(b, project, service) {
			if fromCopy, err = s.isCopyOf(ctx, project, service, strings.TrimPrefix(b.Spec.Service, project+"-")); err != nil {
				return nil, err
			}
			if b.Spec.Project != project || !fromCopy {
				return nil, fmt.Errorf("%w: build %s not found", ErrNotFound, buildName)
			}
		}
		// A hold-expired build is cancelled but its image is complete;
		// its own message points users here to deploy it.
		holdExpired = buildPhase(b) == "cancelled" && b.Annotations[annHoldExpired] != ""
		buildRef = b.Spec.Ref
		if buildPhase(b) != "succeeded" && !holdExpired {
			return nil, fmt.Errorf("%w: build %s is in phase %q, not succeeded — refuse to roll back to a non-succeeded build", ErrInvalid, buildName, buildPhase(b))
		}
		if b.Spec.Image == nil || b.Spec.Image.Tag == "" {
			return nil, fmt.Errorf("%w: build %s has no image to roll back to", ErrInvalid, buildName)
		}
		imageRepo, imageTag = b.Spec.Image.Repository, b.Spec.Image.Tag
	case apierrors.IsNotFound(err) && s.RecordLookup != nil:
		// CR gone — try the archive.
		rec, ok, lerr := s.RecordLookup.GetBuildImage(ctx, project, buildName)
		if lerr != nil {
			return nil, fmt.Errorf("get build record: %w", lerr)
		}
		// The lookup is keyed by project only, so a sibling's archived
		// build can't be rolled here.
		if ok && rec.Service != service {
			if fromCopy, err = s.isCopyOf(ctx, project, service, rec.Service); err != nil {
				return nil, err
			}
			ok = fromCopy
		}
		if !ok {
			return nil, fmt.Errorf("%w: build %s not found", ErrNotFound, buildName)
		}
		if rec.Phase != "succeeded" {
			return nil, fmt.Errorf("%w: build %s is in phase %q, not succeeded — refuse to roll back to a non-succeeded build", ErrInvalid, buildName, rec.Phase)
		}
		if rec.Tag == "" {
			return nil, fmt.Errorf("%w: build %s has no archived image to roll back to (image was pruned past the retention window)", ErrInvalid, buildName)
		}
		imageRepo, imageTag = rec.Repo, rec.Tag
		b.Spec.Project, b.Spec.Service, b.Spec.Branch = project, project+"-"+rec.Service, rec.Branch
		b.Annotations = map[string]string{AnnPreviewPR: rec.PreviewPR, AnnTargetEnv: rec.TargetEnv}
		if provenanceKnown = rec.PreviewEnv != nil; provenanceKnown {
			b.Annotations[AnnPreviewEnv] = *rec.PreviewEnv
		}
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("%w: build %s not found", ErrNotFound, buildName)
	default:
		return nil, fmt.Errorf("get build: %w", err)
	}
	// Only a handful of images per service survive the registry sweep, so
	// an older build can be gone. Rolling back to it left the old pod running behind an
	// ImagePullBackOff: the rollback silently never happened.
	if s.Images != nil && strings.HasPrefix(imageRepo, RegistryHost+"/") {
		dg, rerr := s.Images.ResolveTagDigest(ctx, strings.TrimPrefix(imageRepo, RegistryHost+"/"), imageTag)
		if rerr == nil && dg == "" {
			return nil, fmt.Errorf("%w: build %s's image %s is no longer in the registry (pruned by retention) — rebuild that commit instead", ErrInvalid, buildName, imageTag)
		}
	}
	cur, err := s.resolveEnv(ctx, ns, project, service, envName)
	if err != nil {
		return nil, err
	}
	envCRName := cur.Name
	group := envGroupName(cur, project+"-"+service)
	// A hold-expired build was never promoted anywhere, so its release
	// hook (migration) never ran. Patching spec.image directly would
	// roll pods onto code whose schema change was never applied.
	if holdExpired && shouldRunRelease(cur) {
		return nil, fmt.Errorf("%w: build %s was never promoted, so its release hook never ran on %s — redeploy the commit instead so the hook runs: `kuso build trigger %s %s --ref %s`",
			ErrInvalid, buildName, group, project, service, buildRef)
	}
	switch {
	case opts.Force:
	case fromCopy:
		// A copy's build goes back only where it already ran: that is what
		// "roll back" means, and it keeps new code behind a promotion.
		if ref := imageRepo + ":" + imageTag; !imagerelease.RanLive(cur, ref) && (cur.Spec.Image == nil || cur.Spec.Image.TagRef() != ref) {
			return nil, fmt.Errorf("%w: build %s was made for %s and never ran in %s; promote it from there instead",
				ErrInvalid, buildName, strings.TrimPrefix(b.Spec.Service, project+"-"), group)
		}
	default:
		if err := s.checkRollbackSource(ctx, project, service, b, cur, group, provenanceKnown); err != nil {
			return nil, err
		}
	}
	// Stamp promotedAt to *now* (not the build's createdAt) so a stray
	// concurrent auto-promote of an older build can't silently
	// overwrite the user's rollback decision — last-trigger-wins
	// would otherwise let a stale auto-promote shadow the manual
	// rollback if its build CR happened to have a newer createdAt.
	prevBuild := cur.Annotations[annPromotedBuild]
	now := time.Now().UTC().Format(time.RFC3339Nano)
	img := kube.KusoImage{Repository: imageRepo, Tag: imageTag}
	img.SetArchs(s.imageArchs(ctx, ns, &img))
	archs, err := json.Marshal(img.Archs)
	if err != nil {
		return nil, fmt.Errorf("encode image archs: %w", err)
	}
	patch := fmt.Sprintf(
		`{"spec":{"image":{"repository":%q,"tag":%q,"pullPolicy":"IfNotPresent","archs":%s,"archRef":%q},"pendingImage":null},"metadata":{"annotations":{%q:%q,%q:%q,%q:null,%q:null}}}`,
		imageRepo, imageTag, archs, img.ArchRef,
		annPromotedBuild, buildName,
		annPromotedAt, now,
		kube.AnnPendingBuild, kube.AnnPendingAt,
	)
	if _, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		Patch(ctx, envCRName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		return nil, fmt.Errorf("patch env %s: %w", envCRName, err)
	}
	envRaw, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).Get(ctx, envCRName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("re-read env: %w", err)
	}
	e, err := kube.DecodeEnvironment(envRaw)
	if err != nil {
		return nil, fmt.Errorf("decode rolled-back env %s: %w", envCRName, err)
	}
	// Crons inherit the production image; leaving them on the bad build
	// kept scheduled jobs running it until the next deploy.
	var behind []error
	if kube.IsProductionEnv(cur) {
		if cerr := s.repointCrons(ctx, ns, project, service, img, slog.Default()); cerr != nil {
			behind = append(behind, fmt.Errorf("crons: %w", cerr))
		}
	}
	if werr := s.rollbackFromServiceConsumers(ctx, ns, project, service, group, buildName, envCRName, img, b, opts.Force); werr != nil {
		behind = append(behind, werr)
	}
	s.emitRolledBack(project, service, group, buildName, prevBuild, imageTag, opts)
	if len(behind) > 0 {
		slog.WarnContext(ctx, "rollback: what follows the environment did not all move", "project", project, "service", service, "env", group, "err", errors.Join(behind...))
		return e, fmt.Errorf("%w: %w", ErrFollowersBehind, errors.Join(behind...))
	}
	return e, nil
}

// checkRollbackSource refuses a build promotion would not have put on env.
func (s *Service) checkRollbackSource(ctx context.Context, project, service string, b *kube.KusoBuild, env *kube.KusoEnvironment, group string, provenanceKnown bool) error {
	defaultBranch := s.defaultBranchOf(ctx, project, service)
	if !promotionBranchMatches(b.Spec.Branch, env.Spec.Branch, defaultBranch) {
		return fmt.Errorf("%w: the build is from branch %q but %s deploys %q — pass force to roll back across branches",
			ErrInvalid, b.Spec.Branch, group, envBranch(env, defaultBranch))
	}
	if !provenanceKnown {
		return fmt.Errorf("%w: kuso did not record whether this older build of branch %q came from a pull request — rebuild the commit, or pass force to roll back anyway",
			ErrInvalid, b.Spec.Branch)
	}
	if previewPromotionAllowed(b, env, true) {
		return nil
	}
	from := "a branch push"
	if p := b.Annotations[AnnPreviewEnv]; p != "" {
		from = "pull request preview " + p
	} else if t := b.Annotations[AnnTargetEnv]; t != "" {
		from = "environment " + t
	}
	return fmt.Errorf("%w: the build was made for %s (branch %q), not for %s — pass force to roll back to it anyway",
		ErrInvalid, from, b.Spec.Branch, group)
}

// rollbackFromServiceConsumers moves runtime=worker services that reuse
// this service's image (spec.fromService) onto the rolled-back image in
// the same env group. Without it a rollback left the workers on the bad
// build until the next deploy. The source env already rolled: what did
// not follow is returned, and rolling back again retries it.
func (s *Service) rollbackFromServiceConsumers(ctx context.Context, ns, project, service, group, buildName, source string, img kube.KusoImage, b *kube.KusoBuild, force bool) error {
	log := slog.Default()
	defaultBranch := s.defaultBranchIn(ctx, ns, project, project+"-"+service)
	workers, err := s.Kube.ListProjectServices(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list services for fromService consumers: %w", err)
	}
	img.PullPolicy = "IfNotPresent"
	var errs []error
	for i := range workers {
		w := &workers[i]
		if w.Spec.Project != project || w.Spec.FromService != service {
			continue
		}
		workerShort := strings.TrimPrefix(w.Name, project+"-")
		env, err := s.resolveEnv(ctx, ns, project, workerShort, group)
		if errors.Is(err, ErrNotFound) {
			continue // the worker doesn't run in this env group
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !force && (!previewPromotionAllowed(b, env, false) || !promotionBranchMatches(b.Spec.Branch, env.Spec.Branch, defaultBranch)) {
			log.Info("rollback: fromService consumer doesn't take this build", "env", env.Name, "build", buildName)
			continue
		}
		err = s.followSource(ctx, ns, env.Name, source, img, buildName)
		switch {
		case errors.Is(err, kube.ErrAbortRetry):
		case errors.Is(err, errEnvMovedOn):
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("worker %s: %w", env.Name, err))
			continue
		}
		if kube.IsProductionEnv(env) {
			if cerr := s.repointCrons(ctx, ns, project, workerShort, img, log); cerr != nil {
				errs = append(errs, fmt.Errorf("crons of %s: %w", workerShort, cerr))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Service) emitRolledBack(project, service, group, buildName, prevBuild, imageTag string, opts RollbackOptions) {
	if s.Notifier == nil {
		return
	}
	who := opts.Actor
	if who == "" {
		who = "someone"
	}
	// Plain prose: a phone's push shows the description verbatim. The
	// image tag names the same build, so it's left out.
	desc := fmt.Sprintf("%s rolled %s back to %s.", who, group, buildLabel(buildName))
	if prevBuild != "" {
		desc += fmt.Sprintf("\nPreviously live: %s.", buildLabel(prevBuild))
	}
	if opts.Force {
		desc += "\nForced across branches."
	}
	targets := []buildTarget{{Env: group}}
	s.Notifier.Emit(EventEnvelope{
		Type:        eventDeployRolledBack,
		Title:       fmt.Sprintf("↩ Rolled back · %s/%s → %s", project, service, group),
		Description: desc,
		Body:        desc,
		Project:     project,
		Service:     service,
		Env:         group,
		URL:         withEnvParam(buildEventURL(project, service), targets),
		Severity:    "warn",
	})
}
