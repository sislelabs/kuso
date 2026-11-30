package addons

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// storageForSize returns the disk size the chart derives from a t-shirt size
// when storageSize is not explicitly pinned. It MUST stay in step with the
// `kusoaddon.storageSize` helper in
// operator/helm-charts/kusoaddon/templates/_helpers.tpl.
func storageForSize(size string) string {
	switch size {
	case "medium":
		return "20Gi"
	case "large":
		return "100Gi"
	default: // "small" and any unknown value fall through to the chart default
		return "5Gi"
	}
}

func effectiveStorage(size, storageSize string) (resource.Quantity, error) {
	if storageSize == "" {
		storageSize = storageForSize(size)
	}
	q, err := resource.ParseQuantity(storageSize)
	if err != nil {
		return q, fmt.Errorf("%w: storageSize %q is not a valid quantity (e.g. 10Gi)", ErrInvalid, storageSize)
	}
	return q, nil
}

// applyStorage applies the size/storageSize part of an update. The disk may
// only grow, and only where diskGrowth finds no reason against it: an
// addon's StatefulSet template never changes after create, so a change the
// storage can't follow would fail every later upgrade of the addon.
func (s *Service) applyStorage(ctx context.Context, ns string, addon *kube.KusoAddon, size, storageSize *string) error {
	spec := &addon.Spec
	nextSize, nextStorage := spec.Size, spec.StorageSize
	if size != nil {
		if *size != spec.Size && !slices.Contains(Sizes, *size) {
			return fmt.Errorf("%w: unknown size %q; supported sizes: %v", ErrInvalid, *size, Sizes)
		}
		nextSize = *size
	}
	if storageSize != nil && *storageSize != spec.StorageSize {
		if err := validateStorageSize(*storageSize); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
		nextStorage = *storageSize
	}
	if nextSize == spec.Size && nextStorage == spec.StorageSize {
		return nil
	}
	cur, err := effectiveStorage(spec.Size, spec.StorageSize)
	if err != nil {
		return err
	}
	next, err := effectiveStorage(nextSize, nextStorage)
	if err != nil {
		return err
	}
	switch c := next.Cmp(cur); {
	case c < 0:
		return fmt.Errorf("%w: a disk can't shrink (%s → %s); to change the size alone, also set storageSize to %s", ErrConflict, cur.String(), next.String(), cur.String())
	case c > 0:
		why, err := s.diskGrowth(ctx, ns, addon)
		if err != nil {
			return err
		}
		if why != "" {
			return fmt.Errorf("%w: the disk can't grow from %s to %s: %s. %s", ErrConflict, cur.String(), next.String(), why, biggerCopyHint(addon))
		}
	case nextStorage != "" && spec.StorageSize != "":
		nextStorage = spec.StorageSize // same amount, spelled differently
	}
	spec.Size, spec.StorageSize = nextSize, nextStorage
	return nil
}

func newVersionHint(a *kube.KusoAddon, version string) string {
	if a.Spec.Kind == "postgres" && !a.Spec.HA && a.Spec.External == nil && a.Spec.UseInstanceAddon == "" {
		return fmt.Sprintf("copy it into a new addon instead: kuso project addon upgrade <project> <addon> --to %s --into <new-name>", version)
	}
	return "back up, recreate under a new name, then restore"
}

func biggerCopyHint(a *kube.KusoAddon) string {
	if a.Spec.Kind == "postgres" && !a.Spec.HA && a.Spec.External == nil && a.Spec.UseInstanceAddon == "" {
		return "Copy it into a bigger addon instead: kuso project addon upgrade <project> <addon> --into <new-name> --storage-size <size>"
	}
	return "Back it up, create a bigger addon under another name and restore the backup into that"
}

// diskGrowth says why the addon's disk can't grow, "" when it can.
// kuso-server may not edit PVCs: the operator grows them from storageSize,
// so the PVC must be one the addon's helm release (or CloudNativePG) owns.
func (s *Service) diskGrowth(ctx context.Context, ns string, a *kube.KusoAddon) (string, error) {
	if (a.Spec.External != nil && a.Spec.External.SecretName != "") || a.Spec.UseInstanceAddon != "" {
		return "this addon has no disk of its own", nil
	}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return "its disk can't be read", nil
	}
	var pvcs []corev1.PersistentVolumeClaim
	if a.Spec.HA {
		if a.Spec.Kind != "postgres" {
			return "kuso grows single-node addons and HA postgres only", nil
		}
		list, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: "cnpg.io/cluster=" + a.Name})
		if err != nil {
			return "", fmt.Errorf("list disks of %s: %w", a.Name, err)
		}
		pvcs = list.Items
	} else {
		name := "data-" + a.Name + "-0"
		if a.Spec.Kind == "mailpit" {
			name = a.Name
		}
		p, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("read disk %s: %w", name, err)
		}
		if err == nil {
			if p.Annotations["meta.helm.sh/release-name"] != a.Name {
				return "the addon was created by an older kuso, whose disks the StatefulSet made and kuso can't resize", nil
			}
			pvcs = append(pvcs, *p)
		}
	}
	if len(pvcs) == 0 {
		return "its disk doesn't exist yet; wait until the addon is running", nil
	}
	for i := range pvcs {
		if pvcs[i].Status.Phase != corev1.ClaimBound {
			return "its disk isn't provisioned yet; wait until the addon is running", nil
		}
		sc := ""
		if n := pvcs[i].Spec.StorageClassName; n != nil {
			sc = *n
		}
		cls, err := s.Kube.Clientset.StorageV1().StorageClasses().Get(ctx, sc, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("get StorageClass %s: %w", sc, err)
		}
		if sc == "" || err != nil || cls.AllowVolumeExpansion == nil || !*cls.AllowVolumeExpansion {
			why := fmt.Sprintf("StorageClass %q doesn't support expansion", sc)
			if err == nil && cls.Provisioner == "rancher.io/local-path" {
				why += " (its disks are directories on the node: the size isn't enforced, and the real limit is the node's disk)"
			}
			return why, nil
		}
	}
	return "", nil
}
