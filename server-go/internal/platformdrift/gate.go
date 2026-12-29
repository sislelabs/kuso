package platformdrift

import (
	"context"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	gatePoll = 5 * time.Second
	// gateSettle: a pod without a readiness probe is Ready before it crashes.
	gateSettle = 20 * time.Second
	gateLimit  = 5 * time.Minute
	// gateFloor is what a leader that takes over gives a new pod at least.
	gateFloor = 90 * time.Second
	// stuckLimit cuts the outage of a component that stops before its new
	// pod starts (strategy Recreate) when that pod plainly can't.
	stuckLimit = time.Minute
)

// gate waits until the Deployment's rollout is complete and stays so. It
// returns why it isn't, or "" when it passed. A Deployment scaled to zero
// has nothing to wait for.
func (d *Deliverer) gate(ctx context.Context, name string, since time.Time) (string, error) {
	poll, settle, limit := or(d.poll, gatePoll), or(d.settle, gateSettle), d.limit
	var good, stuck time.Time
	var deadline time.Time
	why := "its pods did not become ready"
	for {
		dep, err := d.Kube.Clientset.AppsV1().Deployments(d.Namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return "", nil
		case ctx.Err() != nil:
			return "", ctx.Err()
		case err == nil:
			if deadline.IsZero() {
				if limit == 0 {
					limit = rolloutLimit(dep)
				}
				deadline = since.Add(limit)
				if floor := time.Now().Add(min(limit, gateFloor)); deadline.Before(floor) {
					deadline = floor
				}
			}
			if complete(dep) {
				if dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0 {
					return "", nil
				}
				if good.IsZero() {
					good = time.Now()
				}
				if time.Since(good) >= settle {
					return "", nil
				}
				stuck = time.Time{}
				break
			}
			good = time.Time{}
			if reason, hopeless := d.podTrouble(ctx, dep, since); reason != "" {
				why = reason
				if !hopeless {
					stuck = time.Time{}
				} else if stuck.IsZero() {
					stuck = time.Now()
				} else if time.Since(stuck) >= min(limit, stuckLimit) {
					return why, nil
				}
			} else {
				stuck = time.Time{}
			}
		}
		// Unreadable all the way: say nothing rather than undo blindly.
		if deadline.IsZero() && time.Since(since) > gateLimit {
			return "", fmt.Errorf("read Deployment %s: %w", name, err)
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			if err != nil {
				return "", err
			}
			return why, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(poll):
		}
	}
}

func or(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

func complete(dep *appsv1.Deployment) bool {
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	st := dep.Status
	return st.ObservedGeneration >= dep.Generation && st.UpdatedReplicas >= want && st.Replicas <= st.UpdatedReplicas &&
		st.AvailableReplicas >= st.UpdatedReplicas
}

// rolloutLimit outlasts the startup probe: kuso-server migrates its
// database inside that.
func rolloutLimit(dep *appsv1.Deployment) time.Duration {
	limit := gateLimit
	for _, c := range dep.Spec.Template.Spec.Containers {
		if p := c.StartupProbe; p != nil {
			if b := time.Duration(p.PeriodSeconds*p.FailureThreshold)*time.Second + 2*time.Minute; b > limit {
				limit = b
			}
		}
	}
	return min(limit, 10*time.Minute)
}

// podTrouble says what keeps a pod started since then from running, and
// whether waiting is unlikely to help.
func (d *Deliverer) podTrouble(ctx context.Context, dep *appsv1.Deployment, since time.Time) (string, bool) {
	sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return "", false
	}
	pods, err := d.Kube.Clientset.CoreV1().Pods(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return "", false
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.CreationTimestamp.Time.Before(since.Truncate(time.Second)) || p.DeletionTimestamp != nil {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
				return "the new pod doesn't fit on any node: " + c.Message, false
			}
		}
		for _, cs := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			// Between two crashes the container runs or has just ended.
			if t := cs.LastTerminationState.Terminated; t != nil && cs.RestartCount > 0 && !cs.Ready && cs.State.Waiting == nil {
				return fmt.Sprintf("container %s keeps ending (exit code %d, %d restarts)", cs.Name, t.ExitCode, cs.RestartCount), true
			}
			w := cs.State.Waiting
			if w == nil {
				continue
			}
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "CrashLoopBackOff":
				return strings.TrimSuffix(fmt.Sprintf("container %s: %s: %s", cs.Name, w.Reason, w.Message), ": "), true
			}
		}
	}
	return "", false
}
