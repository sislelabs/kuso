package pgupgrade

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// fakeAddons is the real addons.Service with the parts that exec replaced.
type fakeAddons struct {
	*addons.Service
	readOnly  map[string]bool
	freezeErr error
	reading   []string
	blockers  []string
	haReady   bool
	prepared  []string
	prepErr   error
}

func (f *fakeAddons) HAReady(context.Context, string, string) (bool, error) { return f.haReady, nil }
func (f *fakeAddons) PrepareHATarget(_ context.Context, _, src, dst string) error {
	f.prepared = append(f.prepared, src+" "+dst)
	return f.prepErr
}

func (f *fakeAddons) SetReadOnly(_ context.Context, _, fqn string, on bool) error {
	if on && f.freezeErr != nil {
		return f.freezeErr
	}
	f.readOnly[fqn] = on
	return nil
}
func (f *fakeAddons) EnvsReading(context.Context, string, string) ([]string, error) {
	return f.reading, nil
}
func (f *fakeAddons) UpgradeBlockers(context.Context, string, *kube.KusoAddon) ([]string, error) {
	return f.blockers, nil
}

type switchCall struct{ from, to string }

type fakeSwitcher struct {
	calls []switchCall
	err   error
}

func (f *fakeSwitcher) SwitchAddon(_ context.Context, _, from, to string) ([]string, error) {
	f.calls = append(f.calls, switchCall{from, to})
	return []string{"web"}, f.err
}

type lab struct {
	t   *testing.T
	s   *Service
	a   *fakeAddons
	sw  *fakeSwitcher
	cs  *kubefake.Clientset
	now time.Time
}

func obj(kind string, v any) *unstructured.Unstructured {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(v)
	if err != nil {
		panic(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind(kind))
	return u
}

func newLab(t *testing.T, src kube.KusoAddonSpec) *lab {
	t.Helper()
	src.Project, src.Kind = "p", "postgres"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList",
	},
		obj("KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso"}}),
		obj("KusoAddon", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-db", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "p"}}, Spec: src}))
	cs := kubefake.NewClientset()
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	l := &lab{t: t, cs: cs, sw: &fakeSwitcher{}, now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
		a: &fakeAddons{Service: addons.New(kc, "kuso"), readOnly: map[string]bool{}}}
	l.s = &Service{Kube: kc, Addons: l.a, Switcher: l.sw, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return l.now }}
	return l
}

func (l *lab) tick() *View {
	l.t.Helper()
	l.now = l.now.Add(Interval)
	l.s.Tick(context.Background())
	v, err := l.s.Get(context.Background(), "p", "db")
	if err != nil {
		l.t.Fatal(err)
	}
	return v
}

func (l *lab) get(name string) *kube.KusoAddon {
	l.t.Helper()
	a, err := l.s.Kube.GetKusoAddon(context.Background(), "kuso", name)
	if err != nil {
		l.t.Fatal(err)
	}
	return a
}

func (l *lab) targetReady() {
	ctx := context.Background()
	_, _ = l.cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "p-db17-conn"}}, metav1.CreateOptions{})
	_, _ = l.cs.AppsV1().StatefulSets("kuso").Create(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "p-db17"}, Status: appsv1.StatefulSetStatus{ReadyReplicas: 1}}, metav1.CreateOptions{})
}

func (l *lab) finish(job string, cond batchv1.JobConditionType) {
	l.t.Helper()
	j, err := l.cs.BatchV1().Jobs("kuso").Get(context.Background(), job, metav1.GetOptions{})
	if err != nil {
		l.t.Fatal(err)
	}
	j.Status.Conditions = []batchv1.JobCondition{{Type: cond, Status: corev1.ConditionTrue}}
	if _, err := l.cs.BatchV1().Jobs("kuso").UpdateStatus(context.Background(), j, metav1.UpdateOptions{}); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) want(v *View, phase string) {
	l.t.Helper()
	if v.Phase != phase {
		l.t.Fatalf("phase = %s (%s), want %s", v.Phase, v.Message, phase)
	}
}

func (l *lab) toCopied() *View {
	l.t.Helper()
	v, err := l.s.Start(context.Background(), "p", "db", Request{To: "17", Into: "db17"})
	if err != nil {
		l.t.Fatal(err)
	}
	l.want(v, Starting)
	l.want(l.tick(), Starting)
	l.targetReady()
	v = l.tick()
	l.want(v, Copying)
	l.finish(v.Job, batchv1.JobComplete)
	v = l.tick()
	l.want(v, Copied)
	return v
}

