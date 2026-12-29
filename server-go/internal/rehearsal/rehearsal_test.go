package rehearsal

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// memStore is the rehearsal table in memory, with the same rules.
type memStore struct {
	mu   sync.Mutex
	rows []db.Rehearsal
}

func (m *memStore) StartRehearsal(_ context.Context, in db.Rehearsal) (db.Rehearsal, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Env == in.Env && r.Image == in.Image && r.Live() {
			return r, false, nil
		}
	}
	for i := range m.rows {
		if m.rows[i].Env == in.Env && m.rows[i].Image == in.Image {
			m.rows[i].Superseded = true
		}
	}
	in.ID = int64(len(m.rows) + 1)
	in.Status = db.RehearsalPending
	in.CreatedAt = time.Now()
	m.rows = append(m.rows, in)
	return in, true, nil
}

func (m *memStore) LatestRehearsal(_ context.Context, env, image string) (db.Rehearsal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.rows) - 1; i >= 0; i-- {
		if r := m.rows[i]; r.Env == env && r.Image == image && !r.Superseded {
			return r, nil
		}
	}
	return db.Rehearsal{}, db.ErrRehearsalNotFound
}

func (m *memStore) GetRehearsal(_ context.Context, project, service string, id int64) (db.Rehearsal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == id && r.Project == project && r.Service == service {
			return r, nil
		}
	}
	return db.Rehearsal{}, db.ErrRehearsalNotFound
}

func (m *memStore) ListRehearsals(context.Context, string, string, int) ([]db.Rehearsal, error) {
	return nil, nil
}

func (m *memStore) UnfinishedRehearsals(context.Context) ([]db.Rehearsal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.Rehearsal
	for _, r := range m.rows {
		if !r.Cleaned {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) SaveRehearsal(_ context.Context, r db.Rehearsal) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		if m.rows[i].ID == r.ID {
			if !m.rows[i].Live() && m.rows[i].Status != r.Status {
				return db.ErrRehearsalNotFound
			}
			m.rows[i] = r
			return nil
		}
	}
	return db.ErrRehearsalNotFound
}

func (m *memStore) SupersedeFailedRehearsals(_ context.Context, project, service, image string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		r := &m.rows[i]
		if r.Project == project && r.Service == service && r.Image == image && (r.Status == db.RehearsalFailed || r.Status == db.RehearsalError) {
			r.Superseded = true
		}
	}
	return nil
}

func (m *memStore) get(t *testing.T, id int64) db.Rehearsal {
	t.Helper()
	r, err := m.GetRehearsal(context.Background(), "acme", "web", id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type cluster struct {
	dyn *dynamicfake.FakeDynamicClient
	cs  *kubefake.Clientset
	k   *kube.Client
}

func seed(t *testing.T, dyn *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, kind string, obj any) {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
	if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
		t.Fatalf("seed %s: %v", kind, err)
	}
}

func newCluster(t *testing.T, env *kube.KusoEnvironment, all ...kube.KusoAddon) *cluster {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
		kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList",
	})
	seed(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "kuso"}})
	seed(t, dyn, kube.GVREnvironments, "KusoEnvironment", env)
	for i := range all {
		seed(t, dyn, kube.GVRAddons, "KusoAddon", &all[i])
	}
	cs := kubefake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "acme-db-conn", Namespace: "kuso"}, Data: map[string][]byte{
			"POSTGRES_PASSWORD": []byte("prodpassword1"), "POSTGRES_HOST": []byte("acme-db"),
			"DATABASE_URL": []byte("postgres://kuso:prodpassword1@acme-db:5432/acme"),
		}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "acme-web-secrets", Namespace: "kuso"}, Data: map[string][]byte{
			"STRIPE_KEY": []byte("sk_live_abcdef123"),
		}},
	)
	return &cluster{dyn: dyn, cs: cs, k: &kube.Client{Dynamic: dyn, Clientset: cs}}
}

func newService(c *cluster, store Store) *Service {
	return &Service{
		Store: store, Kube: c.k, Addons: addons.New(c.k, "kuso"), Runner: releaserun.New(c.k),
		HomeNS: "kuso", Logger: slog.Default(), AwaitEvery: time.Millisecond,
	}
}

func getAddon(t *testing.T, c *cluster, name string) *kube.KusoAddon {
	t.Helper()
	a, err := c.k.GetKusoAddon(context.Background(), "kuso", name)
	if err != nil {
		return nil
	}
	return a
}

