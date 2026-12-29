package handlers

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// An unknown node or an invalid label value came back as a bare 500.
func TestPutNodeLabels_ErrorMapping(t *testing.T) {
	t.Parallel()
	h := &KubernetesHandler{
		Kube:   &kube.Client{Clientset: fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	put := func(node, body string) int {
		r := httptest.NewRequest(http.MethodPut, "/api/kubernetes/nodes/"+node+"/labels", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("name", node)
		ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rctx)
		ctx = auth.WithClaimsForTest(ctx, &auth.Claims{Permissions: []string{string(auth.PermSettingsAdmin)}})
		rr := httptest.NewRecorder()
		h.PutNodeLabels(rr, r.WithContext(ctx))
		return rr.Code
	}
	if got := put("nope", `{"labels":{"gpu":"a100"}}`); got != http.StatusNotFound {
		t.Errorf("unknown node: %d, want 404", got)
	}
	if got := put("n1", `{"labels":{"gpu":"not a valid value!"}}`); got != http.StatusBadRequest {
		t.Errorf("bad value: %d, want 400", got)
	}
	if got := put("n1", `{"labels":{"gpu":"a100"}}`); got != http.StatusNoContent {
		t.Errorf("good label: %d, want 204", got)
	}
}

// The taint never followed the label: the patch told the apiserver to drop
// every other spec field, and podCIDRs and providerID can't be dropped.
func TestPutNodeLabels_RegionTaintLeavesTheRestOfTheNode(t *testing.T) {
	t.Parallel()
	gpu := corev1.Taint{Key: "gpu", Value: "a", Effect: corev1.TaintEffectNoExecute}
	cs := fake.NewSimpleClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Spec:       corev1.NodeSpec{PodCIDR: "10.42.1.0/24", ProviderID: "k3s://n1", Taints: []corev1.Taint{gpu}},
	})
	h := &KubernetesHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.Default()}
	region := corev1.Taint{Key: kusoLabelPrefix + "region", Value: "eu", Effect: corev1.TaintEffectNoSchedule}
	for _, tc := range []struct {
		region string
		want   []corev1.Taint
	}{{"eu", []corev1.Taint{gpu, region}}, {"", []corev1.Taint{gpu}}} {
		if err := h.reconcileRegionTaint(context.Background(), "n1", tc.region); err != nil {
			t.Fatal(err)
		}
		n, err := cs.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(n.Spec.Taints, tc.want) || n.Spec.PodCIDR == "" || n.Spec.ProviderID == "" {
			t.Errorf("region %q: spec = %+v", tc.region, n.Spec)
		}
	}
}

// A node joined with the one-line command has its cloud's region as a label
// and no taint. Clients send the full label set, so adding any label tainted
// it and new pods stopped fitting.
func TestPutNodeLabels_OnlyAChangedRegionTaints(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{kusoLabelPrefix + "region": "eu"}}})
	h := &KubernetesHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	put := func(body string) (int, *corev1.Node) {
		r := httptest.NewRequest(http.MethodPut, "/api/kubernetes/nodes/n1/labels", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("name", "n1")
		ctx := auth.WithClaimsForTest(context.WithValue(r.Context(), chi.RouteCtxKey, rctx), &auth.Claims{Permissions: []string{string(auth.PermSettingsAdmin)}})
		rr := httptest.NewRecorder()
		h.PutNodeLabels(rr, r.WithContext(ctx))
		n, err := cs.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return rr.Code, n
	}
	if code, n := put(`{"labels":{"region":"eu","tier":"premium"}}`); code != http.StatusNoContent || len(n.Spec.Taints) != 0 || n.Labels[kusoLabelPrefix+"tier"] != "premium" {
		t.Fatalf("unrelated label: http %d, taints %v, labels %v", code, n.Spec.Taints, n.Labels)
	}

	// A taint that can't be set leaves the label too, so a retry still sees a change.
	failing := true
	cs.PrependReactor("patch", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if failing && strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), "taints") {
			return true, nil, apierrors.NewForbidden(corev1.Resource("nodes"), "n1", nil)
		}
		return false, nil, nil
	})
	if code, n := put(`{"labels":{"region":"us"}}`); code < 400 || n.Labels[kusoLabelPrefix+"region"] != "eu" {
		t.Fatalf("taint refused: http %d, labels %v", code, n.Labels)
	}
	failing = false
	if code, n := put(`{"labels":{"region":"us"}}`); code != http.StatusNoContent || len(n.Spec.Taints) != 1 || n.Spec.Taints[0].Value != "us" {
		t.Fatalf("changed region: http %d, taints %v", code, n.Spec.Taints)
	}
}

// The patch replaces the whole list, so a taint added since it was read must
// make it start over.
func TestPutNodeLabels_RegionTaintKeepsOneAddedMeanwhile(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", ResourceVersion: "7"}})
	gpu := corev1.Taint{Key: "gpu", Value: "a", Effect: corev1.TaintEffectNoExecute}
	raced := false
	cs.PrependReactor("patch", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if raced {
			return false, nil, nil
		}
		raced = true
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", ResourceVersion: "8"}, Spec: corev1.NodeSpec{Taints: []corev1.Taint{gpu}}}
		if err := cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), n, ""); err != nil {
			return true, nil, err
		}
		if strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), `"resourceVersion":"7"`) {
			return true, nil, apierrors.NewConflict(corev1.Resource("nodes"), "n1", nil)
		}
		return false, nil, nil
	})
	h := &KubernetesHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.Default()}
	if err := h.reconcileRegionTaint(context.Background(), "n1", "eu"); err != nil {
		t.Fatal(err)
	}
	n, err := cs.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Spec.Taints) != 2 || n.Spec.Taints[0] != gpu {
		t.Errorf("taints = %+v", n.Spec.Taints)
	}
}

func TestMintBootstrapToken_RefusesBadLabels(t *testing.T) {
	t.Parallel()
	for _, labels := range []string{`{"gpu":"not a valid value!"}`, `{"bad key":"x"}`, `{"":"x"}`} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"labels":`+labels+`}`))
		r = r.WithContext(auth.WithClaimsForTest(r.Context(), &auth.Claims{Permissions: []string{string(auth.PermSettingsAdmin)}}))
		rr := httptest.NewRecorder()
		(&NodeBootstrapHandler{Logger: slog.Default()}).MintToken(rr, r)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "label") {
			t.Errorf("%s: %d %s, want 400", labels, rr.Code, rr.Body)
		}
	}
}
