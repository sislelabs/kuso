package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
	"kuso/server/internal/playbooks"
)

func needsPod(name, instance, waiting string, ready bool) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
		Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: strings.TrimSuffix(strings.TrimSuffix(instance, "-production"), "-staging"), "app.kubernetes.io/instance": instance}}}
	cs := corev1.ContainerStatus{Name: "app", Ready: ready}
	if waiting != "" {
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting}
	}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	if ready {
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func TestNeedsWorkloads_OutageVersusStuckRollout(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(
		needsPod("web-new", "shop-web-production", "CrashLoopBackOff", false),
		needsPod("web-old", "shop-web-production", "", true),
		needsPod("web-stg", "shop-web-staging", "CrashLoopBackOff", false),
		needsPod("api", "shop-api-production", "CreateContainerConfigError", false),
	)
	h := &ProjectsHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	envs := map[string]needsEnv{
		"kuso/shop-web-production": {project: "shop", service: "web", env: "production"},
		"kuso/shop-web-staging":    {project: "shop", service: "web", env: "staging"},
	}
	items, err := h.needsWorkloads(t.Context(), envs)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]needs.Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	prod := byID["rollout-failing:shop:web:production"]
	if prod.Severity != needs.High || len(prod.Fixes) == 0 || prod.Fixes[0].Playbook != playbooks.Rollback {
		t.Fatalf("stuck rollout = %+v", prod)
	}
	stg := byID["crashing:shop:web:staging"]
	if stg.Severity != needs.High || stg.Fixes[0].Playbook != playbooks.Restart {
		t.Fatalf("staging crash = %+v", stg)
	}
	if stg.Fixes[0].CLI != "kuso fix restart shop web --env staging" {
		t.Fatalf("cli = %q", stg.Fixes[0].CLI)
	}
	api := byID["crashing:shop:api:production"]
	if api.Severity != needs.Critical || api.Fixes[0].Playbook == playbooks.Restart {
		t.Fatalf("a missing secret is an outage a restart can't fix: %+v", api)
	}
}

func TestNeedsWorkloads_NoNodeHasRoom(t *testing.T) {
	t.Parallel()
	stuck := metav1.NewTime(time.Now().Add(-15 * time.Minute))
	pending := func(name, instance string) *corev1.Pod {
		p := needsPod(name, instance, "", false)
		p.Status.ContainerStatuses = nil
		p.Status.Phase = corev1.PodPending
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "0/3 nodes are available: 3 Insufficient memory. preemption: 0/3 nodes are available: 3 No preemption victims found for incoming pod.", LastTransitionTime: stuck}}
		return p
	}
	pg := pending("pg-0", "shop-pg")
	pg.Labels["kuso.sislelabs.com/addon"] = "shop-pg"
	cs := fake.NewSimpleClientset(pending("web-new", "shop-web-production"), needsPod("web-old", "shop-web-production", "", true), pg)
	h := &ProjectsHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	three := 3
	envs := map[string]needsEnv{"kuso/shop-web-production": {project: "shop", service: "web", env: "production", spec: &kube.KusoEnvironmentSpec{ReplicaCount: &three}}}
	items, err := h.needsWorkloads(t.Context(), envs)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]needs.Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	web := byID["rollout-failing:shop:web:production"]
	if web.Cause != "No node has room: 3 Insufficient memory" {
		t.Fatalf("cause = %q", web.Cause)
	}
	if len(web.Fixes) < 2 || web.Fixes[0].CLI != "kuso project service set shop web --size small" || web.Fixes[1].CLI != "kuso project service set shop web --replicas 2" {
		t.Fatalf("fixes = %+v", web.Fixes)
	}
	for _, f := range web.Fixes {
		if f.Playbook == playbooks.Restart || f.Playbook == playbooks.Rollback {
			t.Fatalf("restarting can't make room: %+v", web.Fixes)
		}
	}
	pgItem := byID["crashing:shop:addon:pg"]
	if pgItem.Severity != needs.Critical || pgItem.Fixes[0].CLI != "kuso project addon update shop pg --size small" {
		t.Fatalf("addon = %+v", pgItem)
	}
}

