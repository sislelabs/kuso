package handlers

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
)

func cronRunsRouter(t *testing.T, objs ...runtime.Object) (http.Handler, *fake.Clientset) {
	t.Helper()
	return cronRunsRouterWith(t, nil, objs...)
}

// cronRunsRouterWith is cronRunsRouter with the crons changed by edit first.
func cronRunsRouterWith(t *testing.T, edit func(*kube.KusoCron), objs ...runtime.Object) (http.Handler, *fake.Clientset) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRCrons: "KusoCronList",
	})
	for _, c := range []kube.KusoCron{
		{ObjectMeta: metav1.ObjectMeta{Name: "shop-api-nightly"}, Spec: kube.KusoCronSpec{Project: "shop"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "shop-ping"}, Spec: kube.KusoCronSpec{Project: "shop"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "shop-two-ping"}, Spec: kube.KusoCronSpec{Project: "shop-two"}},
	} {
		if edit != nil {
			edit(&c)
		}
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&c)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRCrons.GroupVersion().WithKind("KusoCron"))
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(kube.GVRCrons, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	cs := fake.NewSimpleClientset(objs...)
	h := &CronsHandler{
		Svc:    crons.New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	r := chi.NewRouter()
	h.Mount(r)
	return r, cs
}

func cronRunsReq(h http.Handler, method, path string) *httptest.ResponseRecorder {
	ctx := auth.WithClaimsForTest(context.Background(), &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil).WithContext(ctx))
	return rec
}

func cronJobObj(name, image string, policy batchv1.ConcurrencyPolicy) *batchv1.CronJob {
	cj := backupCronJob()
	cj.Name = name
	cj.Spec.ConcurrencyPolicy = policy
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image = image
	return cj
}

func cronRunJob(name, owner string, done bool) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso",
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: owner}}}}
	if done {
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "Job has reached the specified backoff limit"}}
	}
	return j
}

func TestRunCron(t *testing.T) {
	t.Parallel()
	const path = "/api/projects/shop/services/api/crons/nightly/run"
	h, cs := cronRunsRouter(t, cronJobObj("shop-api-nightly", "reg/app:v1", batchv1.ForbidConcurrent), cronRunJob("old", "shop-api-nightly", true))
	if rec := cronRunsReq(h, http.MethodPost, path); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"name":"shop-api-nightly-manual-`) {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	jobs, _ := cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 2 {
		t.Fatalf("jobs = %d, want the old one plus the new one", len(jobs.Items))
	}
	if rec := cronRunsReq(h, http.MethodPost, path); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still going") {
		t.Errorf("overlap with Forbid: %d %s", rec.Code, rec.Body)
	}

	h, _ = cronRunsRouter(t, cronJobObj("shop-api-nightly", ":latest", batchv1.AllowConcurrent))
	if rec := cronRunsReq(h, http.MethodPost, path); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no built image") {
		t.Errorf("no image: %d %s", rec.Code, rec.Body)
	}
	h, _ = cronRunsRouter(t)
	if rec := cronRunsReq(h, http.MethodPost, path); rec.Code != http.StatusConflict {
		t.Errorf("not rendered yet: %d %s", rec.Code, rec.Body)
	}
	if rec := cronRunsReq(h, http.MethodPost, "/api/projects/shop/crons/nope/run"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown cron: %d %s", rec.Code, rec.Body)
	}
	if rec := cronRunsReq(h, http.MethodPost, "/api/projects/shop/crons/two-ping/run"); rec.Code != http.StatusNotFound {
		t.Errorf("another project's cron: %d %s", rec.Code, rec.Body)
	}
}

