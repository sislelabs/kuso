package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// moveBuilds hands the old service's build CRs to the new one. Left as they
// are, deleting the old service would delete them with it. Their images stay
// where they were pushed, and spec.image keeps saying where that is.
func (r *rename) moveBuilds(ctx context.Context) error {
	items, err := r.s.Kube.LiveProjectCRs(ctx, kube.GVRBuilds, r.ns, r.project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("list builds: %w", err)
	}
	owner := kube.OwnerRefForService(r.target)
	owner.Controller, owner.BlockOwnerDeletion = nil, nil
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"labels":          map[string]string{labelService: builds.ServiceLabelValue(r.target.Name)},
			"ownerReferences": []metav1.OwnerReference{owner},
		},
		"spec": map[string]any{"service": r.target.Name},
	})
	if err != nil {
		return fmt.Errorf("encode build patch: %w", err)
	}
	from := serviceCRName(r.project, r.oldN)
	for i := range items {
		if svc, _, _ := unstructured.NestedString(items[i].Object, "spec", "service"); svc != from {
			continue
		}
		_, err := r.s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(r.ns).Patch(ctx, items[i].GetName(), types.MergePatchType, patch, metav1.PatchOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("move build %s: %w", items[i].GetName(), err)
		}
	}
	return nil
}

// annHistoryFrom, on a renamed service: "<old name>@<when>", while what is
// recorded under the old name still has to move. Separate from
// annRenamedFrom, which means the rename itself isn't finished.
const annHistoryFrom = "kuso.sislelabs.com/history-from"

func historyFrom(name string, at time.Time) string {
	return name + "@" + at.UTC().Format(time.RFC3339)
}

func (s *Service) moveHistory(ctx context.Context, project, from string, svc *kube.KusoService, at time.Time) error {
	if s.HistoryRenamed == nil {
		return nil
	}
	if err := s.HistoryRenamed(ctx, project, from, shortServiceName(project, svc.Name), svc.CreationTimestamp.Time, at); err != nil {
		return fmt.Errorf("move the history of %s to %s: %w", from, svc.Name, err)
	}
	return nil
}

func (s *Service) repairHistory(ctx context.Context, ns, project string, svc *kube.KusoService) error {
	mark := svc.Annotations[annHistoryFrom]
	if mark == "" {
		return nil
	}
	from, when, _ := strings.Cut(mark, "@")
	if at, err := time.Parse(time.RFC3339, when); err == nil {
		if err := s.moveHistory(ctx, project, from, svc, at); err != nil {
			return err
		}
	}
	_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, svc.Name, func(c *kube.KusoService) error {
		if c.Annotations[annHistoryFrom] == mark {
			delete(c.Annotations, annHistoryFrom)
		}
		return nil
	})
	return err
}

func dropRenameMarkers(c *kube.KusoService) error {
	delete(c.Annotations, annRenamedFrom)
	delete(c.Annotations, annRenameClaim)
	delete(c.Annotations, annRenameClaimBy)
	return nil
}
