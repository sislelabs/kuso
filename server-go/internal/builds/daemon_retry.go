package builds

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
)

// AnnDaemonRetry is when a build that lost its build daemon was started
// again. Once per build: a second loss is reported.
const AnnDaemonRetry = "kuso.sislelabs.com/build-daemon-retry"

// daemonRetryWait bounds the wait for the failed Job to be gone.
var daemonRetryWait = 15 * time.Second

// retryLostDaemon runs a build again, under its own id, when the daemon it
// ran in went away: nothing about the code failed. Reports whether it did.
// The caller has checked that the build is not terminal.
func (p *Poller) retryLostDaemon(ctx context.Context, ns string, b *kube.KusoBuild, c failures.Classification) bool {
	if c.Kind != failures.KindBuildDaemonLost {
		return false
	}
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name)
	if err != nil || cur.Annotations[AnnDaemonRetry] != "" || cur.Spec.Done {
		return false
	}
	jobs := p.Svc.Kube.Clientset.BatchV1().Jobs(ns)
	background := metav1.DeletePropagationBackground
	if err := jobs.Delete(ctx, b.Name, metav1.DeleteOptions{PropagationPolicy: &background}); err != nil && !apierrors.IsNotFound(err) {
		p.logger().Warn("build daemon lost: remove the failed job", "build", b.Name, "err", err)
		return false
	}
	// The controller creates the new Job on the patch below; the old one's
	// name has to be free by then.
	for deadline := time.Now().Add(daemonRetryWait); ; {
		if _, err := jobs.Get(ctx, b.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
	// resourceVersion: a cancel that landed meanwhile wins.
	patch := fmt.Appendf(nil, `{"metadata":{"resourceVersion":%q,"annotations":{%q:%q,%q:"pending",%q:%q}}}`,
		cur.ResourceVersion, AnnDaemonRetry, time.Now().UTC().Format(time.RFC3339), annPhase, annMessage, "the build daemon went away; building again")
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		p.logger().Warn("build daemon lost: start again", "build", b.Name, "err", err)
		return false
	}
	p.logger().Warn("build daemon lost; building again", "build", b.Name, "ns", ns)
	return true
}