// A run right after an edit the operator hasn't rendered yet would copy
// the CronJob with the previous command: it is refused until it lands.
func TestRunCronRefusesUnappliedEdit(t *testing.T) {
	t.Parallel()
	const path = "/api/projects/shop/services/api/crons/nightly/run"
	at := func(ago time.Duration) *metav1.Time {
		return &metav1.Time{Time: time.Now().Add(-ago).Truncate(time.Second)}
	}
	fields := func(edit, render time.Duration) func(*kube.KusoCron) {
		return func(c *kube.KusoCron) {
			c.ManagedFields = []metav1.ManagedFieldsEntry{
				{Manager: "kuso-server", Operation: metav1.ManagedFieldsOperationUpdate, Time: at(edit)},
				{Manager: "helm-operator", Operation: metav1.ManagedFieldsOperationUpdate, Time: at(render)},
			}
		}
	}
	for _, tc := range []struct {
		name         string
		edit, render time.Duration
		want         int
	}{
		{"edited after the last render", 2 * time.Second, time.Minute, http.StatusConflict},
		{"rendered since", time.Minute, 2 * time.Second, http.StatusAccepted},
		{"edit that rendered nothing, long ago", 10 * time.Minute, time.Hour, http.StatusAccepted},
	} {
		h, cs := cronRunsRouterWith(t, fields(tc.edit, tc.render), cronJobObj("shop-api-nightly", "reg/app:v1", batchv1.AllowConcurrent))
		rec := cronRunsReq(h, http.MethodPost, path)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
		jobs, _ := cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
		if tc.want == http.StatusConflict && (len(jobs.Items) != 0 || !strings.Contains(rec.Body.String(), "set up on the cluster yet")) {
			t.Errorf("%s: %d jobs, %s", tc.name, len(jobs.Items), rec.Body)
		}
	}
}

func TestListCronRuns(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/name": "kusocron", "job-name": "mine"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 7, Reason: "Error"}}}}},
	}
	h, _ := cronRunsRouter(t, cronRunJob("mine", "shop-ping", true), cronRunJob("other", "shop-two-ping", true), pod)
	rec := cronRunsReq(h, http.MethodGet, "/api/projects/shop/crons/ping/runs")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"mine"`) || strings.Contains(body, `"other"`) ||
		!strings.Contains(body, `"phase":"Failed"`) || !strings.Contains(body, `"exitCode":7`) {
		t.Fatalf("runs: %d %s", rec.Code, body)
	}
	if rec := cronRunsReq(h, http.MethodGet, "/api/projects/shop/crons/ping/runs/mine/logs"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"lines":["fake logs"]`) {
		t.Errorf("logs: %d %s", rec.Code, rec.Body)
	}
	if rec := cronRunsReq(h, http.MethodGet, "/api/projects/shop/crons/ping/runs/other/logs"); rec.Code != http.StatusNotFound {
		t.Errorf("another cron's run: %d %s", rec.Code, rec.Body)
	}
}

func TestAddonJobs(t *testing.T) {
	t.Parallel()
	h := backupsHandlerWithAddons(t,
		&kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}})
	restore := cronRunJob("restore-1", "", true)
	restore.OwnerReferences = nil
	restore.Labels = map[string]string{"kuso.sislelabs.com/role": "restore", labelRestoreDest: "alpha-pg"}
	foreign := cronRunJob("restore-2", "", false)
	foreign.OwnerReferences = nil
	foreign.Labels = map[string]string{"kuso.sislelabs.com/role": "restore", labelRestoreDest: "beta-pg"}
	h.Kube.Clientset = fake.NewSimpleClientset(cronRunJob("backup-1", "alpha-pg-backup", false), restore, foreign)
	h.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	r := chi.NewRouter()
	h.Mount(r)
	rec := cronRunsReq(r, http.MethodGet, "/api/projects/alpha/addons/pg/backups/jobs")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"kind":"backup"`) || !strings.Contains(body, `"kind":"restore"`) || strings.Contains(body, "restore-2") {
		t.Fatalf("jobs: %d %s", rec.Code, body)
	}
	if rec := cronRunsReq(r, http.MethodGet, "/api/projects/alpha/addons/pg/backups/jobs/backup-1"); !strings.Contains(rec.Body.String(), `"phase":"Running"`) {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := cronRunsReq(r, http.MethodGet, "/api/projects/alpha/addons/pg/backups/jobs/restore-2"); rec.Code != http.StatusNotFound {
		t.Errorf("another addon's job: %d %s", rec.Code, rec.Body)
	}
}
