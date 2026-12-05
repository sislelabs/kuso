package platformharden

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"kuso/server/internal/kube"
)

// SingleNodeReplicasAnnotation marks a Deployment this package scaled
// down. Once it is there the replica count is never touched again, so a
// count someone sets afterwards stands.
const SingleNodeReplicasAnnotation = "kuso.sislelabs.com/single-node-replicas"

// singleNodeDeployments run 2 replicas in the manifests and 1 when
// install.sh sees a single node. They live in kuso-server's namespace,
// where its kuso-server-managed-ns Role already allows patch.
var singleNodeDeployments = []string{"kuso-activator", "kuso-pgbouncer"}

// oldDefaultReplicas is what every install before the single-node sizing
// got for these Deployments.
const oldDefaultReplicas int32 = 2

// RightSizeSingleNode scales the activator and the control-plane pooler
// from the old default of 2 replicas to 1 when the cluster has exactly one
// node. A second replica on the same node survives nothing the first
// doesn't, and still reserves its CPU and memory.
//
// It never acts on a cluster with more than one Node object, even if the
// others are cordoned or NotReady, and never on a count other than 2.
// Scaling down doesn't go through the eviction API, so a PDB doesn't stop
// it, but one with minAvailable would then block every drain of the node,
// so a Deployment under any minAvailable other than the old shipped 1 is
// skipped.
func RightSizeSingleNode(ctx context.Context, kc *kube.Client, namespace string, logger *slog.Logger) {
	if kc == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	nodes, err := kc.Clientset.CoreV1().Nodes().List(lctx, metav1.ListOptions{})
	if err != nil {
		logger.Warn("platformharden: single-node replicas: list nodes", "err", err)
		return
	}
	if len(nodes.Items) != 1 {
		return
	}
	for _, name := range singleNodeDeployments {
		dep, err := kc.Clientset.AppsV1().Deployments(namespace).Get(lctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			logger.Warn("platformharden: single-node replicas: get", "deploy", name, "err", err)
			continue
		}
		patch := singleNodePatch(dep)
		if patch == nil {
			continue
		}
		// Installs older than the maxUnavailable PDBs still carry
		// minAvailable: 1, which on one replica would block draining
		// the node (pkg-update reboots). That old value is switched to
		// the shipped maxUnavailable: 1 here rather than waiting on the
		// updater's best-effort PDB apply, since this only runs at boot.
		pdb, err := kc.Clientset.PolicyV1().PodDisruptionBudgets(namespace).Get(lctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			logger.Warn("platformharden: single-node replicas: get pdb", "deploy", name, "err", err)
			continue
		}
		if err == nil && isOldShippedPDB(pdb) {
			if err := migratePDB(lctx, kc, pdb); err != nil {
				logger.Warn("platformharden: single-node replicas: switch pdb to maxUnavailable", "deploy", name, "err", err)
				continue
			}
		} else if err == nil && pdb.Spec.MinAvailable != nil {
			logger.Warn("platformharden: single-node replicas: left at 2, its PDB still sets minAvailable and would block draining the node",
				"deploy", name, "minAvailable", pdb.Spec.MinAvailable.String())
			continue
		}
		pb, err := json.Marshal(patch)
		if err != nil {
			continue
		}
		if _, err := kc.Clientset.AppsV1().Deployments(namespace).Patch(
			lctx, name, types.MergePatchType, pb, metav1.PatchOptions{},
		); err != nil {
			logger.Warn("platformharden: single-node replicas: patch", "deploy", name, "err", err)
			continue
		}
		logger.Info("platformharden: scaled to 1 replica on a single-node cluster",
			"ns", namespace, "deploy", name, "from", oldDefaultReplicas, "annotation", SingleNodeReplicasAnnotation)
	}
}

func isOldShippedPDB(pdb *policyv1.PodDisruptionBudget) bool {
	m := pdb.Spec.MinAvailable
	return m != nil && m.Type == intstr.Int && m.IntVal == 1 && pdb.Spec.MaxUnavailable == nil
}

func migratePDB(ctx context.Context, kc *kube.Client, pdb *policyv1.PodDisruptionBudget) error {
	pb, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": pdb.ResourceVersion},
		"spec":     map[string]any{"minAvailable": nil, "maxUnavailable": 1},
	})
	if err != nil {
		return err
	}
	_, err = kc.Clientset.PolicyV1().PodDisruptionBudgets(pdb.Namespace).Patch(ctx, pdb.Name, types.MergePatchType, pb, metav1.PatchOptions{})
	return err
}

// singleNodePatch returns the merge patch scaling dep to one replica, or
// nil when it isn't at the old default or was handled before. The
// resourceVersion makes the patch fail rather than overwrite a scale
// that lands between the read and the write.
func singleNodePatch(dep *appsv1.Deployment) map[string]any {
	if _, done := dep.Annotations[SingleNodeReplicasAnnotation]; done {
		return nil
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != oldDefaultReplicas {
		return nil
	}
	return map[string]any{
		"metadata": map[string]any{
			"resourceVersion": dep.ResourceVersion,
			"annotations": map[string]any{
				SingleNodeReplicasAnnotation: "scaled from 2 to 1",
			},
		},
		"spec": map[string]any{"replicas": 1},
	}
}
