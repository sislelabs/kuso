package projects

import (
	"context"
	"path"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// ExecFieldVolumeMount: a disk that already holds files, mounted somewhere
// else in the container. On top of the app's code or its interpreter's
// module path, files users uploaded become code that runs with the
// service's secrets.
const ExecFieldVolumeMount = "volumes.mountPath"

// VolumeExecFields returns ExecFieldVolumeMount when next mounts a disk of
// svc that exists at another path: a volume it has, or one it had before
// (removing a volume and restoring a backup into a new one keep the disk).
// An unreadable cluster counts as one.
func VolumeExecFields(ctx context.Context, k *kube.Client, svc *kube.KusoService, next *[]VolumePatch) []string {
	if next == nil || svc == nil {
		return nil
	}
	have := map[string]string{}
	for _, v := range svc.Spec.Volumes {
		have[v.Name] = path.Clean(v.MountPath)
	}
	var added []string
	for _, v := range *next {
		at, ok := have[v.Name]
		if ok && at != path.Clean(v.MountPath) {
			return []string{ExecFieldVolumeMount}
		}
		if !ok {
			added = append(added, v.Name)
		}
	}
	if len(added) == 0 || k == nil || k.Clientset == nil {
		return nil
	}
	disks, err := k.Clientset.CoreV1().PersistentVolumeClaims(svc.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []string{ExecFieldVolumeMount}
	}
	for i := range disks.Items {
		for _, name := range added {
			// "<env CR>-<volume>", the env CR being "<service CR>-<env>".
			if strings.HasPrefix(disks.Items[i].Name, svc.Name+"-") && strings.HasSuffix(disks.Items[i].Name, "-"+name) {
				return []string{ExecFieldVolumeMount}
			}
		}
	}
	return nil
}
