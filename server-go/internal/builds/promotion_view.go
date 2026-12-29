package builds

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/rollout"
)

// Exported annotation keys the build-summary API reads.
const (
	AnnReleaseJob     = annReleaseJob
	AnnReleaseLogTail = annReleaseLogTail
)

// PromotionIndex answers "where is this build live, and why isn't it"
// for one service's builds, from a single env list.
type PromotionIndex struct {
	envs          []kube.KusoEnvironment
	fqn           string
	defaultBranch string
	live          map[string][]string
	serving       []envServing
}

// envServing is what one env's ready pods run.
type envServing struct {
	group, promoted string
	// idle: no pods at all (asleep, stopped), so the promoted build is
	// what the env would run.
	idle bool
	// current: a ready pod runs the env's own image.
	current bool
	// tags of ready pods running another image.
	otherTags map[string]bool
}

// PromotionIndex reads project/service's envs once. A build is live on
// an env when that env's promoted-build annotation names it — the stamp
// promotion and rollback write — not when image tags happen to match.
func (s *Service) PromotionIndex(ctx context.Context, project, service string) (*PromotionIndex, error) {
	ns := s.nsFor(ctx, project)
	envs, err := s.serviceEnvs(ctx, ns, project, service)
	if err != nil {
		return nil, err
	}
	fqn := project + "-" + service
	x := &PromotionIndex{envs: envs, fqn: fqn, defaultBranch: s.defaultBranchOf(ctx, project, service), live: map[string][]string{}}
	for i := range envs {
		if b := envs[i].Annotations[annPromotedBuild]; b != "" {
			x.live[b] = append(x.live[b], envGroupName(&envs[i], fqn))
		}
		if pods, ok := s.Kube.Cache.ListPodsByInstance(ns, envs[i].Name); ok {
			x.serving = append(x.serving, servingOf(&envs[i], envGroupName(&envs[i], fqn), pods))
		}
	}
	return x, nil
}

func servingOf(e *kube.KusoEnvironment, group string, pods []*corev1.Pod) envServing {
	out := envServing{group: group, promoted: e.Annotations[annPromotedBuild], idle: true, otherTags: map[string]bool{}}
	want := ""
	if e.Spec.Image != nil {
		want = e.Spec.Image.Ref()
	}
	for _, p := range pods {
		// The hash label leaves out release-hook and other Job pods.
		if p == nil || p.DeletionTimestamp != nil || p.Labels["pod-template-hash"] == "" ||
			p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		out.idle = false
		ready := slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		})
		if !ready {
			continue
		}
		img := rollout.AppImage(&p.Spec)
		if img == want {
			out.current = true
			continue
		}
		ref, _, _ := strings.Cut(img, "@")
		if tag := rollout.ImageTag(ref); tag != "" {
			out.otherTags[tag] = true
		}
	}
	return out
}

// ServingEnvs lists the env groups whose ready pods run each build, keyed
// by build name. builds is newest first. nil when no pod information is
// available. Unlike LiveEnvs, a promotion whose pods never became ready
// doesn't count, and the build still serving in its place does.
func (x *PromotionIndex) ServingEnvs(builds []BuildTag) map[string][]string {
	if x == nil || len(x.serving) == 0 {
		return nil
	}
	out := map[string][]string{}
	for _, e := range x.serving {
		if e.promoted != "" && (e.idle || e.current) {
			out[e.promoted] = append(out[e.promoted], e.group)
		}
		for tag := range e.otherTags {
			i := slices.IndexFunc(builds, func(b BuildTag) bool { return b.Tag == tag && b.Name != e.promoted && b.Succeeded })
			if i >= 0 {
				out[builds[i].Name] = append(out[builds[i].Name], e.group)
			}
		}
	}
	for _, groups := range out {
		sort.Strings(groups)
	}
	return out
}

// BuildTag is the part of a build ServingEnvs matches pods against.
type BuildTag struct {
	Name, Tag string
	Succeeded bool
}

