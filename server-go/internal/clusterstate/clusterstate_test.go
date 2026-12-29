package clusterstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func dyn(t *testing.T, objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	lists := map[schema.GroupVersionResource]string{}
	for _, k := range kinds {
		lists[k.gvr] = k.kind + "List"
	}
	d := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	for _, o := range objs {
		for _, k := range kinds {
			if k.kind == o.GetKind() {
				if err := d.Tracker().Create(k.gvr, o, o.GetNamespace()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// The fake doesn't assign UIDs or creation times.
	d.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		u := a.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured)
		u.SetUID("new-" + u.GetUID() + "x")
		u.SetCreationTimestamp(metav1.Now())
		return false, nil, nil
	})
	return d
}

func cr(kind, ns, name string, spec map[string]any, owners ...metav1.OwnerReference) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": spec, "status": map[string]any{"x": "y"}}}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: kube.GroupName, Version: kube.Version, Kind: kind})
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID("old-uid")
	u.SetResourceVersion("42")
	u.SetFinalizers([]string{"helm.sdk.operatorframework.io/uninstall-release"})
	u.SetOwnerReferences(owners)
	return u
}

func sec(ns, name string, data string, mut ...func(*corev1.Secret)) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: map[string][]byte{"v": []byte(data)}}
	for _, m := range mut {
		m(s)
	}
	return s
}

func ref(kind, name string) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: kube.GroupName + "/" + kube.Version, Kind: kind, Name: name, UID: "old-uid"}
}

func sourceCluster(t *testing.T) *kube.Client {
	typ := func(st corev1.SecretType) func(*corev1.Secret) { return func(s *corev1.Secret) { s.Type = st } }
	own := func(o metav1.OwnerReference) func(*corev1.Secret) {
		return func(s *corev1.Secret) { s.OwnerReferences = []metav1.OwnerReference{o} }
	}
	return &kube.Client{
		Dynamic: dyn(t,
			cr("KusoProject", "kuso", "shop", map[string]any{"namespace": "shop-ns"}),
			cr("KusoService", "shop-ns", "shop-web", map[string]any{"port": int64(80)}),
			cr("KusoEnvironment", "shop-ns", "shop-web-production", map[string]any{"a": "b"}, ref("KusoService", "shop-web"), ref("KusoProject", "gone")),
			cr("KusoAddon", "shop-ns", "shop-db", map[string]any{"kind": "postgres"})),
		Clientset: kubefake.NewSimpleClientset(
			sec("kuso", "kuso-github-app", "app-key"),
			sec("kuso", "kuso-instance-shared", "dsn"),
			sec("kuso", "kuso-server-secrets", "old-jwt"),
			sec("kuso", "kuso-postgres-backup", "s3"),
			sec("kuso", "kuso-postgres-app", "no"),
			sec("kuso", "kuso-registry-push", "no"),
			sec("kuso", kube.ControlPlaneBackupKeySecret, "no"),
			sec("shop-ns", "shop-web-secrets", "STRIPE=1"),
			sec("shop-ns", "shop-db-conn", "pw"),
			sec("shop-ns", "shop-web-production-access", "pw", own(ref("KusoEnvironment", "shop-web-production"))),
			sec("shop-ns", "sh.helm.release.v1.x", "no", typ("helm.sh/release.v1")),
			sec("shop-ns", "job-copy", "no", own(metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: "j"})),
			sec("elsewhere", "not-ours", "no"),
		),
	}
}

