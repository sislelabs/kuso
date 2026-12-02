package builds

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// AnnCheckFailed marks a release-failed build whose deploy check failed
// after it went live; the guard took the environment back.
const AnnCheckFailed = "kuso.sislelabs.com/check-failed"

// MarkCheckFailed turns a promoted build into a release-failed one: its
// deploy checks failed and the version before serves again. msg says why.
func (s *Service) MarkCheckFailed(ctx context.Context, ns, buildName, msg string) error {
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{
			annPhase: "release-failed", annMessage: msg, AnnCheckFailed: "true",
		}},
	})
	if err != nil {
		return err
	}
	if _, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, buildName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("mark build %s check-failed: %w", buildName, err)
	}
	return nil
}
