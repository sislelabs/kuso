package projects

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
)

// setImageArchs records the CPU architectures img runs on, so its pods only
// land on nodes that can execute it, and refuses an image no node can run.
// An image whose registry doesn't say is left unrecorded.
func (s *Service) setImageArchs(ctx context.Context, project string, img *kube.KusoImage, login []byte) error {
	r, ok := s.Images.(builds.ArchResolver)
	if !ok || img == nil || img.Repository == "" {
		return nil
	}
	if login == nil && img.PullSecret != "" && s.Kube.Clientset != nil {
		ns, err := s.namespaceFor(ctx, project)
		if err != nil {
			return err
		}
		if sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, img.PullSecret, metav1.GetOptions{}); err == nil {
			login = sec.Data[corev1.DockerConfigJsonKey]
		}
	}
	archs := r.Archs(ctx, img.Repository, img.Tag, login)
	img.SetArchs(archs)
	if len(archs) == 0 || s.Kube.Clientset == nil {
		return nil
	}
	nodes, err := s.Kube.ListNodesOrLive(ctx)
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	have := placement.ClusterArchs(nodes)
	if len(have) == 0 || slices.ContainsFunc(archs, func(a string) bool { return slices.Contains(have, a) }) {
		return nil
	}
	return fmt.Errorf("%w: %s is built for %s, and this cluster only has %s nodes; use an image built for %s, or add a node that can run it",
		ErrInvalid, img.TagRef(), strings.Join(archs, " and "), strings.Join(have, " and "), have[0])
}
