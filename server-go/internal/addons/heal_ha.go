package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

const (
	workloadHealEvery = time.Minute
	// stuckPodAfter leaves the scheduler and the registry time to answer.
	stuckPodAfter = 90 * time.Second

	addonWorkloads = "app.kubernetes.io/name=kusoaddon"
	// annPodManagement is the policy the chart renders for a StatefulSet that
	// doesn't exist yet.
	annPodManagement = "kuso.sislelabs.com/pod-management"

	labelCNPGCluster  = "cnpg.io/cluster"
	labelCNPGInstance = "cnpg.io/instanceName"
	annSelectedNode   = "volume.kubernetes.io/selected-node"
	annProvisioner    = "volume.kubernetes.io/storage-provisioner"
	localPath         = "rancher.io/local-path"

	lostClaimsKey = "addons.lostClaims"

	// volumeSetupTime is how long a new addon may take to get its volume. An
	// older one without a volume can't start where it is and may be moved.
	volumeSetupTime = 2 * time.Minute
)

// SettingStore is the part of the database lost claims are kept in, so they
// are still cleaned up when the server restarts in between.
type SettingStore interface {
	GetSetting(ctx context.Context, key string) (string, error)
	UpdateSettingLocked(ctx context.Context, key, updatedBy string, fn func(old string) (string, error)) error
}

// LostClaim is the volume claim of an HA replica on a node that was removed
// with its data given up. The replica can't start while the claim exists.
type LostClaim struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	UID       types.UID `json:"uid"`
	Node      string    `json:"node"`
}

// RunWorkloadHeal repairs what neither Kubernetes nor the operator does on its
// own for an addon's StatefulSets and HA clusters. Leader only.
func (s *Service) RunWorkloadHeal(ctx context.Context, logger *slog.Logger, store SettingStore) {
	t := time.NewTicker(workloadHealEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 5*workloadHealEvery)
		s.healWorkloads(pctx, logger)
		if err := s.dropLostClaims(pctx, logger, store); err != nil && ctx.Err() == nil {
			logger.Warn("rebuild lost replicas", "err", err)
		}
		cancel()
	}
}

func (s *Service) healWorkloads(ctx context.Context, logger *slog.Logger) {
	list, err := s.Kube.Clientset.AppsV1().StatefulSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: addonWorkloads})
	if err != nil {
		logger.Warn("addon heal: list StatefulSets", "err", err)
		return
	}
	for i := range list.Items {
		sts := &list.Items[i]
		log := logger.With("addon", sts.Name, "namespace", sts.Namespace)
		if err := s.adoptPodManagement(ctx, log, sts); err != nil {
			log.Warn("addon heal: replace the StatefulSet", "err", err)
		}
		if err := s.replaceStuckPods(ctx, log, sts); err != nil {
			log.Warn("addon heal: replace stuck pods", "err", err)
		}
	}
}

// adoptPodManagement replaces a StatefulSet whose pod management is older than
// the chart's. The field is immutable, so the StatefulSet alone is deleted and
// the operator renders it again; its pods and claims stay, and the new one
// adopts them.
func (s *Service) adoptPodManagement(ctx context.Context, logger *slog.Logger, sts *appsv1.StatefulSet) error {
	if sts.Annotations[annPodManagement] != string(appsv1.ParallelPodManagement) ||
		sts.Spec.PodManagementPolicy == appsv1.ParallelPodManagement || sts.DeletionTimestamp != nil {
		return nil
	}
	fqn := sts.Labels["app.kubernetes.io/instance"]
	// Without the addon nothing would render the StatefulSet again.
	if a, err := s.Kube.GetKusoAddon(ctx, sts.Namespace, fqn); err != nil || a.DeletionTimestamp != nil {
		return ignoreGone(err)
	}
	_, done, err := s.beginOp(ctx, sts.Namespace, fqn, addonop.Resize, addonop.StartTTL)
	if errors.Is(err, ErrConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	defer done()
	orphan := metav1.DeletePropagationOrphan
	api := s.Kube.Clientset.AppsV1().StatefulSets(sts.Namespace)
	if err := api.Delete(ctx, sts.Name, metav1.DeleteOptions{PropagationPolicy: &orphan, Preconditions: &metav1.Preconditions{UID: &sts.UID}}); err != nil {
		return ignoreGone(err)
	}
	// The orphaning finalizer holds it until its pods are released.
	if err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		cur, err := api.Get(ctx, sts.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(err) || (err == nil && cur.UID != sts.UID), nil
	}); err != nil {
		return fmt.Errorf("wait for the old one to go: %w", err)
	}
	logger.Info("replaced the StatefulSet so its pods restart independently; pods and volumes kept")
	return s.nudgeAddon(ctx, sts.Namespace, fqn)
}

