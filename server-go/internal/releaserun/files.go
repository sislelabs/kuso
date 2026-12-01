package releaserun

import (
	"crypto/sha256"
	"encoding/hex"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
)

const filesVolume = "kuso-files"

// fileKey mirrors the chart's kusoenvironment.fileKey.
func fileKey(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "f" + hex.EncodeToString(sum[:])[:12]
}

// envFileVolumes mounts the env's files into a Job of it, the way the
// kusoenvironment chart does (templates/deployment.yaml). The chart renders
// the ConfigMap, so the pod of a new env waits for its first reconcile.
func envFileVolumes(env *kube.KusoEnvironment) ([]corev1.Volume, []corev1.VolumeMount) {
	if len(env.Spec.Files) == 0 {
		return nil, nil
	}
	var sources []corev1.VolumeProjection
	var mounts []corev1.VolumeMount
	for _, f := range env.Spec.Files {
		name := fileKey(f.Path)
		mode := int32(0o444)
		if f.Mode != 0 {
			mode = f.Mode
		}
		item := corev1.KeyToPath{Path: name, Mode: &mode}
		var src corev1.VolumeProjection
		if f.Secret != "" {
			item.Key = f.SecretKey
			src.Secret = &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: f.Secret}, Items: []corev1.KeyToPath{item}}
		} else {
			item.Key = name
			src.ConfigMap = &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: env.Name + "-files"}, Items: []corev1.KeyToPath{item}}
		}
		sources = append(sources, src)
		mounts = append(mounts, corev1.VolumeMount{Name: filesVolume, MountPath: f.Path, SubPath: name, ReadOnly: true})
	}
	return []corev1.Volume{{Name: filesVolume, VolumeSource: corev1.VolumeSource{
		Projected: &corev1.ProjectedVolumeSource{Sources: sources},
	}}}, mounts
}