func TestPreviousGoodBuild(t *testing.T) {
	t.Parallel()
	builds := []fixBuild{
		{ID: "b4", Status: "failed", Branch: "main"},
		{ID: "b3", Status: "succeeded", Branch: "main", ImageTag: "t3", LiveEnvs: []string{"production"}},
		{ID: "b2", Status: "succeeded", Branch: "feat", ImageTag: "t2"},
		{ID: "b1", Status: "succeeded", Branch: "main", ImageTag: "t1"},
	}
	prev, live, err := previousGoodBuild(builds, "production")
	if err != nil || prev.ID != "b1" || live.ID != "b3" {
		t.Fatalf("prev=%s live=%s err=%v", prev.ID, live.ID, err)
	}
	if _, _, err := previousGoodBuild(builds, "staging"); err == nil {
		t.Fatal("no build live on staging must refuse")
	}
	if _, _, err := previousGoodBuild(builds[:3], "production"); err == nil {
		t.Fatal("no older build of the branch must refuse")
	}

	// Two crashing deploys in a row: b4 never served, so it got no check.
	var crashed []fixBuild
	if err := json.Unmarshal([]byte(`[
		{"id":"b5","status":"succeeded","branch":"main","imageTag":"t5","liveEnvs":["production"]},
		{"id":"b4","status":"succeeded","branch":"main","imageTag":"t4"},
		{"id":"b3","status":"succeeded","branch":"main","imageTag":"t3","deployChecks":[{"environment":"production","state":"regressed"}]},
		{"id":"b2","status":"succeeded","branch":"main","imageTag":"t2","deployChecks":[{"environment":"production","state":"healthy"}]}]`), &crashed); err != nil {
		t.Fatal(err)
	}
	if prev, _, err := previousGoodBuild(crashed, "production"); err != nil || prev.ID != "b2" {
		t.Fatalf("after crashing deploys: prev=%s err=%v; want b2", prev.ID, err)
	}
}

func TestNewestConfigChangeSkipsRecords(t *testing.T) {
	t.Parallel()
	var revs []fixRevision
	if err := json.Unmarshal([]byte(`[
		{"id":"r3","createdAt":"2026-12-02T10:00:00.123Z","snapshot":{"informational":true}},
		{"id":"r2","createdAt":"2026-12-02T09:00:00Z","snapshot":{"patch":{"port":1}}},
		{"id":"r1","createdAt":"2026-12-01T09:00:00Z","snapshot":{}}]`), &revs); err != nil {
		t.Fatal(err)
	}
	if r, ok := newestConfigChange(revs); !ok || r.ID != "r2" {
		t.Fatalf("got %+v %v", r, ok)
	}
}

func TestGrownSize(t *testing.T) {
	t.Parallel()
	for capBytes, want := range map[int64]string{5 << 30: "7Gi", 1 << 30: "2Gi", 20 << 30: "30Gi", (5 << 30) + 1: "9Gi"} {
		if got := grownSize(capBytes); got != want {
			t.Errorf("grownSize(%d) = %s, want %s", capBytes, got, want)
		}
	}
}

// GET /api/needs ranks the shared snapshot for the caller; ?project=
// narrows it to one project and drops the platform's items.
func TestGetNeeds_RanksAndNarrows(t *testing.T) {
	t.Parallel()
	h := &ProjectsHandler{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	snap := needsSnapshot{items: []needs.Item{
		{ID: "low:shop", Severity: needs.Low, Project: "shop"},
		{ID: "crit:shop", Severity: needs.Critical, Project: "shop"},
		{ID: "high:blog", Severity: needs.High, Project: "blog"},
		{ID: "platform", Severity: needs.Medium},
	}, partial: []string{"backups"}}
	if _, _, err := h.needsCache().Get(t.Context(), func(context.Context) (needsSnapshot, error) { return snap, nil }); err != nil {
		t.Fatal(err)
	}
	get := func(q string) needs.View {
		r := httptest.NewRequest(http.MethodGet, "/api/needs"+q, nil)
		r = r.WithContext(auth.ContextWithClaims(r.Context(), &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}))
		w := httptest.NewRecorder()
		h.GetNeeds(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		var v needs.View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := get("")
	if len(v.Items) != 4 || v.Items[0].ID != "crit:shop" || v.Items[3].ID != "low:shop" || len(v.Partial) != 1 {
		t.Fatalf("admin view = %+v", v)
	}
	v = get("?project=shop")
	if len(v.Items) != 2 || v.Items[0].ID != "crit:shop" {
		t.Fatalf("project view = %+v", v)
	}
}

func TestExpiresIn(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		23 * time.Hour:               "23 hours",
		30 * time.Minute:             "an hour",
		47 * time.Hour:               "47 hours",
		5*24*time.Hour + 3*time.Hour: "5 days",
	} {
		if got := expiresIn(d); got != want {
			t.Errorf("expiresIn(%s) = %q, want %q", d, got, want)
		}
	}
}
