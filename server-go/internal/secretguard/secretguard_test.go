package secretguard

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

const secretName = "alpha-web-secrets"

func toU(t *testing.T, kind string, obj any) *unstructured.Unstructured {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetAPIVersion("application.kuso.sislelabs.com/v1alpha1")
	u.SetKind(kind)
	return u
}

func fixture(t *testing.T) (*Guard, *kube.Client, *[]notify.Event) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	labels := map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web"}
	svc := toU(t, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso", Labels: labels},
		Spec:       kube.KusoServiceSpec{Project: "alpha"},
	})
	env := toU(t, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso", Labels: map[string]string{
			kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production",
		}},
		Spec: kube.KusoEnvironmentSpec{EnvFromSecrets: []string{secretName, "alpha-db-conn"}},
	})
	if err := dyn.Tracker().Create(kube.GVRServices, svc, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := dyn.Tracker().Create(kube.GVREnvironments, env, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := kubefake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Data:       map[string][]byte{"MIGRATE_ON_BOOT": []byte("1"), "API_KEY": []byte("k")},
	})
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	var events []notify.Event
	return &Guard{Kube: kc, Namespace: "kuso", Notify: &feed{events: &events}}, kc, &events
}

// feed keeps the events, and closes a warn or error one by its index + 1.
type feed struct {
	events *[]notify.Event
	closed map[int64]bool
	down   bool
}

func (f *feed) Emit(e notify.Event) { *f.events = append(*f.events, e) }

func (f *feed) EmitDurable(e notify.Event) error {
	if f.down {
		return errors.New("database down")
	}
	f.Emit(e)
	return nil
}

func (f *feed) OpenEvents(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
	var out []db.NotificationEvent
	for i, e := range *f.events {
		if id := int64(i + 1); e.Severity == "error" && !f.closed[id] {
			out = append(out, db.NotificationEvent{ID: id, Title: e.Title, Extra: e.Extra})
		}
	}
	return out, nil
}

func (f *feed) CloseRows(_ notify.Event, rows []db.NotificationEvent) error {
	if f.closed == nil {
		f.closed = map[int64]bool{}
	}
	for _, r := range rows {
		f.closed[r.ID] = true
	}
	return nil
}

func (f *feed) openCount() int {
	rows, _ := f.OpenEvents(context.Background())
	return len(rows)
}

func TestSweep_FailedRestoreIsReportedOnceAndClosesWhenTheSecretIsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	refuse := true
	kc.Clientset.(*kubefake.Clientset).PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuse, nil, errors.New("apiserver timeout")
	})
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	f := g.Notify.(*feed)
	f.down = true
	_ = g.SweepNamespace(ctx, "kuso")
	f.down = false
	_ = g.SweepNamespace(ctx, "kuso")
	next := &Guard{Kube: kc, Namespace: "kuso", Notify: f}
	_ = next.SweepNamespace(ctx, "kuso")
	if len(*events) != 1 || f.openCount() != 1 {
		t.Fatalf("events = %+v, want the failure once", *events)
	}
	refuse = false
	if err := next.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if f.openCount() != 0 {
		t.Fatal("still open after the restore")
	}
}

// r5 M2: a variables Secret deleted out of band comes back with the values
// it held, and the deletion is reported.
func TestSweep_RestoresSecretDeletedOutsideKuso(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	sec, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("secret not restored: %v", err)
	}
	if string(sec.Data["MIGRATE_ON_BOOT"]) != "1" || string(sec.Data["API_KEY"]) != "k" {
		t.Errorf("restored data = %v", sec.Data)
	}
	if sec.Labels[kube.LabelProject] != "alpha" {
		t.Errorf("restored labels = %v", sec.Labels)
	}
	if len(*events) != 1 || (*events)[0].Severity != "info" || (*events)[0].Project != "alpha" {
		t.Fatalf("events = %+v", *events)
	}
	hist, err := kc.LoadConfigHistory(ctx, "kuso", "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	cm, _ := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, kube.ConfigHistorySecretName("alpha", "web"), metav1.GetOptions{})
	if got := kube.LiveSecretKeys(cm)[secretName]; len(got) != 2 {
		t.Errorf("key-name annotation = %v", got)
	}
	if _, ok := hist.LiveSecret(secretName); !ok {
		t.Error("copy gone after restore")
	}
}

// A project's delete removes its Secrets before its CRs: no restore, no page.
func TestSweep_ProjectBeingDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	proj := toU(t, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{
		Name: "alpha", Namespace: "kuso", Annotations: map[string]string{kube.AnnotationProjectDeleting: "true"},
	}})
	if _, err := kc.Dynamic.Resource(kube.GVRProjects).Namespace("kuso").Create(ctx, proj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	kc.ProjectNamespace = "kuso"
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("restored into a project being deleted: %v", err)
	}
	if len(*events) != 0 {
		t.Errorf("events = %+v", *events)
	}
}

// kuso's own delete (the last variable unset) must stay deleted.
func TestSweep_LeavesKusoDeleteAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := kc.DeleteManagedSecret(ctx, "kuso", "alpha", "web", secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("kuso's delete was undone: %v", err)
	}
	if len(*events) != 0 {
		t.Errorf("events = %+v", *events)
	}
}