// replaceStuckPods deletes pods of an earlier template that can't start. A
// StatefulSet waits for such a pod to become ready before it applies the
// template that would fix it.
func (s *Service) replaceStuckPods(ctx context.Context, logger *slog.Logger, sts *appsv1.StatefulSet) error {
	rev := sts.Status.UpdateRevision
	if rev == "" || sts.Status.ObservedGeneration != sts.Generation || sts.Status.UpdatedReplicas == sts.Status.Replicas ||
		sts.Spec.UpdateStrategy.Type == appsv1.OnDeleteStatefulSetStrategyType {
		return nil
	}
	pods, err := s.Kube.Clientset.CoreV1().Pods(sts.Namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(sts.Spec.Selector)})
	if err != nil {
		return err
	}
	var stuck []corev1.Pod
	for _, p := range pods.Items {
		if metav1.IsControlledBy(&p, sts) && p.DeletionTimestamp == nil && p.Labels[appsv1.ControllerRevisionHashLabelKey] != rev &&
			time.Since(p.CreationTimestamp.Time) > stuckPodAfter && cannotStart(&p) {
			stuck = append(stuck, p)
		}
	}
	if len(stuck) == 0 {
		return nil
	}
	a, err := s.Kube.GetKusoAddon(ctx, sts.Namespace, sts.Labels["app.kubernetes.io/instance"])
	if err != nil {
		return ignoreGone(err)
	}
	first, err := s.neverStarted(ctx, a.Namespace, a, stuck)
	if err != nil {
		return err
	}
	if first {
		if err := s.markNeverStarted(ctx, a.Namespace, a.Spec.Project, a.Name); err != nil {
			return err
		}
	}
	for i := range stuck {
		logger.Info("replacing a pod that can't start with the addon's current settings", "pod", stuck[i].Name)
		if err := s.deleteExactPod(ctx, &stuck[i]); err != nil {
			return err
		}
	}
	return nil
}

// cannotStart reports a pod no node takes, or whose image or configuration
// is refused.
func cannotStart(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodPending {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return true
		}
	}
	for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError":
				return true
			}
		}
	}
	return false
}

func (s *Service) deleteExactPod(ctx context.Context, p *corev1.Pod) error {
	return ignoreGone(s.Kube.Clientset.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID}}))
}