func TestUpgrade_CopyThenSwitchThenRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := newLab(t, kube.KusoAddonSpec{Version: "16", Size: "medium", StorageSize: "30Gi", TLS: "require", Database: "app", Variant: "pgvector",
		Pooler: &kube.KusoAddonPooler{Enabled: true, PoolSize: 6}, Resources: map[string]any{"limits": map[string]any{"cpu": "3"}},
		Backup:    &kube.KusoBackup{Schedule: "0 2 * * *", RetentionDays: 9, PITR: &kube.KusoBackupPITR{Enabled: true}},
		PublicTCP: &kube.KusoAddonPublicTCP{Enabled: true, Port: 30000}})
	v := l.toCopied()
	if len(v.Warnings) != 2 {
		t.Errorf("warnings = %v, want pitr and public tcp", v.Warnings)
	}
	got := l.get("p-db17")
	sp := got.Spec
	if sp.Version != "17" || sp.Size != "medium" || sp.StorageSize != "30Gi" || sp.TLS != "require" || sp.Database != "app" || sp.Variant != "pgvector" ||
		sp.Pooler == nil || sp.Pooler.PoolSize != 6 || sp.Resources["limits"] == nil || sp.Backup == nil || sp.Backup.Schedule != "0 2 * * *" || sp.Backup.RetentionDays != 9 ||
		!sp.AppRole || sp.ImagePin == nil || sp.ImagePin.Image != "pgvector/pgvector:pg17" {
		t.Errorf("target spec = %+v", sp)
	}
	if sp.Backup.PITR != nil || sp.PublicTCP != nil || got.AutoMounts() {
		t.Errorf("pitr %v, publicTCP %v, automounts %t", sp.Backup.PITR, sp.PublicTCP, got.AutoMounts())
	}
	if len(l.sw.calls) != 0 || len(l.a.readOnly) != 0 {
		t.Fatalf("a copy must touch nothing: %v %v", l.sw.calls, l.a.readOnly)
	}

	l.now = l.now.Add(time.Minute)
	v, err := l.s.Switch(ctx, "p", "db", Replace{})
	if err != nil {
		t.Fatal(err)
	}
	first := v.Job
	l.want(v, Freezing)
	l.want(l.tick(), FinalCopying)
	if !l.a.readOnly["p-db"] || l.get("p-db").Annotations[kube.AnnotationFrozenFor] != "p-db17" {
		t.Error("the source is not read-only during the final copy")
	}
	j, _ := l.cs.BatchV1().Jobs("kuso").Get(ctx, first, metav1.GetOptions{})
	if env := fmt.Sprint(j.Spec.Template.Spec.Containers[0].Env); !strings.Contains(env, "UPGRADE_FROZEN") || !strings.Contains(env, "p-db-conn") || !strings.Contains(env, "p-db17-admin") {
		t.Errorf("final copy env = %s", env)
	}
	if l.want(l.tick(), FinalCopying); len(l.sw.calls) != 0 {
		t.Error("switched before the final copy finished")
	}
	l.finish(first, batchv1.JobComplete)
	l.want(l.tick(), Switching)
	// Envs lag behind their service: not done until none reads the old one.
	l.a.reading = []string{"p-web-production"}
	v = l.tick()
	l.want(v, Switching)
	if !strings.Contains(v.Message, "p-web-production") {
		t.Errorf("message = %q", v.Message)
	}
	l.a.reading = nil
	v = l.tick()
	l.want(v, Switched)
	if l.sw.calls[0] != (switchCall{"db", "db17"}) || len(v.Services) != 1 {
		t.Errorf("calls = %v services = %v", l.sw.calls, v.Services)
	}
	if !l.get("p-db17").AutoMounts() || l.get("p-db").AutoMounts() {
		t.Error("the new addon must be the mounted one")
	}
	if l.tick(); !l.a.readOnly["p-db"] {
		t.Error("the source must stay read-only after the switch")
	}

	if v, err = l.s.Rollback(ctx, "p", "db17"); err != nil {
		t.Fatal(err)
	}
	l.want(v, RollingBack)
	l.want(l.tick(), RolledBack)
	if l.a.readOnly["p-db"] || l.get("p-db").Annotations[kube.AnnotationFrozenFor] != "" {
		t.Error("the source is still read-only after the rollback")
	}
	if last := l.sw.calls[len(l.sw.calls)-1]; last != (switchCall{"db17", "db"}) {
		t.Errorf("rollback moved %v", last)
	}
	if l.get("p-db17").AutoMounts() || !l.get("p-db").AutoMounts() {
		t.Error("the old addon must be the mounted one again")
	}
}

