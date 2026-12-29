package builds

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// AnnBuildArch on a build Job is the CPU architecture of the daemon it
// builds on.
const AnnBuildArch = "kuso.sislelabs.com/build-arch"

// ArchResolver looks up the CPU architectures of repository:tag, nil when
// unknown.
type ArchResolver interface {
	Archs(ctx context.Context, repository, tag string, dockerConfig []byte) []string
}

// imageArchs is img's architectures as its registry says, nil when unknown.
func (s *Service) imageArchs(ctx context.Context, ns string, img *kube.KusoImage) []string {
	if s.Archs == nil || img == nil || img.Repository == "" {
		return nil
	}
	var login []byte
	if img.PullSecret != "" && s.Kube != nil && s.Kube.Clientset != nil {
		if sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, img.PullSecret, metav1.GetOptions{}); err == nil {
			login = sec.Data[corev1.DockerConfigJsonKey]
		}
	}
	return s.Archs.Archs(ctx, img.Repository, img.Tag, login)
}

// buildJobArch is what the build's own Job was stamped with, for an image
// pushed to a registry that can't be asked.
func (p *Poller) buildJobArch(ctx context.Context, ns, build string) []string {
	if p.Svc.Kube == nil || p.Svc.Kube.Clientset == nil {
		return nil
	}
	j, err := p.Svc.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, build, metav1.GetOptions{})
	if err != nil || j.Annotations[AnnBuildArch] == "" {
		return nil
	}
	return []string{j.Annotations[AnnBuildArch]}
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}
