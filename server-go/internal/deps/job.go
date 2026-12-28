package deps

import (
	"fmt"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RenovateImage is the pinned Renovate release (slim image: tools are
// installed on demand). KUSO_DEPS_IMAGE overrides it. hack/release.sh
// refreshes the digest on every ship.
const RenovateImage = "ghcr.io/renovatebot/renovate:44.257.9@sha256:d6b65ff3562dd499240b23d34ef806ec7e5fd2675e4236a027dfb36774f2aa75"

// DefaultAuthor is the commit author when the App's bot identity can't be
// looked up.
const DefaultAuthor = "kuso-deps <deps@kuso.invalid>"

const (
	appName           = "kuso-deps"
	labelInstallation = "kuso.sislelabs.com/deps-installation"
	// labelRunKind tells the daily run apart from manual and per-repo
	// runs: only the daily one counts towards "already ran today".
	labelRunKind = "kuso.sislelabs.com/deps-run"

	runScheduled = "scheduled"
	runManual    = "manual"
	runScoped    = "scoped" // manual, for the repos of one project or service
	runRepo      = "repo"

	tokenKey = "token"

	// jobDeadlineSeconds stays under the installation token's 1h TTL.
	jobDeadlineSeconds = 3300
	jobTTLSeconds      = 86400
	// renovateUID is the image's ubuntu user; containerbase expects group 0.
	renovateUID = 12021
)

func jobName(inst int64, now time.Time) string {
	return fmt.Sprintf("kuso-deps-%d-%d", inst, now.Unix())
}

type jobSpec struct {
	Name, Namespace, Image string
	InstallationID         int64
	Kind                   string
	Config                 []byte
	// Username and GitAuthor are the App's bot identity; empty when the
	// lookup failed, and the config's gitAuthor then applies.
	Username, GitAuthor string
}

func jobLabels(inst int64, kind string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       appName,
		"app.kubernetes.io/managed-by": "kuso-server",
		labelInstallation:              strconv.FormatInt(inst, 10),
		labelRunKind:                   kind,
	}
}

// buildJob renders one Renovate run. It carries no project label, so
// project NetworkPolicies don't select it; its egress is bounded by
// deploy/deps-egress.yaml. The token reaches it only through the Secret of
// the same name.
func buildJob(s jobSpec) *batchv1.Job {
	labels := jobLabels(s.InstallationID, s.Kind)
	env := []corev1.EnvVar{
		{Name: "RENOVATE_CONFIG", Value: string(s.Config)},
		{Name: "RENOVATE_PLATFORM", Value: "github"},
		{Name: "LOG_LEVEL", Value: "info"},
		{Name: "RENOVATE_BASE_DIR", Value: "/tmp/renovate"},
		{Name: "RENOVATE_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: s.Name},
			Key:                  tokenKey,
		}}},
	}
	if s.Username != "" {
		env = append(env, corev1.EnvVar{Name: "RENOVATE_USERNAME", Value: s.Username})
	}
	if s.GitAuthor != "" {
		env = append(env, corev1.EnvVar{Name: "RENOVATE_GIT_AUTHOR", Value: s.GitAuthor})
	}
	yes, no := true, false
	uid, gid := int64(renovateUID), int64(0)
	backoff := int32(0)
	deadline := int64(jobDeadlineSeconds)
	ttl := int32(jobTTLSeconds)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: s.Name, Namespace: s.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &no,
					EnableServiceLinks:           &no,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   &yes,
						RunAsUser:      &uid,
						RunAsGroup:     &gid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{{
							Weight: 100,
							Preference: corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
								Key: "node-role.kubernetes.io/control-plane", Operator: corev1.NodeSelectorOpDoesNotExist,
							}}},
						}},
					}},
					Containers: []corev1.Container{{
						Name:  "renovate",
						Image: s.Image,
						Env:   env,
						// The root filesystem stays writable: the slim image
						// installs package-manager tools under /opt/containerbase
						// on demand.
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &no,
							RunAsNonRoot:             &yes,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("250m"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("1"),
								// npm lockfile updates of a Next.js app OOM'd at 2Gi.
								corev1.ResourceMemory: resource.MustParse("4Gi"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
					}},
					Volumes: []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
				},
			},
		},
	}
}

func buildTokenSecret(name, namespace string, inst int64, kind, token string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: jobLabels(inst, kind)},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{tokenKey: []byte(token)},
	}
}
