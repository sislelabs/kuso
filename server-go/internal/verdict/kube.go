package verdict

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/rollout"
)

// KubeCluster reads environments, their services and Deployments from the
// informer cache. It needs nothing the server can't already read.
type KubeCluster struct{ Kube *kube.Client }

func (k KubeCluster) Envs(ctx context.Context) ([]Env, error) {
	services, err := k.Kube.ListKusoServicesByLabels(ctx, "", nil)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	svcByKey := map[string]*kube.KusoService{}
	for i := range services {
		svcByKey[services[i].Namespace+"/"+services[i].Name] = &services[i]
	}
	envs, err := k.Kube.ListKusoEnvironments(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	out := make([]Env, 0, len(envs))
	for i := range envs {
		e := &envs[i]
		if e.Spec.Stopped || e.Spec.Image == nil || e.Spec.Image.Repository == "" {
			continue
		}
		dep, ok := k.Kube.Cache.GetDeployment(e.Namespace, e.Name)
		if !ok || dep == nil {
			continue
		}
		svc := svcByKey[e.Namespace+"/"+e.Spec.Service]
		view := EnvOf(e, svc, rollout.CompletedAt(dep), desired(dep.Spec.Replicas))
		view.ReplicaSet = rollout.CurrentReplicaSet(dep)
		out = append(out, view)
	}
	return out, nil
}

func desired(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}

// EnvOf is the watcher's view of an env CR, its service (nil when gone)
// and its Deployment's rollout.
func EnvOf(e *kube.KusoEnvironment, svc *kube.KusoService, servingSince time.Time, replicas int32) Env {
	project := e.Spec.Project
	if project == "" {
		project = e.Labels[kube.LabelProject]
	}
	out := Env{
		Namespace: e.Namespace, Name: e.Name, Project: project,
		Service: kube.ServiceShort(project, e.Spec.Service), ServiceFQN: e.Spec.Service,
		Group:        e.Labels[kube.LabelEnv],
		Preview:      e.Spec.Kind == "preview" || e.Spec.PullRequest != nil,
		Worker:       e.Spec.Runtime == "worker",
		Build:        e.Annotations[kube.AnnPromotedBuild],
		Image:        e.Spec.Image.TagRef(),
		ServingSince: servingSince, Desired: replicas,
		ReleaseHook: e.Spec.Release != nil && len(e.Spec.Release.Command) > 0,
	}
	if out.Group == "" {
		out.Group = "production"
	}
	if e.Spec.PullRequest != nil {
		out.PRNumber = e.Spec.PullRequest.Number
		out.HeadRef = e.Spec.PullRequest.HeadRef
	}
	out.Host = e.Spec.Host
	if t, err := time.Parse(time.RFC3339Nano, e.Annotations[kube.AnnPromotedAt]); err == nil {
		out.PromotedAt = t
	}
	if svc != nil {
		out.Verify = svc.Spec.Verify
		out.Worker = out.Worker || svc.Spec.Runtime == "worker"
	}
	return out
}

func (k KubeCluster) PodHealth(_ context.Context, namespace, env string, since time.Time) (Health, bool) {
	pods, ok := k.Kube.Cache.ListPodsByInstance(namespace, env)
	if !ok {
		return Health{}, false
	}
	nodes, _ := k.Kube.Cache.ListNodes()
	return PodHealth(pods, nodes, since), true
}

// Health is what an env's pods say about a version since it began serving.
type Health struct {
	// Restarts counts containers that restarted, NotReady pods that
	// stopped being ready.
	Restarts, NotReady int
	// NodeRestarted: a node running one of the pods went away meanwhile.
	// Restarts and NotReady leave out what that explains.
	NodeRestarted bool
}

// PodHealth reads the env's serving pods, Job pods and pods on their way
// out left aside.
func PodHealth(pods []*corev1.Pod, nodes []*corev1.Node, since time.Time) Health {
	var h Health
	outages := nodeOutages(pods, nodes, since)
	for _, p := range pods {
		if p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.LastTerminationState.Terminated; t != nil && !t.FinishedAt.Time.Before(since) {
				if back, out := outages[p.Spec.NodeName]; out && nodeCaused(t, back) {
					h.NodeRestarted = true
				} else {
					h.Restarts++
				}
			}
		}
		if p.CreationTimestamp.Time.Before(since) && !ready(p) {
			if _, out := outages[p.Spec.NodeName]; out {
				h.NodeRestarted = true
			} else {
				h.NotReady++
			}
		}
	}
	return h
}

// nodeOutages maps each node that went away after since to when it was
// back: its Ready condition changed, or the container runtime lost track
// of a container on it (a restart too short for the condition to change).
func nodeOutages(pods []*corev1.Pod, nodes []*corev1.Node, since time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for _, n := range nodes {
		// A node that joined after since has just become ready for the first time.
		if !n.CreationTimestamp.Time.Before(since) {
			continue
		}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && !c.LastTransitionTime.Time.Before(since) {
				out[n.Name] = c.LastTransitionTime.Time
			}
		}
	}
	for _, p := range pods {
		if p == nil {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			t := cs.LastTerminationState.Terminated
			if t == nil || !lost(t) || t.FinishedAt.Time.Before(since) {
				continue
			}
			if at, ok := out[p.Spec.NodeName]; !ok || t.FinishedAt.Time.Before(at) {
				out[p.Spec.NodeName] = t.FinishedAt.Time
			}
		}
	}
	return out
}

// lost reports a container the runtime or the kubelet lost track of; no
// process ends that way.
func lost(t *corev1.ContainerStateTerminated) bool {
	return t.Reason == failures.ReasonContainerLost || t.Reason == "ContainerStatusUnknown"
}

// nodeSettle is how long after a node came back what an app needs may still
// be starting. A crash after that is the app's own.
const nodeSettle = 5 * time.Minute

// nodeCaused reports whether a container on a node that was back at back
// ended because of the outage: it was lost, stopped by a signal on the way
// down, or failed within nodeSettle of the node coming back. Running out of
// memory is always the app's own.
func nodeCaused(t *corev1.ContainerStateTerminated, back time.Time) bool {
	switch {
	case t.Reason == "OOMKilled":
		return false
	case lost(t):
		return true
	case !t.FinishedAt.Time.Before(back):
		return t.FinishedAt.Time.Before(back.Add(nodeSettle))
	}
	return t.ExitCode == 0 || t.ExitCode == 137 || t.ExitCode == 143
}

func ready(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
