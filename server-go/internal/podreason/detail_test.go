package podreason

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func taintedNode(name string, taints ...corev1.Taint) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{Taints: taints}}
}

// ux M1: newer schedulers hide the taint ("untolerated taint(s)"), so a
// node out of disk read as "every node is tainted".
func TestTaintSummary_NamesTheCause(t *testing.T) {
	t.Parallel()
	disk := corev1.Taint{Key: corev1.TaintNodeDiskPressure, Effect: corev1.TaintEffectNoSchedule}
	for want, nodes := range map[string][]*corev1.Node{
		"Node rv-1 is low on disk and takes no new pods; free space on it":  {taintedNode("rv-1", disk), taintedNode("rv-2", corev1.Taint{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule})},
		"No node accepts the pod: rv-2 is tainted dedicated=gpu:NoSchedule": {taintedNode("rv-2", corev1.Taint{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule})},
		genericTaint: {taintedNode("rv-1")},
	} {
		if got := taintSummaryFor(nodes); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	SetNodeSource(func() []*corev1.Node { return []*corev1.Node{taintedNode("rv-1", disk)} })
	defer nodeSource.Store(nil)
	if got := SummarizeScheduling("0/1 nodes are available: 1 node(s) had untolerated taint(s). no new claims to deallocate"); got != "Node rv-1 is low on disk and takes no new pods; free space on it" {
		t.Errorf("got %q", got)
	}
}

// ux M3: the failure names the variable and what it points at.
func TestForPod_NamesTheVariableBehindAMissingSecret(t *testing.T) {
	t.Parallel()
	ref := func(name, secret, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key}}}
	}
	p := pod(time.Now(), func(p *corev1.Pod) {
		p.Spec.Containers = []corev1.Container{{Name: "app", Env: []corev1.EnvVar{
			{Name: "PLAIN", Value: "x"}, ref("REF", "shop-nope-conn", "URL"), ref("BAD", "shop-db-conn", "URL"), ref("OK", "shop-db-conn", "DATABASE_URL")}}}
	})
	for msg, want := range map[string]string{
		`secret "shop-nope-conn" not found`:                     "Variable REF can't be read: shop-nope has no connection secret (shop-nope-conn); no addon has that name, or it isn't ready yet",
		`couldn't find key URL in Secret kuso/shop-db-conn`:     "Variable BAD can't be read: the secret shop-db-conn has no key URL",
		`secret "envfrom-only" not found`:                       "The secret envfrom-only doesn't exist",
		`container has runAsNonRoot and image will run as root`: "The container's configuration is invalid",
	} {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: msg}}}}
		is := ForPod(p, time.Now())
		if is == nil || is.Kind != KindConfig || is.Summary != want {
			t.Errorf("%s: %+v, want %q", msg, is, want)
		}
	}
}