// ignoreGone drops "not found" and "it was replaced meanwhile".
func ignoreGone(err error) error {
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// RecordLostClaims notes which of the claims lost with a removed node belong
// to an HA replica, and returns those. Each is deleted once a surviving copy
// is confirmed healthy (dropLostClaims), which lets the replica be rebuilt on
// another node.
func (s *Service) RecordLostClaims(ctx context.Context, store SettingStore, claims []LostClaim) ([]LostClaim, error) {
	var lost []LostClaim
	for _, c := range claims {
		pvc, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(c.Namespace).Get(ctx, c.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !c.isLost(pvc) {
			continue
		}
		ha, _, err := s.replicaSurvivors(ctx, pvc)
		if err != nil {
			return nil, err
		}
		if ha {
			lost = append(lost, c)
		}
	}
	if len(lost) == 0 {
		return nil, nil
	}
	return lost, store.UpdateSettingLocked(ctx, lostClaimsKey, "node.remove", func(old string) (string, error) {
		all, err := decodeLostClaims(old)
		if err != nil {
			return "", err
		}
		raw, err := json.Marshal(append(all, lost...))
		return string(raw), err
	})
}

func decodeLostClaims(raw string) ([]LostClaim, error) {
	var out []LostClaim
	if raw == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("decode %s: %w", lostClaimsKey, err)
	}
	return out, nil
}

// isLost reports whether pvc is still the claim c names, with its data on
// that node's own disk.
func (c LostClaim) isLost(pvc *corev1.PersistentVolumeClaim) bool {
	return pvc.UID == c.UID && c.Node != "" && pvc.Annotations[annSelectedNode] == c.Node && pvc.Annotations[annProvisioner] == localPath
}

func (s *Service) dropLostClaims(ctx context.Context, logger *slog.Logger, store SettingStore) error {
	raw, err := store.GetSetting(ctx, lostClaimsKey)
	if err != nil {
		return err
	}
	claims, err := decodeLostClaims(raw)
	if err != nil {
		return err
	}
	var settled []LostClaim
	for _, c := range claims {
		done, err := s.dropLostClaim(ctx, logger, c)
		if err != nil {
			logger.Warn("rebuild a lost replica", "claim", c.Namespace+"/"+c.Name, "err", err)
		}
		if done {
			settled = append(settled, c)
		}
	}
	if len(settled) == 0 {
		return nil
	}
	return store.UpdateSettingLocked(ctx, lostClaimsKey, "addon-heal", func(old string) (string, error) {
		all, err := decodeLostClaims(old)
		if err != nil {
			return "", err
		}
		all = slices.DeleteFunc(all, func(c LostClaim) bool { return slices.Contains(settled, c) })
		if len(all) == 0 {
			return "", nil
		}
		raw, err := json.Marshal(all)
		return string(raw), err
	})
}

// dropLostClaim deletes one lost claim and the pod waiting for it. done is
// false while no surviving copy is confirmed.
func (s *Service) dropLostClaim(ctx context.Context, logger *slog.Logger, c LostClaim) (done bool, err error) {
	api := s.Kube.Clientset.CoreV1()
	_, err = api.Nodes().Get(ctx, c.Node, metav1.GetOptions{})
	if err == nil {
		// The node came back, and its disk may have too.
		return true, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, err
	}
	pvc, err := api.PersistentVolumeClaims(c.Namespace).Get(ctx, c.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !c.isLost(pvc) {
		return true, nil
	}
	ha, healthy, err := s.replicaSurvivors(ctx, pvc)
	if err != nil {
		return false, err
	}
	if !ha {
		return true, nil
	}
	if !healthy {
		return false, nil
	}
	if err := api.PersistentVolumeClaims(c.Namespace).Delete(ctx, c.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pvc.UID}}); ignoreGone(err) != nil {
		return false, err
	}
	logger.Info("deleted the volume claim of a replica lost with its node; the replica is rebuilt from the others",
		"claim", c.Namespace+"/"+c.Name, "node", c.Node)
	pods, err := api.Pods(c.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Spec.NodeName == "" && slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == c.Name
		}) {
			if err := s.deleteExactPod(ctx, p); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// replicaSurvivors reports whether pvc belongs to one replica of an HA
// datastore, and whether another replica has the data and is serving it.
func (s *Service) replicaSurvivors(ctx context.Context, pvc *corev1.PersistentVolumeClaim) (ha, healthy bool, err error) {
	if cluster := pvc.Labels[labelCNPGCluster]; cluster != "" {
		return s.pgSurvivors(ctx, pvc, cluster)
	}
	fqn := pvc.Labels["app.kubernetes.io/instance"]
	if pvc.Labels["app.kubernetes.io/name"] != "kusoaddon" || fqn == "" {
		return false, false, nil
	}
	a, err := s.Kube.GetKusoAddon(ctx, pvc.Namespace, fqn)
	if apierrors.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !a.Spec.HA || (a.Spec.Kind != "redis" && a.Spec.Kind != "nats") {
		return false, false, nil
	}
	pods, err := s.ownPods(ctx, pvc.Namespace, fqn)
	if err != nil {
		return false, false, err
	}
	ready := 0
	for i := range pods {
		p := &pods[i]
		if !podReady(p) || !strings.HasPrefix(p.Name, fqn+"-") || !mountsAddonClaim(p) {
			continue
		}
		if a.Spec.Kind == "nats" {
			ready++
			continue
		}
		out, _, err := s.execInPod(ctx, p.Namespace, p.Name, "redis", []string{"sh", "-c", redisRoleShell})
		if err == nil && strings.TrimSpace(out) == "master" {
			return true, true, nil
		}
	}
	// JetStream keeps its streams while two of three servers are up.
	return true, ready >= 2, nil
}

const redisRoleShell = `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli ROLE | head -n 1`

func mountsAddonClaim(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool { return v.PersistentVolumeClaim != nil })
}