// Collect, seal, open and restore into an empty cluster: every Secret and CR
// comes back, linked to the new objects, and nothing existing is touched.
func TestArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := sourceCluster(t)
	a, err := Collect(ctx, src, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range a.Secrets {
		names = append(names, s.Namespace+"/"+s.Name)
	}
	slices.Sort(names)
	want := "kuso/kuso-github-app kuso/kuso-instance-shared kuso/kuso-postgres-backup kuso/kuso-server-secrets shop-ns/shop-db-conn shop-ns/shop-web-production-access shop-ns/shop-web-secrets"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("archived secrets = %s\nwant %s", got, want)
	}
	sealed, err := Seal(a, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"app-key", "STRIPE"} {
		if bytes.Contains(sealed, []byte(plain)) {
			t.Error("the archive is not encrypted")
		}
	}
	if _, err := Open(bytes.NewReader(sealed), "key-2"); !errors.Is(err, ErrWrongKey) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := Open(bytes.NewReader(sealed[:len(sealed)/2]), "key-1"); err == nil {
		t.Error("a truncated archive opened")
	}
	if a, err = Open(bytes.NewReader(sealed), "key-1"); err != nil {
		t.Fatal(err)
	}

	newJWT := sec("kuso", "kuso-server-secrets", "new-jwt")
	dst := &kube.Client{Dynamic: dyn(t), Clientset: kubefake.NewSimpleClientset(newJWT, sec("kuso", "kuso-github-app", "app-key"))}
	rep, err := Restore(ctx, dst, "kuso", a, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if l, _ := dst.Clientset.CoreV1().Secrets("shop-ns").List(ctx, metav1.ListOptions{}); len(l.Items) != 0 || len(rep.Created) != 9 {
		t.Errorf("dry run wrote %d secrets; report %+v", len(l.Items), rep)
	}
	if rep, err = Restore(ctx, dst, "kuso", a, Options{}); err != nil {
		t.Fatal(err)
	}
	if len(rep.Failed) != 0 || !slices.Equal(rep.Kept, []string{"Secret kuso/kuso-server-secrets"}) || !slices.Equal(rep.Unchanged, []string{"Secret kuso/kuso-github-app"}) {
		t.Errorf("report = %+v", rep)
	}
	get := func(ns, name string) *corev1.Secret {
		t.Helper()
		s, err := dst.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if string(get("kuso", "kuso-server-secrets").Data["v"]) != "new-jwt" || string(get("shop-ns", "shop-db-conn").Data["v"]) != "pw" {
		t.Error("secret data wrong after restore")
	}
	env, err := dst.Dynamic.Resource(kube.GVREnvironments).Namespace("shop-ns").Get(ctx, "shop-web-production", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := env.GetOwnerReferences(); len(o) != 1 || o[0].Name != "shop-web" || o[0].UID == "old-uid" || o[0].UID == "" {
		t.Errorf("env owners = %+v (a dangling UID gets it garbage-collected)", o)
	}
	if env.GetResourceVersion() == "42" || len(env.GetFinalizers()) != 0 || env.Object["status"] != nil {
		t.Errorf("server-owned fields restored: %+v", env.Object)
	}
	if o := get("shop-ns", "shop-web-production-access").OwnerReferences; len(o) != 1 || o[0].UID != env.GetUID() {
		t.Errorf("secret owners = %+v, env uid %s", o, env.GetUID())
	}
	if _, err := dst.Clientset.CoreV1().Namespaces().Get(ctx, "shop-ns", metav1.GetOptions{}); err != nil {
		t.Errorf("project namespace: %v", err)
	}
	// Again: nothing to do, except what is asked for by name.
	if rep, err = Restore(ctx, dst, "kuso", a, Options{Overwrite: map[string]bool{"kuso/kuso-server-secrets": true}}); err != nil || len(rep.Created) != 0 || !slices.Equal(rep.Overwritten, []string{"Secret kuso/kuso-server-secrets"}) {
		t.Errorf("second restore = %+v %v", rep, err)
	}
	if string(get("kuso", "kuso-server-secrets").Data["v"]) != "old-jwt" {
		t.Error("named secret not overwritten")
	}
	if _, err := Restore(ctx, dst, "other", a, Options{}); err == nil {
		t.Error("an archive from another home namespace was accepted")
	}
}

// A tampered archive can't reach outside kuso's own namespaces and kinds.
func TestRestore_RefusesForeignObjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dst := &kube.Client{Dynamic: dyn(t), Clientset: kubefake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}})}
	evil := cr("KusoProject", "kube-system", "x", nil)
	evil2 := cr("Deployment", "kuso", "x", nil)
	rep, err := Restore(ctx, dst, "kuso", &Archive{HomeNamespace: "kuso", Namespaces: []string{"kuso", "kube-system"},
		Secrets: []Secret{{Namespace: "kube-system", Name: "x"}, {Namespace: "kuso", Name: kube.ControlPlaneBackupKeySecret}},
		Objects: []unstructured.Unstructured{*evil, *evil2}}, Options{})
	if err != nil || len(rep.Failed) != 5 || len(rep.Created) != 0 {
		t.Errorf("report = %+v %v", rep, err)
	}
}

