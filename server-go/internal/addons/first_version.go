package addons

import (
	"context"
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// PostgresMajors are the majors kuso can run, newest last.
var PostgresMajors = []int{13, 14, 15, 16, 17, 18}

// checkEngineVersion refuses a Postgres major that has no image, so a typo
// fails here instead of as an addon stuck on an image pull. A version that
// doesn't start with a number is left to the image tag grammar.
func checkEngineVersion(kind, version string) error {
	if kind != "postgres" || version == "" {
		return nil
	}
	digits := 0
	for digits < len(version) && version[digits] >= '0' && version[digits] <= '9' {
		digits++
	}
	major, err := strconv.Atoi(version[:digits])
	if err != nil {
		return nil
	}
	lo, hi := PostgresMajors[0], PostgresMajors[len(PostgresMajors)-1]
	if major < lo || major > hi {
		return fmt.Errorf("%w: there is no Postgres %s here; pick a version from %d to %d", ErrInvalid, version, lo, hi)
	}
	return nil
}

// annNeverStarted is when the addon was last known not to have started yet:
// its pods were replaced (a restart, a version change) before any ran.
const annNeverStarted = "kuso.sislelabs.com/never-started-at"

// neverStartedWindow is how soon after the addon was created (or last
// known unstarted) its current pods must have been created.
const neverStartedWindow = 10 * time.Minute

// podNeverStarted reports whether no container of p has ever run.
func podNeverStarted(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodPending {
		return false
	}
	for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for _, cs := range list {
			if cs.RestartCount > 0 || cs.State.Running != nil || cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil {
				return false
			}
		}
	}
	return true
}

// neverStarted reports whether no pod of the addon can have written data:
// its pods are the first ones, none has run, and its disks are its own. A
// pod that can't pull its image after a move to another node looks the
// same from the outside, so anything unsure is false.
func (s *Service) neverStarted(ctx context.Context, ns string, cr *kube.KusoAddon, pods []corev1.Pod) (bool, error) {
	if cr.Spec.HA || cr.Spec.UseInstanceAddon != "" || cr.Spec.External != nil || len(pods) == 0 {
		return false, nil
	}
	since := cr.CreationTimestamp.Time
	if t, err := time.Parse(time.RFC3339, cr.Annotations[annNeverStarted]); err == nil && t.After(since) {
		since = t
	}
	for i := range pods {
		if !podNeverStarted(&pods[i]) || pods[i].CreationTimestamp.Sub(since) > neverStartedWindow {
			return false, nil
		}
	}
	names, err := s.retainedPVCsForAddon(ctx, ns, cr.Name)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		pvc, gerr := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(gerr) {
			continue
		}
		if gerr != nil {
			return false, fmt.Errorf("get pvc %s: %w", name, gerr)
		}
		// A disk older than the addon is data brought back from a deleted one.
		if pvc.CreationTimestamp.Before(&cr.CreationTimestamp) {
			return false, nil
		}
	}
	return true, nil
}

// markNeverStarted records that the pods about to be replaced never ran.
func (s *Service) markNeverStarted(ctx context.Context, ns, project, crName string) error {
	_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, crName, func(a *kube.KusoAddon) error {
		if !addonOwnedByProject(a, project) {
			return fmt.Errorf("%w: addon %s", ErrNotFound, crName)
		}
		setNeverStarted(a)
		return nil
	})
	return err
}

func setNeverStarted(a *kube.KusoAddon) {
	if a.Annotations == nil {
		a.Annotations = map[string]string{}
	}
	a.Annotations[annNeverStarted] = time.Now().UTC().Format(time.RFC3339)
}

// deletePods removes the named pods so their StatefulSet makes new ones: it
// doesn't replace a pod that never became ready after a template change.
func (s *Service) deletePods(ctx context.Context, ns string, pods []corev1.Pod) error {
	for i := range pods {
		err := s.Kube.Clientset.CoreV1().Pods(ns).Delete(ctx, pods[i].Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("replace pod %s: %w", pods[i].Name, err)
		}
	}
	return nil
}