// LiveEnvs lists the env groups currently running build (nil when none).
func (x *PromotionIndex) LiveEnvs(build string) []string {
	if x == nil {
		return nil
	}
	return x.live[build]
}

// NotPromotedReason explains why a green build of branch reached no env,
// or "" when some env tracks the branch (it was promoted, or superseded).
func (x *PromotionIndex) NotPromotedReason(branch string) string {
	if x == nil {
		return ""
	}
	for i := range x.envs {
		if promotionBranchMatches(branch, x.envs[i].Spec.Branch, x.defaultBranch) {
			return ""
		}
	}
	return fmt.Sprintf("no environment deploys branch %q", branch)
}

// WaitingFor names what a not-yet-started build is waiting on beyond the
// build queue (or, once built, for a new addon or its release hook to start), or "".
func WaitingFor(b *kube.KusoBuild) string {
	if b == nil {
		return ""
	}
	if b.Annotations[annCIGate] == ciGateWaiting {
		return "GitHub CI checks"
	}
	switch buildPhase(b) {
	case "succeeded", "failed", "cancelled", "release-failed":
		return ""
	}
	if a := b.Annotations[annAddonWait]; a != "" {
		return a + " to start"
	}
	if w := b.Annotations[annReleaseWait]; w != "" {
		return "the release hook to start (" + w + ")"
	}
	return ""
}

// LiveBuildNames lists the builds currently promoted on any env in the
// given namespaces, sorted and deduplicated. The daily build-log prune
// keeps these whatever their age.
func (s *Service) LiveBuildNames(ctx context.Context, namespaces []string) ([]string, error) {
	seen := map[string]bool{}
	for _, ns := range namespaces {
		envs, err := s.Kube.ListKusoEnvironments(ctx, ns)
		if err != nil {
			return nil, fmt.Errorf("list envs in %s: %w", ns, err)
		}
		for i := range envs {
			if b := envs[i].Annotations[annPromotedBuild]; b != "" {
				seen[b] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for b := range seen {
		out = append(out, b)
	}
	sort.Strings(out)
	return out, nil
}

// annGroupSource names the service an env-group copy was made from.
const annGroupSource = "kuso.sislelabs.com/env-group-source-service"

// ServiceRepo is the registry repository a service's builds push to.
func ServiceRepo(project, service string) string {
	return fmt.Sprintf("%s/%s/%s", RegistryHost, project, service)
}

// builtAs is the short service name b's image was pushed under. A rename
// gives the build the new name and leaves the image where it is.
func builtAs(b *kube.KusoBuild) string {
	if b.Spec.Image != nil {
		if as, ok := strings.CutPrefix(b.Spec.Image.Repository, ServiceRepo(b.Spec.Project, "")); ok && as != "" {
			return as
		}
	}
	return strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
}

// Copies lists the short names of the service's env-group copies
// ("web-staging" for "web"). Promoting from one deploys a build of the copy.
func (s *Service) Copies(ctx context.Context, project, service string) ([]string, error) {
	svcs, err := s.Kube.ListProjectServices(ctx, s.nsFor(ctx, project), project)
	if err != nil {
		return nil, fmt.Errorf("list services of %s: %w", project, err)
	}
	source := kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: project + "-" + service}}
	if i := slices.IndexFunc(svcs, func(v kube.KusoService) bool { return v.Name == source.Name }); i >= 0 {
		source = svcs[i]
	}
	var out []string
	for i := range svcs {
		if svcs[i].Spec.Project == project && kube.IsEnvGroupCopyOf(&svcs[i], &source) {
			out = append(out, strings.TrimPrefix(svcs[i].Name, project+"-"))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Served reports whether an env of the service runs repo:tag, or once ran
// it fully rolled out.
func (x *PromotionIndex) Served(repo, tag string) bool {
	if x == nil || repo == "" || tag == "" {
		return false
	}
	ref := repo + ":" + tag
	return slices.ContainsFunc(x.envs, func(e kube.KusoEnvironment) bool {
		return e.Spec.Image != nil && e.Spec.Image.TagRef() == ref || imagerelease.RanLive(&e, ref)
	})
}
