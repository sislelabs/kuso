package verdict

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
		out = append(out, EnvOf(e, svc, rollout.CompletedAt(dep), desired(dep.Spec.Replicas)))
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

func (k KubeCluster) PodHealth(_ context.Context, namespace, env string, since time.Time) (restarts, notReady int, ok bool) {
	pods, ok := k.Kube.Cache.ListPodsByInstance(namespace, env)
	if !ok {
		return 0, 0, false
	}
	restarts, notReady = PodHealth(pods, since)
	return restarts, notReady, true
}

// PodHealth counts, among the env's serving pods (Job pods and pods on
// their way out left aside), containers that restarted after since and
// pods created before since that aren't ready now.
func PodHealth(pods []*corev1.Pod, since time.Time) (restarts, notReady int) {
	for _, p := range pods {
		if p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.LastTerminationState.Terminated; t != nil && !t.FinishedAt.Time.Before(since) {
				restarts++
			}
		}
		if p.CreationTimestamp.Time.Before(since) && !ready(p) {
			notReady++
		}
	}
	return restarts, notReady
}

func ready(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