// A copy of a Secret no env mounts any more is dropped, so a later mount of
// the same name never brings back old values.
func TestSweep_ForgetsUnmountedSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, _ := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	env, err := kc.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	env.Spec.EnvFromSecrets = []string{"alpha-db-conn"}
	if _, err := kc.UpdateKusoEnvironmentWithRetry(ctx, "kuso", env.Name, func(live *kube.KusoEnvironment) error {
		live.Spec.EnvFromSecrets = []string{"alpha-db-conn"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	hist, err := kc.LoadConfigHistory(ctx, "kuso", "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hist.LiveSecret(secretName); ok {
		t.Error("copy of an unmounted Secret kept")
	}
}

// SC-1: a Secret event sweeps only the services mounting that Secret.
func TestSweepChanged_OnlyServicesMountingTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepChanged(ctx, "kuso", map[string]bool{"beta-api-secrets": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a change to another Secret swept alpha/web: %v", err)
	}
	if err := g.SweepChanged(ctx, "kuso", map[string]bool{secretName: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("secret not restored: %v", err)
	}
	if len(*events) != 1 {
		t.Fatalf("events = %+v", *events)
	}
}

// A targeted sweep sees only the changed Secret: it must not forget the copy
// of another one the service still mounts.
func TestSweepChanged_KeepsOtherMountedCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, _ := fixture(t)
	scope := kube.EnvScopeSecretName("alpha", "web", "production")
	if _, err := kc.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(live *kube.KusoEnvironment) error {
		live.Spec.EnvFromSecrets = append(live.Spec.EnvFromSecrets, scope)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: scope, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Data:       map[string][]byte{"ONLY_PROD": []byte("1")},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepChanged(ctx, "kuso", map[string]bool{scope: true}); err != nil {
		t.Fatal(err)
	}
	hist, err := kc.LoadConfigHistory(ctx, "kuso", "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hist.LiveSecret(secretName); !ok {
		t.Error("targeted sweep of the env-scope Secret forgot the service Secret's copy")
	}
	if _, ok := hist.LiveSecret(scope); !ok {
		t.Error("env-scope Secret's copy missing")
	}
}

// R8-REL-2: the restore keeps the value-kind marks, and a copy the variable
// history shows is behind is reported as such, naming what to set again.
func TestRestore_KeepsAnnotationsAndNamesLostVariables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	const kinds = `{"MIGRATE_ON_BOOT":"plain:x"}`
	sec, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sec.Annotations = map[string]string{"kuso.sislelabs.com/env-value-kinds": kinds, "unrelated": "x"}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	g.MissingFromCopy = func(_ context.Context, _, _, _, _ string, data map[string][]byte) ([]string, error) {
		if _, ok := data["OPTEST2"]; !ok {
			return []string{"OPTEST2"}, nil
		}
		return nil, nil
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	got, err := kc.Clientset.CoreV1().Secrets("kuso").Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("secret not restored: %v", err)
	}
	if got.Annotations["kuso.sislelabs.com/env-value-kinds"] != kinds || got.Annotations["unrelated"] != "" {
		t.Errorf("restored annotations = %v", got.Annotations)
	}
	if len(*events) != 1 || (*events)[0].Severity != "error" || !strings.Contains((*events)[0].Description, "OPTEST2") {
		t.Fatalf("events = %+v, want an error naming OPTEST2", *events)
	}

	f := g.Notify.(*feed)
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if f.openCount() != 1 {
		t.Fatal("closed while OPTEST2 is still missing")
	}
	got.Data["OPTEST2"] = []byte("again")
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Update(ctx, got, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if f.openCount() != 0 {
		t.Fatal("still open after OPTEST2 was set again")
	}
}

// SECRACE: a sweep that read the Secret just before kuso deleted it on
// purpose used to write its copy back after DeleteManagedSecret dropped it,
// and the next sweep "restored" the Secret. The steps are interleaved by
// hand: the guard's read, kuso's delete, the guard's late write.
func TestDeleteManagedSecret_LateSweepWriteDoesNotRestoreIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, kc, events := fixture(t)
	secrets := kc.Clientset.CoreV1().Secrets("kuso")
	setUID := func(uid string) {
		t.Helper()
		sec, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sec.UID = types.UID(uid)
		if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	setUID("uid-1")
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	stale, err := kc.GetOwnedSecret(ctx, "kuso", "alpha", secretName)
	if err != nil {
		t.Fatal(err)
	}
	if err := kc.DeleteManagedSecret(ctx, "kuso", "alpha", "web", secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := kc.KeepLiveSecret(ctx, "kuso", "alpha", "web", secretName, stale); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Get(ctx, secretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a Secret kuso deleted on purpose came back: %v", err)
	}
	if len(*events) != 0 {
		t.Fatalf("events = %+v", *events)
	}

	// A new Secret of that name is guarded again.
	if _, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: "kuso", UID: "uid-2", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Data:       map[string][]byte{"API_KEY": []byte("k2")},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Delete(ctx, secretName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepNamespace(ctx, "kuso"); err != nil {
		t.Fatal(err)
	}
	if sec, err := secrets.Get(ctx, secretName, metav1.GetOptions{}); err != nil || string(sec.Data["API_KEY"]) != "k2" {
		t.Fatalf("the recreated Secret was not restored after an outside delete: %v %v", sec, err)
	}
}