// Into HA: no variant, every instance up before the first copy, and the
// extensions made ahead of each copy, since its role can't make them.
func TestUpgrade_IntoHA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := newLab(t, kube.KusoAddonSpec{Version: "16", Variant: "pgvector", TLS: "require"})
	v, err := l.s.Start(ctx, "p", "db", Request{Into: "db-ha", HA: true})
	if err != nil {
		t.Fatal(err)
	}
	if sp := l.get("p-db-ha").Spec; !sp.HA || sp.Variant != "" || sp.Version != "16" || sp.TLS != "require" || sp.AppRole || !v.TargetHA {
		t.Errorf("target spec = %+v", sp)
	}
	step := func(want string) *View {
		t.Helper()
		l.now = l.now.Add(time.Second)
		l.s.Tick(ctx)
		if v, err = l.s.Get(ctx, "p", "db"); err != nil || v.Phase != want {
			t.Fatalf("phase %v %v, want %s", v, err, want)
		}
		return v
	}
	if step(Starting); len(l.a.prepared) != 0 {
		t.Error("prepared before the cluster was up")
	}
	conn := func() {
		_, _ = l.cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "p-db-ha-conn"}}, metav1.CreateOptions{})
	}
	conn()
	if step(Starting); len(l.a.prepared) != 0 {
		t.Error("prepared before every instance was up")
	}
	l.a.haReady = true
	step(Copying)
	l.finish(v.Job, batchv1.JobComplete)
	step(Copied)
	if v, err = l.s.Switch(ctx, "p", "db", Replace{}); err != nil {
		t.Fatal(err)
	}
	step(FinalCopying)
	if want := []string{"p-db p-db-ha", "p-db p-db-ha"}; !slices.Equal(l.a.prepared, want) {
		t.Errorf("prepared %v, want %v", l.a.prepared, want)
	}

	// An extension the cluster's image lacks ends the copy instead of being
	// retried for ever.
	l = newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.a.haReady, l.a.prepErr = true, addons.ErrExtension
	conn()
	if _, err := l.s.Start(ctx, "p", "db", Request{Into: "db-ha", HA: true}); err != nil {
		t.Fatal(err)
	}
	step(Failed)
}

// Whatever goes wrong before services move, the source ends up writable.
func TestUpgrade_FailedSwitchThawsSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.toCopied()
	l.now = l.now.Add(time.Minute)
	v, err := l.s.Switch(ctx, "p", "db", Replace{})
	if err != nil {
		t.Fatal(err)
	}
	l.want(l.tick(), FinalCopying)
	if !l.tick().SourceReadOnly {
		t.Error("a frozen source is not shown as read-only")
	}
	l.finish(v.Job, batchv1.JobFailed)
	failed := l.tick()
	l.want(failed, SwitchFailed)
	if l.a.readOnly["p-db"] || failed.SourceReadOnly {
		t.Error("announced as failed while the source still refuses writes")
	}
	l.tick()
	if l.a.readOnly["p-db"] || l.get("p-db").Annotations[kube.AnnotationFrozenFor] != "" || len(l.sw.calls) != 0 {
		t.Errorf("readOnly %v calls %v", l.a.readOnly, l.sw.calls)
	}

	// The new addon deleted in the middle of a switch.
	l.now = l.now.Add(time.Minute)
	if _, err := l.s.Switch(ctx, "p", "db", Replace{}); err != nil {
		t.Fatal(err)
	}
	l.want(l.tick(), FinalCopying)
	if !l.a.readOnly["p-db"] {
		t.Fatal("not frozen")
	}
	if err := l.s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Delete(ctx, "p-db17", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	l.s.Tick(ctx)
	if l.a.readOnly["p-db"] {
		t.Error("a deleted target left the source read-only")
	}
}

