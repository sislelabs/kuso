package handlers

import (
	"strings"
	"testing"

	"kuso/server/internal/backup"
)

// The restore pod must be inside the project netpol (project label) to
// reach the destination DB, and needs public egress for the S3 artifact —
// the same pair the chart's scheduled backup CronJob pod carries.
func TestBuildRestoreJob_PodTemplateLabels(t *testing.T) {
	t.Parallel()

	job := buildRestoreJob("kuso-e2e", "e2e-db-restore-1", "e2e", "db", "db", "echo restore", nil)
	labels := job.Spec.Template.Labels
	if got := labels["kuso.sislelabs.com/project"]; got != "e2e" {
		t.Errorf("pod template kuso.sislelabs.com/project = %q, want e2e", got)
	}
	if got := labels["kuso.sislelabs.com/network-egress-public"]; got != "true" {
		t.Errorf("pod template network-egress-public = %q, want true", got)
	}
	if job.Namespace != "kuso-e2e" || job.Labels["kuso.sislelabs.com/addon"] != "db" {
		t.Errorf("job meta = ns %q labels %v", job.Namespace, job.Labels)
	}
	// :latest under IfNotPresent restored with whatever stale image the node
	// cached (pg16-only psql, no openssl). Releases pin a digest, which may
	// stay IfNotPresent; a bare tag must pull Always.
	want := backup.ImagePullPolicy(backup.Image())
	if p := job.Spec.Template.Spec.Containers[0].ImagePullPolicy; p != want {
		t.Errorf("restore image pull policy = %q, want %q", p, want)
	}
	s3 := (&BackupHandler{Namespace: "kuso"}).s3RestoreJob("kuso-restore-x", "k", "abc")
	if p := s3.Spec.Template.Spec.Containers[0].ImagePullPolicy; p != want {
		t.Errorf("control-plane S3 restore image pull policy = %q, want %q", p, want)
	}
}

func TestBuildRestoreJob_PostgresWaitsBeforeConnecting(t *testing.T) {
	t.Parallel()

	script, err := restoreScriptForKind("postgres")
	if err != nil {
		t.Fatal(err)
	}
	job := buildRestoreJob("kuso-e2e", "e2e-db-restore-1", "e2e", "db", "db", script, nil)
	args := job.Spec.Template.Spec.Containers[0].Args[0]
	wait := strings.Index(args, "pg_isready")
	apply := strings.Index(args, "psql -v ON_ERROR_STOP=1")
	if wait < 0 || wait > apply {
		t.Fatalf("restore Job connects before waiting for postgres (pg_isready at %d, psql at %d)", wait, apply)
	}
	if !strings.Contains(args, "until aws s3 cp") {
		t.Error("restore Job's S3 download has no retry")
	}
}

// A redis restore fetches in the backup image and loads in the addon's own,
// which gets the database credentials and nothing else.
func TestAddRedisLoader(t *testing.T) {
	t.Parallel()
	env := append(restoreConnEnv("redis", "e2e-cache", false), restoreS3Env("")...)
	job := buildRestoreJob("kuso-e2e", "e2e-cache-restore-1", "e2e", "cache", "cache", "fetch", env)
	addRedisLoader(job, "redis:8-alpine")
	pod := job.Spec.Template.Spec
	if len(pod.InitContainers) != 1 || pod.InitContainers[0].Args[0] != "fetch" || pod.InitContainers[0].Image != backup.Image() {
		t.Fatalf("init containers = %+v", pod.InitContainers)
	}
	if len(pod.Containers) != 1 || pod.Containers[0].Image != "redis:8-alpine" || pod.Containers[0].Args[0] != backup.RedisLoadScript {
		t.Fatalf("containers = %+v", pod.Containers)
	}
	for _, e := range pod.Containers[0].Env {
		if !strings.HasPrefix(e.Name, "REDIS_") {
			t.Errorf("the loader got %s", e.Name)
		}
	}
	if len(pod.Containers[0].Env) != 4 || pod.Containers[0].VolumeMounts[0] != pod.InitContainers[0].VolumeMounts[0] {
		t.Errorf("loader env/mounts = %+v", pod.Containers[0])
	}
}
