package secretflow

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

func undoRig(t *testing.T) (*kube.Client, *dynamicfake.FakeDynamicClient, *kubefake.Clientset) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRServices: "KusoServiceList", kube.GVRBuilds: "KusoBuildList", kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList",
	})
	cs := kubefake.NewClientset()
	kubetest.Strict(dyn)
	kubetest.Strict(cs)
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	Install(kc)
	for _, n := range []string{"a-secrets", "b-secrets", "c-secrets"} {
		if _, err := cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "kuso",
			Labels: map[string]string{"k": "v"}}, Data: map[string][]byte{"K": []byte(n)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"alpha-web", "alpha-api"} {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"project": "alpha", "port": int64(80)}}}
		u.SetGroupVersionKind(kube.GVRServices.GroupVersion().WithKind("KusoService"))
		u.SetName(n)
		u.SetNamespace("kuso")
		if _, err := dyn.Resource(kube.GVRServices).Namespace("kuso").Create(t.Context(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return kc, dyn, cs
}

func undoState(t *testing.T, dyn *dynamicfake.FakeDynamicClient, cs *kubefake.Clientset) map[string]any {
	t.Helper()
	out := map[string]any{}
	secs, err := cs.CoreV1().Secrets("kuso").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secs.Items {
		out["secret "+s.Name] = []any{s.Labels, s.Annotations, s.Data}
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRServices, kube.GVRBuilds} {
		l, err := dyn.Resource(gvr).Namespace("kuso").List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range l.Items {
			out[gvr.Resource+" "+o.GetName()] = []any{o.GetLabels(), o.GetAnnotations(), o.Object["spec"]}
		}
	}
	return out
}

// The refusal puts back whatever the request wrote before it, and nothing is
// written after it.
func TestRollbackPutsBackEveryWrite(t *testing.T) {
	t.Parallel()
	kc, dyn, cs := undoRig(t)
	before := undoState(t, dyn, cs)
	c := &Caller{MayReadSecrets: func(context.Context, string) bool { return true }}
	ctx := WithCaller(t.Context(), c)
	secs := kc.Clientset.CoreV1().Secrets("kuso")
	svcs := kc.Dynamic.Resource(kube.GVRServices).Namespace("kuso")

	if _, err := secs.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "new-secrets", Namespace: "kuso"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	a, err := secs.Get(ctx, "a-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a.Data["K"], a.Labels = []byte("changed"), nil
	if _, err := secs.Update(ctx, a, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := secs.Patch(kube.WithServerValues(ctx), "b-secrets", types.MergePatchType, []byte(`{"data":{"NEW":"eA=="}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := secs.Delete(ctx, "c-secrets", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svcs.Patch(ctx, "alpha-web", types.MergePatchType, []byte(`{"spec":{"port":81,"image":"x"},"metadata":{"annotations":{"n":"1"}}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := svcs.Delete(ctx, "alpha-api", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	build := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"project": "alpha"}}}
	build.SetGroupVersionKind(kube.GVRBuilds.GroupVersion().WithKind("KusoBuild"))
	build.SetName("b1")
	if _, err := kc.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso").Create(ctx, build, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Someone else writes in between: the undo must not trip on it.
	web, err := dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(kube.GVRServices).Namespace("kuso").Update(t.Context(), web, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	refusal := c.refuse([]string{"test"})
	if err := secs.Delete(ctx, "a-secrets", metav1.DeleteOptions{}); !errors.Is(err, refusal) {
		t.Errorf("a write after the refusal: %v, want the refusal", err)
	}
	if after := undoState(t, dyn, cs); !reflect.DeepEqual(before, after) {
		t.Errorf("not put back:\n before %v\n after  %v", before, after)
	}
}

// A request that was not refused keeps what it wrote.
func TestRollbackKeepsAnAcceptedRequest(t *testing.T) {
	t.Parallel()
	kc, dyn, cs := undoRig(t)
	c := &Caller{MayReadSecrets: func(context.Context, string) bool { return true }}
	ctx := WithCaller(t.Context(), c)
	if err := kc.Clientset.CoreV1().Secrets("kuso").Delete(ctx, "a-secrets", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := undoState(t, dyn, cs)["secret a-secrets"]; ok {
		t.Error("an accepted delete was undone")
	}
}

// C7-1: the put-back takes back only what the refused request changed; an
// image promotion and an annotation written in between stay.
func TestRollbackKeepsOtherWritersChanges(t *testing.T) {
	t.Parallel()
	kc, dyn, cs := undoRig(t)
	c := &Caller{MayReadSecrets: func(context.Context, string) bool { return true }}
	ctx := WithCaller(t.Context(), c)
	if _, err := kc.Dynamic.Resource(kube.GVRServices).Namespace("kuso").Patch(ctx, "alpha-web", types.MergePatchType,
		[]byte(`{"spec":{"port":81}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Clientset.CoreV1().Secrets("kuso").Patch(kube.WithServerValues(ctx), "a-secrets", types.MergePatchType,
		[]byte(`{"data":{"K":"eA=="}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	other := dyn.Resource(kube.GVRServices).Namespace("kuso")
	web, err := other.Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(web.Object, "r/web:t2", "spec", "image"); err != nil {
		t.Fatal(err)
	}
	web.SetAnnotations(map[string]string{"kuso.sislelabs.com/in-bin": "true"})
	if _, err := other.Update(t.Context(), web, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	sec, err := cs.CoreV1().Secrets("kuso").Get(t.Context(), "a-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sec.Data["OTHER"] = []byte("o")
	if _, err := cs.CoreV1().Secrets("kuso").Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	c.refuse([]string{"test"})

	web, err = other.Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if port, _, _ := unstructured.NestedInt64(web.Object, "spec", "port"); port != 80 {
		t.Errorf("port %d, want the request's change taken back to 80", port)
	}
	if img, _, _ := unstructured.NestedString(web.Object, "spec", "image"); img != "r/web:t2" {
		t.Errorf("image %q, want the promotion kept", img)
	}
	if web.GetAnnotations()["kuso.sislelabs.com/in-bin"] != "true" {
		t.Errorf("annotations %v, want the other writer's kept", web.GetAnnotations())
	}
	sec, err = cs.CoreV1().Secrets("kuso").Get(t.Context(), "a-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(sec.Data["K"]) != "a-secrets" || string(sec.Data["OTHER"]) != "o" {
		t.Errorf("secret data %q, want K put back and OTHER kept", sec.Data)
	}
}
