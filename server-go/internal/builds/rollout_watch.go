package builds

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/podreason"
	"kuso/server/internal/rollout"
)

// "Deployed" is said when the new version serves, not when it was promoted.
// A promoted build carries labelRolloutWatch until its rollout is decided;
// the poller reads it each tick, so a restart in between loses nothing.

const (
	labelRolloutWatch = "kuso.sislelabs.com/rollout-watch"
	// rolloutPending: nothing was said yet.
	rolloutPending = "pending"
	// rolloutReported: "not serving" went out; a "Deployed" corrects it if
	// the version serves after all.
	rolloutReported = "reported"

	// rolloutStable is how long the new pods stay ready first: an app that
	// dies seconds after it starts has not been deployed.
	rolloutStable = 30 * time.Second
	// rolloutCacheGrace: the informer may not have the promotion yet.
	rolloutCacheGrace = 15 * time.Second
	// rolloutPatience ends the wait for pods that neither serve nor fail.
	rolloutPatience = 10 * time.Minute
	// rolloutCorrection is how long a reported one may still recover.
	rolloutCorrection = time.Hour
)

type rolloutVerdict int

const (
	rolloutWaiting rolloutVerdict = iota
	rolloutServing
	rolloutFailing
)

func (p *Poller) instancePods(ns, env string) ([]*corev1.Pod, bool) {
	if p.podsByInstance != nil {
		return p.podsByInstance(ns, env)
	}
	return p.Svc.Kube.Cache.ListPodsByInstance(ns, env)
}

// watchesRollouts: without pod information the promotion is all there is to
// report.
func (p *Poller) watchesRollouts(ns string) bool {
	if p.Notifier == nil || p.Svc == nil || p.Svc.Kube == nil {
		return false
	}
	_, ok := p.instancePods(ns, "")
	return ok
}

// watchRollouts decides the promoted builds of ns that nothing was said
// about yet.
func (p *Poller) watchRollouts(ctx context.Context, ns string) {
	list, err := p.Svc.Kube.ListKusoBuildsFiltered(ctx, ns, labelRolloutWatch, nil)
	if err != nil {
		p.logger().Warn("rollout watch: list", "ns", ns, "err", err)
		return
	}
	if len(list) == 0 {
		return
	}
	for i := range list {
		if err := p.watchRollout(ctx, ns, &list[i], time.Now()); err != nil {
			p.logger().Warn("rollout watch", "build", list[i].Name, "err", err)
		}
	}
}

func (p *Poller) watchRollout(ctx context.Context, ns string, b *kube.KusoBuild, now time.Time) error {
	done, err := time.Parse(time.RFC3339, b.Annotations[annCompletedAt])
	if err != nil {
		return p.endRolloutWatch(ctx, ns, b)
	}
	age := now.Sub(done)
	if age < rolloutCacheGrace {
		return nil
	}
	short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
	envs, err := p.Svc.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: b.Spec.Project, kube.LabelService: short,
	})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	verdict, reason, promoted := rolloutServing, "", 0
	for i := range envs {
		if envs[i].Annotations[annPromotedBuild] != b.Name || (envs[i].Spec.Service != "" && envs[i].Spec.Service != b.Spec.Service) {
			continue
		}
		pods, ok := p.instancePods(ns, envs[i].Name)
		if !ok {
			return nil
		}
		promoted++
		v, why := rolloutOf(&envs[i], pods, now)
		if v == rolloutWaiting && age >= rolloutPatience {
			v = rolloutFailing
			if why == "" {
				why = "no pod of the new version serves after " + rolloutPatience.String()
			}
		}
		switch {
		case v == rolloutFailing:
			verdict, reason = v, why
		case v == rolloutWaiting && verdict == rolloutServing:
			verdict = v
		}
	}
	reported := b.Labels[labelRolloutWatch] == rolloutReported
	switch {
	case promoted == 0:
		// A later build or a rollback took its place.
		if !reported {
			p.noteWaveMember(ctx, ns, b, p.waveResultFor(ctx, ns, b, "superseded", false))
		}
		return p.endRolloutWatch(ctx, ns, b)
	case verdict == rolloutServing:
		// The label goes first: a card lost to a crash beats one per tick.
		if err := p.endRolloutWatch(ctx, ns, b); err != nil {
			return err
		}
		b.Labels[labelRolloutWatch] = ""
		if reported || !p.noteWaveMember(ctx, ns, b, p.waveResultFor(ctx, ns, b, "succeeded", false)) {
			p.emitRollout(ctx, ns, b, "")
		}
	case verdict == rolloutFailing && !reported:
		if err := p.setRolloutWatch(ctx, ns, b, rolloutReported); err != nil {
			return err
		}
		b.Labels[labelRolloutWatch] = rolloutReported
		p.emitRollout(ctx, ns, b, reason)
		p.noteWaveMember(ctx, ns, b, p.waveResultFor(ctx, ns, b, "not-serving", false))
	case reported && age > rolloutCorrection:
		return p.endRolloutWatch(ctx, ns, b)
	}
	return nil
}