func (s *Service) pgSurvivors(ctx context.Context, pvc *corev1.PersistentVolumeClaim, cluster string) (ha, healthy bool, err error) {
	c, err := s.Kube.Dynamic.Resource(GVRCNPGCluster).Namespace(pvc.Namespace).Get(ctx, cluster, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("get CNPG cluster %s: %w", cluster, err)
	}
	ours := c.GetLabels()["app.kubernetes.io/name"] == "kusoaddon" || (cluster == controlPlanePG && pvc.Namespace == s.Namespace)
	if n, _, _ := unstructured.NestedInt64(c.Object, "spec", "instances"); !ours || n < 2 {
		return false, false, nil
	}
	lost := pvc.Labels[labelCNPGInstance]
	primary, _, _ := unstructured.NestedString(c.Object, "status", "currentPrimary")
	if primary == "" || lost == "" || primary == lost {
		return true, false, nil
	}
	p, err := s.Kube.Clientset.CoreV1().Pods(pvc.Namespace).Get(ctx, primary, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, false, nil
	}
	if err != nil {
		return true, false, err
	}
	return true, podReady(p), nil
}

// controlPlanePG is kuso's own database cluster (deploy/).
const controlPlanePG = "kuso-postgres"

// placementKeepsData refuses a placement that excludes a node holding one of
// the addon's volumes on its own disk: the volume can't follow the pod. While a
// new addon is still getting its volume, nobody knows the node yet, and moving
// the addon then can leave it without one it can use.
func (s *Service) placementKeepsData(ctx context.Context, ns string, a *kube.KusoAddon, matches func(*corev1.Node) bool) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	fqn := a.Name
	bound, waiting := 0, 0
	for _, sel := range []string{addonPVCSelector(fqn), kube.LabelSelector(map[string]string{labelCNPGCluster: fqn})} {
		list, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
		if err != nil {
			return fmt.Errorf("validate placement: list volume claims: %w", err)
		}
		for i := range list.Items {
			pvc := &list.Items[i]
			if pvc.Status.Phase == corev1.ClaimBound {
				bound++
			} else {
				waiting++
			}
			name := pvc.Annotations[annSelectedNode]
			if name == "" || pvc.Annotations[annProvisioner] != localPath || pvc.Status.Phase != corev1.ClaimBound {
				continue
			}
			node, err := s.Kube.Clientset.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("validate placement: get node: %w", err)
			}
			if !matches(node) {
				return fmt.Errorf("%w: volume %s is stored on node %s only, which this placement excludes, so the addon could not start; include that node, or back the addon up and restore it into a new one placed where you want it", ErrInvalid, pvc.Name, name)
			}
		}
	}
	if (waiting > 0 || bound == 0) && a.Spec.External == nil && a.Spec.UseInstanceAddon == "" &&
		time.Since(a.CreationTimestamp.Time) < volumeSetupTime {
		return fmt.Errorf("%w: addon %s was just created and its volume isn't ready; try again in a minute or two, or delete it and pin it while adding it (`kuso project addon add … --node <node>`)", ErrConflict, fqn)
	}
	return nil
}