// An environment made while the final copy ran would stay paired with the
// old addon, so the switch stops before anything moves.
func TestUpgrade_BlockerDuringFinalCopy(t *testing.T) {
	t.Parallel()
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.toCopied()
	l.now = l.now.Add(time.Minute)
	v, err := l.s.Switch(context.Background(), "p", "db", Replace{})
	if err != nil {
		t.Fatal(err)
	}
	l.want(l.tick(), FinalCopying)
	l.a.blockers = []string{"environment staging has its own copy of it"}
	l.finish(v.Job, batchv1.JobComplete)
	v = l.tick()
	l.want(v, SwitchFailed)
	l.tick()
	if !strings.Contains(v.Message, "staging") || len(l.sw.calls) != 0 || l.a.readOnly["p-db"] {
		t.Errorf("message %q calls %v readOnly %v", v.Message, l.sw.calls, l.a.readOnly)
	}
}

// The source deleted while services move: the target has the only data left,
// and some services may already use it.
func TestUpgrade_SourceDeletedWhileSwitching(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{Switching, RollingBack} {
		l := newLab(t, kube.KusoAddonSpec{Version: "16"})
		l.toCopied()
		ctx := context.Background()
		if _, err := l.s.Kube.UpdateKusoAddonWithRetry(ctx, "kuso", "p-db17", func(a *kube.KusoAddon) error {
			a.Annotations[stateAnnotation] = encode(State{Phase: phase, Source: "p-db", Since: l.now})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Delete(ctx, "p-db", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		l.s.Tick(ctx)
		st, _ := stateOf(l.get("p-db17"))
		if st.Phase != Switched || !strings.Contains(st.Message, "no way back") || len(st.Warnings) != 1 || len(l.sw.calls) != 1 || l.sw.calls[0] != (switchCall{"db", "db17"}) {
			t.Errorf("%s: %+v calls %v", phase, st, l.sw.calls)
		}
		if !l.get("p-db17").AutoMounts() {
			t.Errorf("%s: the addon that is left is not mounted", phase)
		}
	}
}

func TestUpgrade_FreezeFailureGivesUp(t *testing.T) {
	t.Parallel()
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.toCopied()
	l.a.freezeErr = errors.New("no pod")
	if _, err := l.s.Switch(context.Background(), "p", "db", Replace{}); err != nil {
		t.Fatal(err)
	}
	l.want(l.tick(), Freezing)
	l.now = l.now.Add(freezeBudget)
	l.want(l.tick(), SwitchFailed)
}

func TestUpgrade_Refusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		src kube.KusoAddonSpec
		req Request
	}{
		"ha":        {kube.KusoAddonSpec{Version: "16", HA: true}, Request{To: "17", Into: "db17"}},
		"external":  {kube.KusoAddonSpec{External: &kube.KusoAddonExternal{SecretName: "x"}}, Request{To: "17", Into: "db17"}},
		"instance":  {kube.KusoAddonSpec{UseInstanceAddon: "pg"}, Request{To: "17", Into: "db17"}},
		"downgrade": {kube.KusoAddonSpec{Version: "18"}, Request{To: "17", Into: "db17"}},
		"too new":   {kube.KusoAddonSpec{Version: "16"}, Request{To: "19", Into: "db17"}},
		"postgis":   {kube.KusoAddonSpec{Version: "16", Variant: "postgis"}, Request{Into: "db-ha", HA: true}},
		"no name":   {kube.KusoAddonSpec{Version: "16"}, Request{To: "17"}},
	} {
		if _, err := newLab(t, c.src).s.Start(ctx, "p", "db", c.req); !errors.Is(err, addons.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	if _, err := l.s.Start(ctx, "p", "db", Request{To: "17", Into: "db"}); !errors.Is(err, addons.ErrConflict) {
		t.Errorf("into itself: %v", err)
	}
	l.toCopied()
	if _, err := l.s.Rollback(ctx, "p", "db"); !errors.Is(err, addons.ErrConflict) {
		t.Errorf("rollback before a switch: %v", err)
	}
	l.a.blockers = []string{"environment staging has its own copy of it"}
	if _, err := l.s.Switch(ctx, "p", "db", Replace{}); !errors.Is(err, addons.ErrConflict) || !strings.Contains(err.Error(), "staging") {
		t.Errorf("blocked switch: %v", err)
	}
	if l.want(l.tick(), Copied); len(l.a.readOnly) != 0 {
		t.Error("a refused switch touched the source")
	}
}

// State names another addon, so a forged one must not reach a foreign project.
func TestUpgrade_ForeignSourceRefused(t *testing.T) {
	t.Parallel()
	l := newLab(t, kube.KusoAddonSpec{Version: "16"})
	l.toCopied()
	_, err := l.s.Kube.UpdateKusoAddonWithRetry(context.Background(), "kuso", "p-db17", func(a *kube.KusoAddon) error {
		a.Spec.Project = "other"
		a.Annotations[stateAnnotation] = encode(State{Phase: Freezing, Source: "p-db", Since: l.now})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	l.s.Tick(context.Background())
	if st, _ := stateOf(l.get("p-db17")); st.Phase != Failed || len(l.a.readOnly) != 0 {
		t.Errorf("phase %s readOnly %v", st.Phase, l.a.readOnly)
	}
}

func TestParseResult(t *testing.T) {
	t.Parallel()
	var st State
	parseResult("==> comparing\nUPGRADE_DRIFT: 2\nUPGRADE_RESULT tables=3 rows=41\n", &st)
	if st.Tables == nil || *st.Tables != 3 || *st.Rows != 41 || !st.Drift {
		t.Errorf("%+v", st)
	}
}

// An upgrade doesn't start next to what it would break, on either side.
func TestUpgrade_RefusedWhileAnotherOperationRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	restore := func(l *lab, dest string) {
		l.t.Helper()
		if _, err := l.cs.BatchV1().Jobs("kuso").Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r-" + dest, Labels: map[string]string{
			"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": dest}}}, metav1.CreateOptions{}); err != nil {
			l.t.Fatal(err)
		}
	}
	copied := func(t *testing.T) *lab {
		l := newLab(t, kube.KusoAddonSpec{Version: "16"})
		if _, err := l.s.Start(ctx, "p", "db", Request{To: "17", Into: "db17"}); err != nil {
			t.Fatal(err)
		}
		l.targetReady()
		l.want(l.tick(), Copying)
		l.finish(stateJob(l), batchv1.JobComplete)
		l.want(l.tick(), Copied)
		return l
	}
	t.Run("start", func(t *testing.T) {
		l := newLab(t, kube.KusoAddonSpec{Version: "16"})
		restore(l, "p-db")
		if _, err := l.s.Start(ctx, "p", "db", Request{To: "17", Into: "db17"}); !errors.Is(err, addonop.ErrBusy) || !errors.Is(err, addons.ErrConflict) {
			t.Errorf("err = %v", err)
		}
	})
	for _, dest := range []string{"p-db", "p-db17"} {
		t.Run("switch, restore into "+dest, func(t *testing.T) {
			l := copied(t)
			restore(l, dest)
			if _, err := l.s.Switch(ctx, "p", "db", Replace{}); !errors.Is(err, addonop.ErrBusy) {
				t.Errorf("err = %v", err)
			}
			if _, err := l.s.Start(ctx, "p", "db", Request{Into: "db17"}); !errors.Is(err, addonop.ErrBusy) {
				t.Errorf("copy again: err = %v", err)
			}
		})
		t.Run("restore into "+dest+" during the switch", func(t *testing.T) {
			l := copied(t)
			if _, err := l.s.Switch(ctx, "p", "db", Replace{}); err != nil {
				t.Fatal(err)
			}
			if _, err := addonop.For(l.s.Kube).Begin(ctx, "kuso", dest, addonop.Restore, time.Minute); !errors.Is(err, addonop.ErrBusy) {
				t.Errorf("err = %v", err)
			}
		})
	}
	t.Run("rollback", func(t *testing.T) {
		l := copied(t)
		if _, err := l.s.Switch(ctx, "p", "db", Replace{}); err != nil {
			t.Fatal(err)
		}
		l.want(l.tick(), FinalCopying)
		l.finish(stateJob(l), batchv1.JobComplete)
		l.want(l.tick(), Switching)
		l.want(l.tick(), Switched)
		restore(l, "p-db17")
		if _, err := l.s.Rollback(ctx, "p", "db"); !errors.Is(err, addonop.ErrBusy) {
			t.Errorf("err = %v", err)
		}
	})
}

func stateJob(l *lab) string {
	st, _ := stateOf(l.get("p-db17"))
	return st.Job
}

func TestUpgradePhasesMatchAddonop(t *testing.T) {
	t.Parallel()
	for _, p := range []string{Starting, Copying, Copied, Failed, Freezing, FinalCopying, Switching, Switched, SwitchFailed, RollingBack, RolledBack} {
		if (addonop.UpgradePhase(p) != "") != Busy(p) {
			t.Errorf("%s: addonop says %q, Busy says %t", p, addonop.UpgradePhase(p), Busy(p))
		}
	}
}