// rolloutOf judges one env by its pods running the env's own image.
func rolloutOf(e *kube.KusoEnvironment, pods []*corev1.Pod, now time.Time) (rolloutVerdict, string) {
	if e.Spec.Stopped || (e.Spec.ReplicaCount != nil && *e.Spec.ReplicaCount == 0) {
		return rolloutServing, "" // asleep or stopped: starts with this version
	}
	want := ""
	if e.Spec.Image != nil {
		want = e.Spec.Image.Ref()
	}
	var current []*corev1.Pod
	for _, pod := range pods {
		if pod != nil && pod.DeletionTimestamp == nil && pod.Labels["pod-template-hash"] != "" && rollout.AppImage(&pod.Spec) == want {
			current = append(current, pod)
		}
	}
	if len(current) == 0 {
		return rolloutWaiting, "its pods still run another version; is kuso-operator running?"
	}
	stable := slices.ContainsFunc(current, func(pod *corev1.Pod) bool {
		return slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue && now.Sub(c.LastTransitionTime.Time) >= rolloutStable
		})
	})
	if stable {
		return rolloutServing, ""
	}
	if is := podreason.Worst(current, now); is != nil {
		return rolloutFailing, is.Summary
	}
	for _, pod := range current {
		for _, cs := range pod.Status.ContainerStatuses {
			if t := cs.LastTerminationState.Terminated; t != nil && cs.RestartCount > 1 {
				return rolloutFailing, fmt.Sprintf("the new version keeps exiting (code %d)", t.ExitCode)
			}
		}
	}
	return rolloutWaiting, ""
}

// emitRollout posts the one card of a rollout; failure "" means it serves.
func (p *Poller) emitRollout(ctx context.Context, ns string, b *kube.KusoBuild, failure string) {
	short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
	targets := lookupBuildTargets(ctx, p.Svc.Kube, ns, p.Svc.Namespace, b)
	title, desc, fields := buildRichCard(b, serviceDisplayLabel(ctx, p.Svc.Kube, ns, b.Spec.Service, short), "succeeded", "", targets)
	ev := EventEnvelope{
		Type: eventBuildSucceeded, Title: title, Description: desc, Project: b.Spec.Project, Service: short,
		Env: singleTargetEnv(targets), URL: withEnvParam(buildEventURL(b.Spec.Project, short), targets), Severity: "info",
		DurationMs: buildDurationMs(b), Fields: fields, Links: buildCardLinks(b.Spec.Project, short, "succeeded", targets, nil),
	}
	if failure != "" {
		ev.Type, ev.Severity = eventBuildFailed, buildSeverity(targets)
		ev.Title = strings.Replace(title, "✓ Deployed", "✗ Not serving", 1)
		ev.Description = "The build was promoted, but the new version doesn't serve: " + failure
	}
	p.Notifier.Emit(ev)
}

func (p *Poller) endRolloutWatch(ctx context.Context, ns string, b *kube.KusoBuild) error {
	return p.setRolloutWatch(ctx, ns, b, "")
}

func (p *Poller) setRolloutWatch(ctx context.Context, ns string, b *kube.KusoBuild, state string) error {
	val := "null"
	if state != "" {
		val = fmt.Sprintf("%q", state)
	}
	patch := fmt.Appendf(nil, `{"metadata":{"labels":{%q:%s}}}`, labelRolloutWatch, val)
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("mark rollout: %w", err)
	}
	return nil
}