func TestArchiver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kc := sourceCluster(t)
	cs := kc.Clientset.(*kubefake.Clientset)
	if _, err := cs.AppsV1().Deployments("kuso").Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "kuso-server", Namespace: "kuso"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	put := map[string][]byte{}
	var putErr error
	a := &Archiver{Kube: kc, Namespace: "kuso", Logger: slog.New(slog.DiscardHandler), put: func(_ context.Context, c s3Config, key string, body []byte) error {
		if putErr == nil {
			put[c.bucket+"/"+key] = body
		}
		return putErr
	}}
	now := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	last := func() LastRun {
		l, err := ReadLastRun(ctx, kc, "kuso")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	a.tick(ctx, now)
	if len(put) != 0 || last().Error == "" {
		t.Fatalf("incomplete Secret: put=%d last=%+v", len(put), last())
	}
	s, _ := cs.CoreV1().Secrets("kuso").Get(ctx, BackupSecret, metav1.GetOptions{})
	s.Data = map[string][]byte{"KUSO_BACKUP_BUCKET": []byte("b"), "KUSO_BACKUP_ENDPOINT": []byte("https://s3"), "AWS_ACCESS_KEY_ID": []byte("k"), "AWS_SECRET_ACCESS_KEY": []byte("s")}
	if _, err := cs.CoreV1().Secrets("kuso").Update(ctx, s, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	a.tick(ctx, now)
	if len(put) != 0 || !strings.Contains(last().Error, "unencrypted") {
		t.Fatalf("no key: put=%d last=%+v", len(put), last())
	}
	k, _ := cs.CoreV1().Secrets("kuso").Get(ctx, kube.ControlPlaneBackupKeySecret, metav1.GetOptions{})
	k.Data = map[string][]byte{"key": []byte("seal")}
	if _, err := cs.CoreV1().Secrets("kuso").Update(ctx, k, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	putErr = errors.New("503")
	a.tick(ctx, now)
	if !strings.Contains(last().Error, "503") {
		t.Fatalf("failed upload: %+v", last())
	}
	putErr = nil
	a.tick(ctx, now)
	if len(put) != 3 || put["b/kuso-postgres/state/daily/01.json.gz.enc"] == nil || put["b/kuso-postgres/state/monthly/12.json.gz.enc"] == nil || put["b/kuso-postgres/state/weekly/2.json.gz.enc"] == nil {
		t.Fatalf("uploaded %v", slices.Collect(func(y func(string) bool) {
			for k := range put {
				if !y(k) {
					return
				}
			}
		}))
	}
	if l := last(); l.Error != "" || l.At != "2026-12-01T04:00:00Z" {
		t.Errorf("last run = %+v", l)
	}
	if arch, err := Open(bytes.NewReader(put["b/kuso-postgres/state/daily/01.json.gz.enc"]), "seal"); err != nil || len(arch.Secrets) == 0 || len(arch.Objects) != 4 {
		t.Errorf("uploaded archive: %v", err)
	}
	clear(put)
	a.tick(ctx, now.Add(19*time.Hour))
	if len(put) != 0 {
		t.Error("archived again the same day")
	}
	a.tick(ctx, now.Add(21*time.Hour))
	if len(put) == 0 {
		t.Error("not archived the next day")
	}
}

// SC-6: one LIST per namespace and kind never finished at 100 projects.
func TestCollectListsDoNotGrowWithProjects(t *testing.T) {
	t.Parallel()
	var objs []*unstructured.Unstructured
	var secs []runtime.Object
	for i := range 50 {
		p := fmt.Sprintf("p%02d", i)
		objs = append(objs, cr("KusoProject", "kuso", p, map[string]any{"namespace": p + "-ns"}), cr("KusoService", p+"-ns", p+"-web", map[string]any{}))
		secs = append(secs, sec(p+"-ns", p+"-conn", "x"))
	}
	d := dyn(t, objs...)
	cs := kubefake.NewSimpleClientset(secs...)
	a, err := Collect(context.Background(), &kube.Client{Dynamic: d, Clientset: cs}, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Secrets) != 50 || len(a.Objects) != 100 {
		t.Fatalf("archived %d secrets and %d objects", len(a.Secrets), len(a.Objects))
	}
	lists := 0
	for _, act := range append(d.Actions(), cs.Actions()...) {
		if act.GetVerb() == "list" {
			lists++
		}
	}
	if lists > len(kinds)+2 {
		t.Fatalf("%d LISTs for 50 projects, want at most %d", lists, len(kinds)+2)
	}
}
