package health

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// OPS-7/OPS-9: node disk fill pages from the kubelet reading (no DB), not
// on the first check, once per episode, and names the local-path platform
// volumes on that disk without blaming one of them.
func TestNodeDiskFillAlert(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})
	w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var events []notify.Event
	w.emit = func(e notify.Event) { events = append(events, e) }
	usedPct := int64(93)
	w.nodeDisks = func(context.Context, []*corev1.Node) map[string]kube.NodeFS {
		return map[string]kube.NodeFS{"n1": {CapacityBytes: 100 << 30, AvailableBytes: (100 - usedPct) << 30}}
	}
	onDisk := map[string][]string{"n1": {"Image registry (kuso-registry-data)", "Build cache (kuso-buildkitd-state)"}}
	ctx := context.Background()

	w.checkNodeDisks(ctx, onDisk)
	if len(events) != 0 {
		t.Fatalf("paged on the first check: %+v", events)
	}
	w.checkNodeDisks(ctx, onDisk)
	w.checkNodeDisks(ctx, onDisk)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if !strings.Contains(events[0].Title, "n1 disk 93%") || !strings.Contains(events[0].Body, "kuso-registry-data") {
		t.Errorf("alert = %q / %q", events[0].Title, events[0].Body)
	}

	usedPct = 50
	w.checkNodeDisks(ctx, onDisk)
	if len(events) != 2 || events[1].Extra["state"] != "resolved" || events[1].Extra["rule_id"] != events[0].Extra["rule_id"] || events[0].Extra["rule_id"] == "" {
		t.Fatalf("drain: events = %+v, want a resolve paired with the fire", events)
	}
	w.checkNodeDisks(ctx, onDisk)
	usedPct = 93
	w.checkNodeDisks(ctx, onDisk)
	w.checkNodeDisks(ctx, onDisk)
	if len(events) != 3 {
		t.Fatalf("did not re-arm after the disk drained: %d events", len(events))
	}
}

// Image cleanup starts at 85% and stops at 80%: going over and coming back
// is silent, staying over is not, and cleanup ending it sends the all-clear.
func TestNodeDiskAlertWaitsForCleanup(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})
	w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var states []string
	w.emit = func(e notify.Event) { states = append(states, e.Extra["state"]) }
	read := func(pcts ...int64) {
		for _, pct := range pcts {
			w.nodeDisks = func(context.Context, []*corev1.Node) map[string]kube.NodeFS {
				return map[string]kube.NodeFS{"n1": {CapacityBytes: 100 << 30, AvailableBytes: (100 - pct) << 30}}
			}
			w.checkNodeDisks(context.Background(), nil)
		}
	}
	read(84, 86, 88, 87, 81, 86, 86, 86, 80)
	if len(states) != 0 {
		t.Fatalf("alerted while cleanup was keeping up: %q", states)
	}
	read(86, 87, 87, 88)
	if len(states) != 1 {
		t.Fatalf("events = %q, want one alert after cleanup failed", states)
	}
	read(81)
	if len(states) != 2 || states[1] != "resolved" {
		t.Fatalf("events = %q, want an all-clear", states)
	}
}

// R8-REL-4: the fire survives a kuso-server restart, so the disk draining
// afterwards still sends the resolve that closes it.
func TestNodeDiskResolveAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &memStore{v: map[string]string{}}
	usedPct := int64(92)
	disks := func(context.Context, []*corev1.Node) map[string]kube.NodeFS {
		return map[string]kube.NodeFS{"n1": {CapacityBytes: 100 << 30, AvailableBytes: (100 - usedPct) << 30}}
	}
	watcher := func(events *[]notify.Event) *Watcher {
		cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})
		w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		w.Store, w.nodeDisks = store, disks
		w.emit = func(e notify.Event) { *events = append(*events, e) }
		w.restoreState(ctx)
		return w
	}
	var before, after []notify.Event
	w1 := watcher(&before)
	w1.checkNodeDisks(ctx, nil)
	w1.checkNodeDisks(ctx, nil)
	w1.persistState(ctx)
	if len(before) != 1 {
		t.Fatalf("first process: %d events, want the fire", len(before))
	}
	usedPct = 40
	w2 := watcher(&after)
	w2.checkNodeDisks(ctx, nil)
	if len(after) != 1 || after[0].Extra["state"] != "resolved" {
		t.Fatalf("after restart: events = %+v, want one resolve", after)
	}
}

// A PVCSelector entry (one claim per CNPG instance) expands to one check
// per claim, each read through a pod that actually mounts it.
func TestExpandPlatformVolumesBySelector(t *testing.T) {
	saved := platformVolumes
	t.Cleanup(func() { platformVolumes = saved })
	platformVolumes = []platformVolume{{PVCSelector: "cnpg.io/cluster=kuso-postgres", Label: "Postgres"}}
	pvc := func(name string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS,
			Labels: map[string]string{"cnpg.io/cluster": "kuso-postgres"}}}
	}
	cs := fake.NewSimpleClientset(pvc("kuso-postgres-1"), pvc("kuso-postgres-2"))
	w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	got := w.expandPlatformVolumes(context.Background())
	if len(got) != 2 || got[0].Namespace != testNS || got[0].PVC == got[1].PVC {
		t.Fatalf("expanded = %+v", got)
	}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Volumes: []corev1.Volume{{VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "kuso-postgres-2"}}}}}}
	if mountsClaim(pod, "kuso-postgres-1") || !mountsClaim(pod, "kuso-postgres-2") {
		t.Fatal("mountsClaim matched the wrong claim")
	}
}

// An alert left open by a server that dropped it without an all-clear is
// closed once the condition is found gone, on the channels it went to.
func TestOpenAlertsFromTheFeedGetTheirAllClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})
	w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.nodeDisks = func(context.Context, []*corev1.Node) map[string]kube.NodeFS { return nil }
	w.OpenAlerts = openAlerts{
		{RuleID: "dbpvc:shop/data-shop-db-0", Project: "shop", Severity: "error"},
		{RuleID: "node:n1:disk-pressure", Severity: "warn"},
		{RuleID: "user-rule", Severity: "error"},
	}
	got := map[string]string{}
	w.emit = func(e notify.Event) {
		got[e.Extra["rule_id"]] = e.Extra["state"] + " " + e.Project + " " + e.Extra["severity"]
	}
	w.seedFired(ctx)
	w.checkNodes(ctx)
	w.checkNodeDisks(ctx, nil) // the volume is deleted
	want := map[string]string{"dbpvc:shop/data-shop-db-0": "resolved shop error", "node:n1:disk-pressure": "resolved  warn"}
	if !maps.Equal(got, want) {
		t.Fatalf("resolved = %q, want %q", got, want)
	}
}

type openAlerts []db.OpenAlert

func (o openAlerts) OpenAlerts(context.Context) ([]db.OpenAlert, error) { return o, nil }
