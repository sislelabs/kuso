package addonop

import (
	"context"
	"os"
	"strings"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// annProc names the process that renews a kept lock. Its work ends with it,
// so what it held is free as soon as it is known to be gone instead of when
// the hold runs out.
const annProc = "kuso.sislelabs.com/operation-process"

var processID = uuid.NewString()

// Process names this server process, "" outside a pod.
func Process() string {
	if os.Getenv("KUBERNETES_SERVICE_HOST") == "" || os.Getenv("HOSTNAME") == "" {
		return ""
	}
	return os.Getenv("HOSTNAME") + "/" + processID
}

// ProcessGone reports whether the process that Process named has ended: its
// pod is gone, or it ran in this pod before this process did. Any doubt is
// "no".
func ProcessGone(ctx context.Context, cs kubernetes.Interface, proc string) bool {
	pod, id, ok := strings.Cut(proc, "/")
	if !ok || Process() == "" {
		return false
	}
	if pod == os.Getenv("HOSTNAME") {
		return id != processID
	}
	ns := os.Getenv("KUSO_NAMESPACE")
	if ns == "" {
		ns = "kuso"
	}
	_, err := cs.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	return apierrors.IsNotFound(err)
}
