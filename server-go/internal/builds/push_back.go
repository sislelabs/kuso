package builds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// annRepushedAt is when a push last moved the branch back to this finished
// build's commit. The newest of these and the trigger times is what the
// branch was last asked to run, so a redelivery of that push does nothing.
const annRepushedAt = "kuso.sislelabs.com/build-repushed-at"

// pushBack handles a push of a commit that already has a build: a branch
// force-pushed back to an earlier commit, a redelivery, or a late one.
//
// If sha is where the branch is now and another commit was pushed after it,
// every env on the branch goes back to sha's image and that build is
// returned; without a usable image the returned ref names a new build of
// sha. Everything else is conflict: nothing to do.
func (s *Service) pushBack(ctx context.Context, ns, project, service, sha, branch, defaultBranch string, headSHA func() string, actor string, conflict error) (*kube.KusoBuild, string, error) {
	builds, err := s.branchPushBuilds(ctx, ns, project, service, branch)
	if err != nil {
		return nil, "", err
	}
	var newest, image *kube.KusoBuild
	contested := false
	for i := range builds {
		b := &builds[i]
		if !choseCommit(b) && (newest == nil || askedAt(newest).Before(askedAt(b))) {
			newest = b
		}
		active := b.Labels[LabelBuildState] != BuildStateDone && !b.Spec.Done
		if b.Spec.Ref != sha {
			contested = contested || active
			continue
		}
		if buildPhase(b) == "succeeded" && b.Spec.Image != nil && b.Spec.Image.Tag != "" && (image == nil || queuedBefore(image, b)) {
			image = b
		}
	}
	if newest == nil || newest.Spec.Ref == sha {
		return nil, "", conflict
	}
	all, err := s.serviceEnvs(ctx, ns, project, service)
	if err != nil {
		return nil, "", err
	}
	var envs []kube.KusoEnvironment
	for i := range all {
		if all[i].Spec.Kind != "preview" && promotionBranchMatches(branch, all[i].Spec.Branch, defaultBranch) {
			envs = append(envs, all[i])
		}
	}
	if len(envs) == 0 {
		return nil, "", conflict
	}
	switch head := headSHA(); head {
	case sha:
	case "":
		return nil, "", fmt.Errorf("%s was built before, and the current head of branch %s could not be read to tell whether the branch moved back to it", shortRef(sha), branch)
	default:
		return nil, "", fmt.Errorf("%w: branch %s is at %s by now, not %s", ErrConflict, branch, shortRef(head), shortRef(sha))
	}
	log := slog.Default().With("project", project, "service", service, "branch", branch, "ref", shortRef(sha))
	if image != nil {
		err := s.redeployPushed(ctx, ns, project, service, image, envs, contested, actor)
		if err == nil {
			log.Info("push moved the branch back to a built commit: redeployed its image", "build", image.Name)
			return image, "", nil
		}
		if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrNotFound) {
			return nil, "", fmt.Errorf("put branch %s back on build %s: %w", branch, image.Name, err)
		}
		log.Info("push moved the branch back to a built commit whose image can't be deployed: building it again", "build", image.Name, "why", err)
	}
	// Named after the build it replaces, so two replicas handling the same
	// push create one build.
	sum := sha256.Sum256([]byte(newest.Name + "\x00" + askedAt(newest).Format(time.RFC3339Nano)))
	ref := sha[:12] + "-p" + hex.EncodeToString(sum[:])[:8]
	if s.registryTagTaken(ctx, project, service, ref) {
		ref = sha[:12] + "-" + strconv.FormatInt(time.Now().UnixMilli(), 36)
	}
	return nil, ref, nil
}

// redeployPushed puts envs on b's image the way a rollback does. contested
// means a build of another commit is still running: rolling back even an env
// already on the image dates the deploy, which makes that build lose.
func (s *Service) redeployPushed(ctx context.Context, ns, project, service string, b *kube.KusoBuild, envs []kube.KusoEnvironment, contested bool, actor string) error {
	for i := range envs {
		e := &envs[i]
		serving := e.Spec.PendingImage == nil && e.Spec.Image != nil && e.Spec.Image.TagRef() == b.Spec.Image.TagRef()
		if serving && !contested {
			// An earlier delivery may have moved the env but not what follows it.
			if err := s.FollowImage(ctx, e, *b.Spec.Image, b.Name); err != nil {
				return fmt.Errorf("%w: %w", ErrFollowersBehind, err)
			}
			continue
		}
		if _, err := s.Rollback(ctx, project, service, e.Name, b.Name, RollbackOptions{Actor: actor}); err != nil {
			return err
		}
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, annRepushedAt, time.Now().UTC().Format(time.RFC3339Nano))
	if _, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("mark build %s as pushed again: %w", b.Name, err)
	}
	return nil
}

// branchPushBuilds lists, live, the service's builds of known commits that
// were made for branch itself rather than for a preview or one named env.
func (s *Service) branchPushBuilds(ctx context.Context, ns, project, service, branch string) ([]kube.KusoBuild, error) {
	fqn := project + "-" + service
	raw, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project, kube.LabelService: clampLabelValue(fqn)}),
	})
	if err != nil {
		return nil, fmt.Errorf("list builds of branch %s: %w", branch, err)
	}
	var out []kube.KusoBuild
	for i := range raw.Items {
		var b kube.KusoBuild
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Items[i].Object, &b); err != nil {
			return nil, fmt.Errorf("decode build %s: %w", raw.Items[i].GetName(), err)
		}
		if b.Spec.Service != fqn || b.Spec.Branch != branch || b.Spec.DryRun || !shaRE.MatchString(b.Spec.Ref) ||
			b.Annotations[AnnPreviewEnv] != "" || b.Annotations[AnnTargetEnv] != "" {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

// choseCommit: someone deployed this commit by naming it, which says nothing
// of where the branch is. A redelivered push must not undo that.
func choseCommit(b *kube.KusoBuild) bool {
	by := b.Annotations[annTriggerSource]
	return (by == "user" || by == "api") && b.Annotations[annRefFromBranch] != "true"
}

// askedAt is when a push or a person last asked for this build's commit.
func askedAt(b *kube.KusoBuild) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, buildTriggerTimestamp(b))
	if again, err := time.Parse(time.RFC3339Nano, b.Annotations[annRepushedAt]); err == nil && again.After(at) {
		return again
	}
	return at
}
