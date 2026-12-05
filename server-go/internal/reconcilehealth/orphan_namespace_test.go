package reconcilehealth

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// leftoverNS is what project delete without --purge-data, then deleting its
// orphaned volume and conn Secret, leaves behind (r9h L-4).
func leftoverNS(extra ...runtime.Object) []runtime.Object {
	return append([]runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kuso-gone",
			Labels:      map[string]string{kube.ManagedByLabel: kube.ManagedByValue},
			Annotations: map[string]string{kube.NamespaceCreatedByKusoAnnotation: "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gone-db-admin", Namespace: "kuso-gone"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gone-db-backup-key", Namespace: "kuso-gone",
			Labels: map[string]string{backup.KeyRoleLabel: backup.KeyRoleValue, "kuso.sislelabs.com/project": "gone"}},
			Data: map[string][]byte{backup.KeySecretKey: []byte("passphrase-of-gone")}},
	}, extra...)
}

func namespaceTestClient(t *testing.T, projects map[string]string, objs ...runtime.Object) *kube.Client {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
		kube.GVRBuilds: "KusoBuildList",
	})
	for name, ns := range projects {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoProject",
			"metadata": map[string]any{"name": name, "namespace": "kuso"},
			"spec":     map[string]any{"namespace": ns},
		}}
		if err := dyn.Tracker().Create(kube.GVRProjects, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	return &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(objs...)}
}

func TestDeleteOrphanNamespace_ArchivesKeysThenDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := namespaceTestClient(t, nil, leftoverNS()...)
	if err := DeleteOrphanNamespace(ctx, k, "kuso", "kuso-gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Clientset.CoreV1().Namespaces().Get(ctx, "kuso-gone", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("namespace still there: %v", err)
	}
	keys, err := k.Clientset.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{LabelSelector: backup.KeyRoleSelector()})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys.Items) != 1 || string(keys.Items[0].Data[backup.KeySecretKey]) != "passphrase-of-gone" ||
		keys.Items[0].Annotations[backup.KeyArchivedFromAnnotation] != "kuso-gone/gone-db-backup-key" {
		t.Fatalf("archived keys = %+v; want the one key, copied from kuso-gone", keys.Items)
	}
}

func TestDeleteOrphanNamespace_RefusesWhileAnythingRemains(t *testing.T) {
	t.Parallel()
	pvc := addonDataPVC("data-gone-db-0", "kuso-gone", "gone-db")
	cases := []struct {
		name     string
		projects map[string]string
		ns       string
		objs     []runtime.Object
	}{
		{"home namespace", nil, "kuso", leftoverNS()},
		{"a project still uses it", map[string]string{"gone": "kuso-gone"}, "kuso-gone", leftoverNS()},
		{"its data volume is left", nil, "kuso-gone", leftoverNS(&pvc)},
		{"its conn Secret is left", nil, "kuso-gone", leftoverNS(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gone-db-conn", Namespace: "kuso-gone"}})},
		{"a pod runs there", nil, "kuso-gone", leftoverNS(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "kuso-gone"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning}})},
		{"kuso did not create it", nil, "team-ns", []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-ns",
			Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			k := namespaceTestClient(t, tc.projects, append(tc.objs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kuso"}})...)
			if err := DeleteOrphanNamespace(ctx, k, "kuso", tc.ns); !errors.Is(err, ErrNotOrphan) {
				t.Fatalf("got %v, want ErrNotOrphan", err)
			}
			if _, err := k.Clientset.CoreV1().Namespaces().Get(ctx, tc.ns, metav1.GetOptions{}); err != nil {
				t.Fatalf("namespace deleted: %v", err)
			}
		})
	}
}

func TestScan_ListsLeftoverProjectNamespaceOnlyOnceItIsEmpty(t *testing.T) {
	t.Parallel()
	find := func(k *kube.Client) bool {
		rep, err := (&Scanner{Kube: k}).Scan(context.Background(), "kuso")
		if err != nil {
			t.Fatal(err)
		}
		for _, iss := range rep.Issues {
			if iss.Kind == KindOrphanNamespace && iss.Namespace == "kuso-gone" && iss.Resource == "kuso-gone" {
				return true
			}
		}
		return false
	}
	if !find(namespaceTestClient(t, nil, leftoverNS()...)) {
		t.Error("an emptied project namespace is not listed")
	}
	pvc := addonDataPVC("data-gone-db-0", "kuso-gone", "gone-db")
	if find(namespaceTestClient(t, nil, leftoverNS(&pvc)...)) {
		t.Error("a namespace that still holds a volume is listed")
	}
}
