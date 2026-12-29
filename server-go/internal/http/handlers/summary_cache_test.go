package handlers

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

func (f *summaryFakeSvc) builds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enrichedSvcs
}

func newSummaryCacheRig(t *testing.T) (*ProjectsHandler, *summaryFakeSvc, *kube.Client) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
		podMetricsGVR: "PodMetricsList",
	})
	kc := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	fake := newSummaryFake()
	for i := range fake.projects {
		p := &fake.projects[i]
		p.UID, p.ResourceVersion, p.Spec.Namespace = "u", "1", "kuso-"+p.Name
	}
	return &ProjectsHandler{Svc: fake, Logger: slog.New(slog.DiscardHandler), Namespace: "kuso", Kube: kc}, fake, kc
}

func getSummary(h *ProjectsHandler, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/projects/summary", nil)
	r = r.WithContext(auth.WithClaimsForTest(r.Context(), &auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}}))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.Summary(w, r)
	return w
}

// Viewers share one build per project until something of that project
// changes, and only its card is built again.
func TestSummarySharedBetweenViewers(t *testing.T) {
	t.Parallel()
	h, fake, kc := newSummaryCacheRig(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); getSummary(h, nil) }()
	}
	wg.Wait()
	if n := fake.builds(); n != 2 {
		t.Fatalf("20 viewers of 2 projects cost %d builds, want 2", n)
	}
	// An unlabelled Secret of p1's namespace: its keys are on the card.
	if _, err := kc.Clientset.CoreV1().Secrets("kuso-p1").Create(t.Context(),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "p1-web-secrets", Namespace: "kuso-p1"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for fake.builds() == 2 && time.Now().Before(deadline) {
		getSummary(h, nil)
		time.Sleep(5 * time.Millisecond)
	}
	getSummary(h, nil)
	if n := fake.builds(); n != 3 {
		t.Errorf("a change in p1 cost %d builds in all, want 3 (p2's card is still good)", n)
	}
	// Another project's pod in a shared namespace changes nothing here.
	if _, err := kc.Clientset.CoreV1().Pods("kuso-p1").Create(t.Context(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "x", Namespace: "kuso-p1", Labels: map[string]string{kube.LabelProject: "other"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	getSummary(h, nil)
	if n := fake.builds(); n != 3 {
		t.Errorf("another project's pod cost a build: %d", n)
	}
}

func TestSummaryDegradedCardIsNotKept(t *testing.T) {
	t.Parallel()
	h, fake, _ := newSummaryCacheRig(t)
	fake.failDescribe["p1"] = true
	getSummary(h, nil)
	fake.failDescribe["p1"] = false
	var got []projectSummaryItem
	if err := json.Unmarshal(getSummary(h, nil).Body.Bytes(), &got); err != nil || len(got) != 2 || len(got[0].Services) != 1 {
		t.Errorf("the failed card stuck: %v %+v", err, got)
	}
}

func TestSummaryETagAndGzip(t *testing.T) {
	t.Parallel()
	h, _, _ := newSummaryCacheRig(t)
	plain := getSummary(h, nil)
	etag := plain.Header().Get("ETag")
	if etag == "" || plain.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("headers: %v", plain.Header())
	}
	if w := getSummary(h, map[string]string{"If-None-Match": etag}); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("same data: %d, %d bytes", w.Code, w.Body.Len())
	}
	for range 2 {
		w := getSummary(h, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": `W/"old"`})
		zr, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(zr); string(b) != plain.Body.String() {
			t.Errorf("gzip body differs:\n%s\n%s", b, plain.Body)
		}
	}
}
