package clusterstate

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"kuso/server/internal/kube"
)

var longAgo = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func aged(u *unstructured.Unstructured, uid string, ann map[string]string) *unstructured.Unstructured {
	u.SetUID(types.UID(uid))
	u.SetCreationTimestamp(metav1.NewTime(longAgo))
	u.SetAnnotations(ann)
	return u
}

func getAddon(t *testing.T, kc *kube.Client, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := kc.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// What was once done to a database that is gone must not be done again to
// the empty one a rebuilt cluster brings up.
func TestRestore_DropsOneShots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn(t,
		aged(cr("KusoProject", "kuso", "shop", nil), "p1", nil),
		aged(cr("KusoAddon", "kuso", "shop-restored", map[string]any{
			"project": "shop", "kind": "postgres", "restoreFrom": map[string]any{"id": "r1", "finished": true},
		}), "a1", map[string]string{
			"kuso.sislelabs.com/pitr-restore-result": `{"phase":"done"}`, "kuso.sislelabs.com/pitr-cleanup": "pending",
			kube.AnnotationPGUpgrade: `{"phase":"switching","source":"shop-db"}`, kube.AnnotationFrozenFor: "shop-db17",
			"kuso.sislelabs.com/pitr-enabled-at": "2026-03-01T10:00:00Z",
		}))}
	a, err := Collect(ctx, src, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	dst := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn(t)}
	if rep, err := Restore(ctx, dst, "kuso", a, Options{}); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	u := getAddon(t, dst, "shop-restored")
	if rf, ok, _ := unstructured.NestedMap(u.Object, "spec", "restoreFrom"); ok {
		t.Errorf("the old restore would run again: %v", rf)
	}
	for _, k := range addonDropAnnotations {
		if v := u.GetAnnotations()[k]; v != "" {
			t.Errorf("annotation %s=%s survived", k, v)
		}
	}
	if u.GetAnnotations()["kuso.sislelabs.com/pitr-enabled-at"] == "" {
		t.Error("archiving stays on, so must its start time")
	}
	var typed kube.KusoAddon
	raw, _ := json.Marshal(u.Object)
	if err := json.Unmarshal(raw, &typed); err != nil || typed.AutoMounts() {
		t.Errorf("a copy of another addon is mounted unasked (%v)", err)
	}
}

// Every addon spec field has been decided on: carried to a rebuilt cluster,
// or dropped. A new one-shot field has to be added to addonDropSpec.
func TestAddonSpecFieldsAreClassified(t *testing.T) {
	t.Parallel()
	carried := strings.Fields(`project kind version size ha singleNode syncReplication storageSize resources passwordSecret database backup
		placement external podHardening envScope appRole useInstanceAddon pooler publicTCP webUI tls imagePin variant projectNetworkPolicy stopped`)
	typ := reflect.TypeFor[kube.KusoAddonSpec]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if slices.Contains(carried, name) == slices.Contains(addonDropSpec, name) {
			t.Errorf("KusoAddonSpec.%s: is it a setting (list it here) or something done once to a database (addonDropSpec)?", name)
		}
	}
}

// A rebuilt cluster's objects own the backups their originals took, and an
// instance-shared addon gets its database and role created again.
func TestRestore_CarriesBackupsAndQueuesTenants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn(t,
		aged(cr("KusoProject", "kuso", "shop", nil), "p1", nil),
		aged(cr("KusoAddon", "kuso", "kuso-instance-pg", map[string]any{"project": "kuso-instance", "kind": "postgres"}), "i1", nil),
		aged(cr("KusoAddon", "kuso", "shop-db", map[string]any{"project": "shop", "kind": "postgres", "useInstanceAddon": "pg"}), "t1", nil),
		aged(cr("KusoEnvironment", "kuso", "shop-web-production", map[string]any{"project": "shop"}), "e1", nil))}
	a, err := Collect(ctx, src, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	owner := func(kc *kube.Client, name string) kube.BackupOwner { return kube.BackupOwnerOf(getAddon(t, kc, name)) }

	dst := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn(t)}
	if rep, err := Restore(ctx, dst, "kuso", a, Options{}); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	for name, uid := range map[string]string{"shop-db": "t1", "kuso-instance-pg": "i1"} {
		if o := owner(dst, name); !o.Claims(uid) || !o.Since.Equal(longAgo) {
			t.Errorf("%s owns %+v, want its original's", name, o)
		}
	}
	env, err := dst.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "shop-web-production", metav1.GetOptions{})
	if err != nil || !kube.BackupOwnerOf(env).Claims("e1") {
		t.Errorf("environment's volume backups not carried: %v", err)
	}
	job := func(name string) *corev1.Secret {
		s, _ := dst.Clientset.CoreV1().Secrets("kuso").Get(ctx, name+"-credential-change", metav1.GetOptions{})
		return s
	}
	if s := job("shop-db"); s == nil || s.Labels["kuso.sislelabs.com/credential-change"] != "instance" {
		t.Errorf("the tenant's database is never created: %+v", s)
	}
	if s := job("kuso-instance-pg"); s != nil && s.Name != "" {
		t.Error("the server itself was queued as a tenant")
	}

	// The same project, an addon short: still its own backups.
	if err := dst.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Delete(ctx, "shop-db", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, dst, "kuso", a, Options{}); err != nil {
		t.Fatal(err)
	}
	if !owner(dst, "shop-db").Claims("t1") {
		t.Error("restored into its own project, but its backups are gone")
	}

	// Another project that reused the name: an admin has to adopt.
	other := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn(t, cr("KusoProject", "kuso", "shop", map[string]any{"x": "y"}))}
	if _, err := Restore(ctx, other, "kuso", a, Options{}); err != nil {
		t.Fatal(err)
	}
	if owner(other, "shop-db").Claims("t1") {
		t.Error("a same-name project inherited another project's backups")
	}
	if !owner(other, "kuso-instance-pg").Claims("i1") {
		t.Error("the shared server's backups are the instance's")
	}
}
