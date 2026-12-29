package buildcontroller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/buildkit"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
)

// noBuilderError: no node with the CPU the service runs on has a build
// daemon, so no build of it can succeed until the cluster changes.
type noBuilderError struct{ msg string }

func (e *noBuilderError) Error() string { return e.msg }

// buildArchs lists the architectures b may be built for, the one to try
// first in front. BuildKit builds for the daemon's own CPU, so this decides
// which daemon gets the build. nil on a cluster with one architecture, or
// when the nodes can't be read.
//
// First comes what the environment runs now: its volumes and its users'
// native dependencies are there. A service that never ran follows the
// control-plane node, so adding a worker of another CPU moves nothing until
// a placement asks for it.
func (s *Service) buildArchs(ctx context.Context, b *kube.KusoBuild) ([]string, error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, nil
	}
	nodes, err := s.Kube.ListNodesOrLive(ctx)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	if len(placement.ClusterArchs(nodes)) < 2 {
		return nil, nil
	}
	envs, err := s.targetEnvs(ctx, b)
	if err != nil {
		return nil, err
	}
	ok := placement.Archs(nil, nodes)
	for i := range envs {
		allowed := placement.Archs(envs[i].Spec.Placement, nodes)
		both := slices.DeleteFunc(slices.Clone(ok), func(a string) bool { return !slices.Contains(allowed, a) })
		// Environments on different CPUs can't share one image; the first
		// one (production) decides and the others say why they don't start.
		if len(both) > 0 || i == 0 {
			ok = both
		}
	}
	if len(envs) > 0 {
		if cur := s.envArch(&envs[0], nodes); cur != "" && slices.Contains(ok, cur) {
			if len(envs[0].Spec.Volumes) > 0 {
				return []string{cur}, nil
			}
			return preferArch(ok, cur), nil
		}
	}
	for i := range nodes {
		if _, cp := nodes[i].Labels["node-role.kubernetes.io/control-plane"]; cp {
			return preferArch(ok, placement.NodeArch(&nodes[i])), nil
		}
	}
	return ok, nil
}

func preferArch(archs []string, first string) []string {
	if !slices.Contains(archs, first) {
		return archs
	}
	return append([]string{first}, slices.DeleteFunc(slices.Clone(archs), func(a string) bool { return a == first })...)
}

// targetEnvs are the environments b deploys to, production first.
func (s *Service) targetEnvs(ctx context.Context, b *kube.KusoBuild) ([]kube.KusoEnvironment, error) {
	list, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, b.Namespace, map[string]string{kube.LabelProject: b.Spec.Project})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	home := s.Namespace
	if home == "" {
		home = "kuso"
	}
	proj, err := s.Kube.GetKusoProject(ctx, home, b.Spec.Project)
	if err != nil {
		proj = nil
	}
	svc, err := s.Kube.GetKusoService(ctx, b.Namespace, b.Spec.Service)
	if err != nil {
		svc = nil
	}
	branch := builds.EffectiveDefaultBranch(proj, svc)
	out := slices.DeleteFunc(list, func(e kube.KusoEnvironment) bool { return !builds.DeploysTo(b, &e, branch) })
	slices.SortStableFunc(out, func(x, y kube.KusoEnvironment) int {
		px, py := kube.IsProductionEnv(&x), kube.IsProductionEnv(&y)
		switch {
		case px && !py:
			return -1
		case py && !px:
			return 1
		}
		return strings.Compare(x.Name, y.Name)
	})
	return out, nil
}

// envArch is the architecture e runs on now: its image's, or for an image
// deployed before kuso recorded that, the node of a Ready pod.
func (s *Service) envArch(e *kube.KusoEnvironment, nodes []corev1.Node) string {
	if a := e.Spec.Image.RunsOn(); len(a) == 1 {
		return a[0]
	}
	pods, _ := s.Cache.ListPodsByInstance(e.Namespace, e.Name)
	for _, p := range pods {
		if !podIsReady(p) {
			continue
		}
		for i := range nodes {
			if nodes[i].Name == p.Spec.NodeName {
				return placement.NodeArch(&nodes[i])
			}
		}
	}
	return ""
}

func podIsReady(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// pickDaemon chooses the project's daemon among those of the first
// architecture in archs that has one. all are the daemon pods, Ready or not.
func pickDaemon(b *kube.KusoBuild, archs []string, ready []buildkit.Daemon, all []*corev1.Pod, nodes map[string]string) (buildkit.Daemon, bool, error) {
	if len(archs) == 0 {
		d, ok := buildkit.Pick(b.Spec.Project, ready)
		return d, ok, nil
	}
	for _, a := range archs {
		if d, ok := buildkit.Pick(b.Spec.Project, slices.DeleteFunc(slices.Clone(ready), func(d buildkit.Daemon) bool { return nodes[d.Node] != a })); ok {
			return d, true, nil
		}
		if slices.ContainsFunc(all, func(p *corev1.Pod) bool { return nodes[p.Spec.NodeName] == a }) {
			return buildkit.Daemon{}, false, fmt.Errorf("the %s build daemon isn't ready", a)
		}
	}
	want := strings.Join(archs, " or ")
	return buildkit.Daemon{}, false, &noBuilderError{fmt.Sprintf(
		"%s runs on %s nodes, and no %s node runs a build daemon. An image is built for the CPU of the node it is built on. Let one build with `kuso node label set <node> build-daemon=on`, or change where the service runs.",
		strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-"), want, want)}
}

// sameArch: b and src would be built for the same CPU, so one image serves
// both.
func (s *Service) sameArch(ctx context.Context, b, src *kube.KusoBuild) bool {
	want, err := s.buildArchs(ctx, b)
	if err != nil {
		return false
	}
	if len(want) == 0 {
		return true
	}
	have, err := s.buildArchs(ctx, src)
	return err == nil && len(have) > 0 && have[0] == want[0]
}
