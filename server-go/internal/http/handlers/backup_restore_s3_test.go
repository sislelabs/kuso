package handlers

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

func adminRestoreRequest(body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/admin/restore", bytes.NewReader(body))
	c := &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}
	return req.WithContext(auth.WithClaimsForTest(req.Context(), c))
}

// A real control-plane dump is well over the 900 KiB a Secret can carry.
// It used to be a flat 413; now it goes through backup storage, and only
// says 413 when that storage isn't configured.
func TestRestoreUpload_LargeDumpNeedsBackupStorage(t *testing.T) {
	t.Parallel()
	h := NewBackupHandler(nil, &kube.Client{Clientset: kubefake.NewSimpleClientset()}, "kuso", slog.Default())
	rr := httptest.NewRecorder()
	h.Upload(rr, adminRestoreRequest(bytes.Repeat([]byte{0x1f}, secretRestoreMax+10)))
	if rr.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rr.Body.String(), "backup settings") {
		t.Fatalf("status=%d body=%s; want 413 naming backup settings", rr.Code, rr.Body.String())
	}
}

func TestRestoreUpload_SmallDumpKeepsSecretPath(t *testing.T) {
	t.Parallel()
	cs := kubefake.NewSimpleClientset()
	h := NewBackupHandler(nil, &kube.Client{Clientset: cs}, "kuso", slog.Default())
	rr := httptest.NewRecorder()
	h.Upload(rr, adminRestoreRequest(bytes.Repeat([]byte{0x1f}, 4096)))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s; want 202", rr.Code, rr.Body.String())
	}
	secs, _ := cs.CoreV1().Secrets("kuso").List(context.Background(), metav1.ListOptions{})
	if len(secs.Items) != 1 {
		t.Fatalf("want the dump in one Secret, got %d", len(secs.Items))
	}
	if o := secs.Items[0].OwnerReferences; len(o) != 1 || o[0].Kind != "Job" || !strings.HasPrefix(o[0].Name, "kuso-restore-") {
		t.Errorf("the dump is not owned by its Job: %+v", o)
	}
}

// data-3: a restore nobody polls still rolls kuso-server, once, and leaves
// no dump behind.
func TestRestoreFinisher_NeedsNoPoller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	done := metav1.NewTime(time.Now().Add(-time.Minute))
	labels := func(c string) map[string]string {
		return map[string]string{"app.kubernetes.io/name": "kuso-restore", "app.kubernetes.io/component": c}
	}
	var objs []runtime.Object
	add := func(stamp string, st *batchv1.JobStatus, age time.Duration) {
		if st != nil {
			objs = append(objs, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "kuso-restore-" + stamp, Namespace: "kuso", Labels: labels("job")}, Status: *st})
		}
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-restore-data-" + stamp, Namespace: "kuso", Labels: labels("data"),
			CreationTimestamp: metav1.NewTime(time.Now().Add(-age))}})
	}
	add("ok", &batchv1.JobStatus{Succeeded: 1, CompletionTime: &done}, 0)
	add("failed", &batchv1.JobStatus{Failed: 1}, 0)
	add("running", &batchv1.JobStatus{Active: 1}, 2*time.Hour)
	add("orphan", nil, 2*time.Hour)
	add("uploading", nil, 0)
	objs = append(objs, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "kuso-server", Namespace: "kuso"}})
	cs := kubefake.NewSimpleClientset(objs...)
	h := NewBackupHandler(nil, &kube.Client{Clientset: cs}, "kuso", slog.Default())
	restartedAt := func() string {
		d, err := cs.AppsV1().Deployments("kuso").Get(ctx, "kuso-server", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return d.Spec.Template.Annotations["kuso.sislelabs.com/restartedAt"]
	}

	h.dropOrphanedRestoreData(ctx)
	h.finishRestores(ctx)
	if got := restartedAt(); got != done.UTC().Format(time.RFC3339) {
		t.Errorf("restartedAt = %q, want the Job's completion", got)
	}
	secs, _ := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	var left []string
	for _, s := range secs.Items {
		left = append(left, strings.TrimPrefix(s.Name, "kuso-restore-data-"))
	}
	if got := strings.Join(left, " "); got != "running uploading" {
		t.Errorf("dumps left: %q, want those of the running and the starting restore", got)
	}

	// The next tick, or a client polling late, asks for nothing more.
	cs.ClearActions()
	h.finishRestores(ctx)
	for _, a := range cs.Actions() {
		if a.GetVerb() != "list" {
			t.Errorf("a finished restore was worked on again: %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

func TestS3RestoreJob_VerifiesBeforeApplying(t *testing.T) {
	t.Parallel()
	h := &BackupHandler{Namespace: "kuso"}
	job := h.s3RestoreJob("kuso-restore-x", restoreStagePrefix+"x.sql.gz", "abc")
	if job.Annotations[restoreKeyAnnotation] != restoreStagePrefix+"x.sql.gz" {
		t.Fatalf("staged key not recorded for cleanup: %v", job.Annotations)
	}
	script := job.Spec.Template.Spec.Containers[0].Args[0]
	check := strings.Index(script, `"${EXPECT_SHA256}"`)
	apply := strings.Index(script, "apply_dump /tmp")
	if check < 0 || apply < 0 || check > apply {
		t.Fatalf("checksum check (at %d) must precede psql (at %d)", check, apply)
	}
	env := map[string]bool{}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = true
	}
	for _, k := range []string{"KEY", "EXPECT_SHA256", "DSN", "BUCKET", "S3_ENDPOINT", "AWS_ACCESS_KEY_ID"} {
		if !env[k] {
			t.Errorf("job env missing %s", k)
		}
	}
}

// Both control-plane restore paths must apply atomically and against the
// primary: a non-atomic replay through the transaction pooler left tables
// recreated without their primary and foreign keys.
func TestControlPlaneRestore_AtomicAgainstPrimary(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	h := &BackupHandler{Namespace: "kuso"}
	s3Script := h.s3RestoreJob("kuso-restore-x", "k", "abc").Spec.Template.Spec.Containers[0].Args[0]
	for name, script := range map[string]string{"secret": secretRestoreScript, "s3": s3Script} {
		if !strings.Contains(script, "apply_dump ") || !strings.Contains(script, "one_transaction restore_sql") {
			t.Errorf("%s path does not apply through the single-transaction apply_dump", name)
		}
	}

	cases := map[string]string{
		"postgres://u:p%40x@kuso-pgbouncer:6432/kuso?sslmode=disable":                    "postgres://u:p%40x@kuso-postgres-rw:5432/kuso?sslmode=disable",
		"postgres://u:p@kuso-pgbouncer.kuso.svc.cluster.local:6432/kuso?sslmode=disable": "postgres://u:p@kuso-postgres-rw.kuso.svc.cluster.local:5432/kuso?sslmode=disable",
		"postgres://u:p@kuso-postgres-rw:5432/kuso?sslmode=disable":                      "postgres://u:p@kuso-postgres-rw:5432/kuso?sslmode=disable",
		"postgres://u:p@db.example.com:5432/kuso":                                        "postgres://u:p@db.example.com:5432/kuso",
	}
	for in, want := range cases {
		out, err := exec.Command("sh", "-c", controlPlaneApplyShell+`direct_dsn "$1"`, "sh", in).Output()
		if err != nil {
			t.Fatalf("direct_dsn %q: %v", in, err)
		}
		if string(out) != want {
			t.Errorf("direct_dsn(%q) = %q, want %q", in, out, want)
		}
	}
}
