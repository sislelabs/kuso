package builds

import (
	"context"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// addonFirstStart is how long a new addon may take to pull its image and
// come up before a first deploy stops waiting for it.
const addonFirstStart = 10 * time.Minute

// annAddonWait names the new addon a built first deploy waits for.
const annAddonWait = "kuso.sislelabs.com/addon-wait"

// startingAddon returns an addon e uses that was just created and hasn't
// come up yet, or "". Only for an env that never deployed: the app's own
// wait gives up after 30 s, which an image pull outlasts, and there is no
// old version to keep serving meanwhile.
func (p *Poller) startingAddon(ctx context.Context, ns string, e *kube.KusoEnvironment, now time.Time) string {
	if kube.LastDeployAt(e) != "" || (e.Spec.Image != nil && e.Spec.Image.Tag != "") {
		return ""
	}
	secrets := e.Spec.EnvFromSecrets
	for _, v := range e.Spec.EnvVars {
		if ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any); ok {
			if name, ok := ref["name"].(string); ok {
				secrets = append(secrets[:len(secrets):len(secrets)], name)
			}
		}
	}
	for _, s := range secrets {
		addon, ok := strings.CutSuffix(s, "-conn")
		if !ok {
			continue
		}
		// Not found: external, on the shared instance server, or gone.
		sts, err := p.Svc.Kube.Clientset.AppsV1().StatefulSets(ns).Get(ctx, addon, metav1.GetOptions{})
		if err != nil || sts.Status.ReadyReplicas > 0 || (sts.Spec.Replicas != nil && *sts.Spec.Replicas == 0) ||
			now.Sub(sts.CreationTimestamp.Time) > addonFirstStart {
			continue
		}
		return strings.TrimPrefix(addon, e.Spec.Project+"-")
	}
	return ""
}