func finishJob(t *testing.T, c *cluster, name string, cond batchv1.JobConditionType) {
	t.Helper()
	jobs := c.cs.BatchV1().Jobs("kuso")
	j, err := jobs.Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("job %s: %v", name, err)
	}
	j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: cond, Status: corev1.ConditionTrue, Message: "done"})
	if _, err := jobs.UpdateStatus(context.Background(), j, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A whole rehearsal by dump: the copy is made from production, the hook's
// pod reads only the copy's credentials and has no internet, the evidence
// is recorded, and the copy goes away afterwards.
func TestTick_DumpRehearsalEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := prodEnv([]string{"acme-web-secrets", "acme-db-conn", "acme-cache-conn"})
	c := newCluster(t, env, addon("acme-db", "postgres"), addon("acme-cache", "redis"))
	store := &memStore{}
	s := newService(c, store)

	r, err := s.Start(ctx, env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "v2"}, "b1", "maya")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.Tick(ctx) // plan
	if got := store.get(t, r.ID); got.Status != db.RehearsalRunning || got.Step != stepCopying ||
		!slices.Equal(got.Result.NotMounted, []string{"cache"}) {
		t.Fatalf("after plan: %+v", got)
	}

	s.Tick(ctx) // create the copy
	copyFQN := addons.CRName("acme", copyShort("db", r.ID))
	cp := getAddon(t, c, copyFQN)
	if cp == nil {
		t.Fatalf("copy %s not created", copyFQN)
	}
	if cp.Labels[kube.LabelEnv] != kube.RehearsalScope || cp.Labels[kube.LabelRehearsal] != strconv.FormatInt(r.ID, 10) || cp.Spec.Backup != nil {
		t.Fatalf("copy labels=%v backup=%+v", cp.Labels, cp.Spec.Backup)
	}

	// The copy comes up.
	if _, err := c.cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: copyFQN + "-conn", Namespace: "kuso"},
		Data: map[string][]byte{"POSTGRES_PASSWORD": []byte("copypassword9"), "DATABASE_URL": []byte("postgres://kuso:copypassword9@" + copyFQN + "/acme")}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.cs.AppsV1().StatefulSets("kuso").Create(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: copyFQN, Namespace: "kuso"},
		Status: appsv1.StatefulSetStatus{ReadyReplicas: 1}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx) // start the dump
	seeds, _ := c.cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{LabelSelector: kube.LabelRehearsal + "=" + strconv.FormatInt(r.ID, 10)})
	if len(seeds.Items) != 1 || seeds.Items[0].Labels["kuso.sislelabs.com/source-addon"] != "db" {
		t.Fatalf("seed jobs = %+v", seeds.Items)
	}
	finishJob(t, c, seeds.Items[0].Name, batchv1.JobComplete)
	s.Tick(ctx) // copy done
	if got := store.get(t, r.ID); got.Step != stepRunning || got.Result.Copies[0].Method != methodDump || got.Result.Copies[0].DataAsOf == nil {
		t.Fatalf("after copy: %+v", got)
	}

	s.Tick(ctx) // start the hook
	name := jobName(env.Name, r.ID)
	job, err := c.cs.BatchV1().Jobs("kuso").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("rehearsal job: %v", err)
	}
	pod := job.Spec.Template
	if pod.Labels[kube.LabelEgressPublic] != "" || pod.Labels[kube.LabelEgressPlatformAPI] != "" {
		t.Fatalf("rehearsal pod may reach the internet: %v", pod.Labels)
	}
	if pod.Labels[kube.SubscriberLabelKey(copyFQN+"-conn")] != "true" || pod.Labels[kube.SubscriberLabelKey("acme-db-conn")] != "" ||
		pod.Labels[kube.LabelEnv] != kube.RehearsalScope {
		t.Fatalf("rehearsal pod isolation labels: %v", pod.Labels)
	}
	for _, ct := range append(slices.Clone(pod.Spec.InitContainers), pod.Spec.Containers...) {
		for _, f := range ct.EnvFrom {
			if f.SecretRef != nil && (f.SecretRef.Name == "acme-db-conn" || f.SecretRef.Name == "acme-cache-conn") {
				t.Fatalf("container %s mounts production's %s", ct.Name, f.SecretRef.Name)
			}
		}
	}
	samplers := 0
	for _, ct := range pod.Spec.InitContainers {
		if strings.HasPrefix(ct.Name, releaserun.SamplerContainerPrefix) {
			samplers++
			if ct.RestartPolicy == nil || *ct.RestartPolicy != corev1.ContainerRestartPolicyAlways {
				t.Fatalf("sampler %s is not a sidecar", ct.Name)
			}
		}
	}
	if samplers != 1 {
		t.Fatalf("samplers = %d, want one per copy", samplers)
	}

	// The hook fails after 41s.
	start := metav1.NewTime(time.Unix(1000, 0))
	if _, err := c.cs.CoreV1().Pods("kuso").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-x", Namespace: "kuso", Labels: map[string]string{"job-name": name}},
		Spec:       pod.Spec,
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "release", State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{ExitCode: 3, StartedAt: start, FinishedAt: metav1.NewTime(start.Add(41 * time.Second))},
		}}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	finishJob(t, c, name, batchv1.JobFailed)
	s.Tick(ctx) // evidence
	got := store.get(t, r.ID)
	if got.Status != db.RehearsalFailed || got.Result.ExitCode == nil || *got.Result.ExitCode != 3 || got.Result.DurationMs != 41000 {
		t.Fatalf("after hook: %+v", got)
	}
	if !strings.Contains(got.Message, "code 3") {
		t.Fatalf("message = %q", got.Message)
	}

	s.Tick(ctx) // cleanup
	if getAddon(t, c, copyFQN) != nil {
		t.Fatal("copy still there after cleanup")
	}
	if _, err := c.cs.BatchV1().Jobs("kuso").Get(ctx, name, metav1.GetOptions{}); err == nil {
		t.Fatal("rehearsal job still there after cleanup")
	}
	s.Tick(ctx)
	if got := store.get(t, r.ID); !got.Cleaned {
		t.Fatalf("not marked cleaned: %+v", got)
	}

	// The gate reads the failure back for that exact image.
	v, err := s.Await(ctx, env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "v2"})
	if err != nil || v.Passed || v.ExitCode != 3 || !strings.Contains(v.Message, "kuso release get acme web") {
		t.Fatalf("verdict = %+v, %v", v, err)
	}
}

// A service secret that still carries production's password would let the
// hook write to production, so nothing is copied and it is refused.
func TestTick_RefusesWhenAVariableStillReachesProduction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := prodEnv([]string{"acme-web-secrets", "acme-db-conn"},
		kube.KusoEnvVar{Name: "LEGACY_URL", Value: "postgres://kuso:prodpassword1@db.example/acme"})
	c := newCluster(t, env, addon("acme-db", "postgres"))
	store := &memStore{}
	s := newService(c, store)
	r, err := s.Start(ctx, env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "v2"}, "", "maya")
	if err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	got := store.get(t, r.ID)
	if got.Status != db.RehearsalError || !got.Cleaned || !strings.Contains(got.Message, "LEGACY_URL") {
		t.Fatalf("got %+v", got)
	}
	if getAddon(t, c, addons.CRName("acme", copyShort("db", r.ID))) != nil {
		t.Fatal("a copy was made for a refused rehearsal")
	}
}

// A file the hook's pod mounts is checked like a variable.
func TestTick_RefusesWhenAFileStillReachesProduction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := prodEnv([]string{"acme-web-secrets", "acme-db-conn"})
	env.Spec.Files = []kube.KusoEnvFile{{Path: "/app/config/database.yml", Content: "url: postgres://kuso:prodpassword1@db.example/acme\n"}}
	c := newCluster(t, env, addon("acme-db", "postgres"))
	store := &memStore{}
	s := newService(c, store)
	r, err := s.Start(ctx, env, &kube.KusoImage{Repository: "reg/acme/web", Tag: "v2"}, "", "maya")
	if err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	got := store.get(t, r.ID)
	if got.Status != db.RehearsalError || !strings.Contains(got.Message, "/app/config/database.yml") {
		t.Fatalf("got %+v", got)
	}
}

// The gate starts a rehearsal when the image has none and waits for it.
func TestAwait_StartsAndWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := prodEnv([]string{"acme-db-conn"})
	store := &memStore{}
	s := &Service{Store: store, AwaitEvery: time.Millisecond}
	img := &kube.KusoImage{Repository: "reg/acme/web", Tag: "v3"}
	done := make(chan releaserun.RehearsalVerdict, 1)
	go func() {
		v, err := s.Await(ctx, env, img)
		if err != nil {
			t.Error(err)
		}
		done <- v
	}()
	var r db.Rehearsal
	for i := 0; i < 1000; i++ {
		if got, err := store.LatestRehearsal(ctx, env.Name, img.Ref()); err == nil {
			r = got
			break
		}
		time.Sleep(time.Millisecond)
	}
	if r.ID == 0 {
		t.Fatal("Await did not start a rehearsal")
	}
	r.Status = db.RehearsalPassed
	if err := store.SaveRehearsal(ctx, r); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-done:
		if !v.Passed {
			t.Fatalf("verdict = %+v", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Await did not return")
	}
	raw, _ := json.Marshal(r)
	if !strings.Contains(string(raw), `"status":"passed"`) {
		t.Fatalf("json = %s", raw)
	}
}
