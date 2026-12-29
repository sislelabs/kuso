package backuphealth

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// One addon whose archive can't be read must become its own alert and never
// mute the control-plane, GC or other addons' verdicts.
func TestTick_UnreadablePITRArchiveDoesNotMuteOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kc, cs, _ := flakyCluster(t)
	w := newProcess(kc)
	w.tick(ctx)
	base := persisted(t, cs)
	if !strings.Contains(base, "addon-backups(p-pg)") || !strings.Contains(base, "registry-gc") {
		t.Fatalf("setup state = %q", base)
	}

	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"project": "p", "kind": "postgres", "backup": map[string]any{"pitr": map[string]any{"enabled": true}},
	}}}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	u.SetName("p-wal")
	u.SetNamespace("kuso")
	u.SetLabels(map[string]string{"kuso.sislelabs.com/project": "p"})
	if _, err := kc.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Create(ctx, u, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("access denied")
	w.pitrCheck = func(context.Context, string, string, *kube.KusoAddon) (pitr.Verdict, error) {
		return pitr.Verdict{State: pitr.StateArchiving, Healthy: true}, readErr
	}
	before := emits(cs)
	for range maxIncompleteTicks - 1 {
		w.tick(ctx)
	}
	if n := emits(cs) - before; n != 0 {
		t.Fatalf("%d alerts inside the grace", n)
	}
	w.tick(ctx)
	got := persisted(t, cs)
	want := strings.Replace(base, "addon-backups(p-pg)", "addon-backups(p-pg+p-wal:pitr)", 1)
	if got != want {
		t.Fatalf("state = %q, want %q", got, want)
	}
	w.tick(ctx)
	if n := emits(cs) - before; n != 1 {
		t.Fatalf("%d alerts, want 1", n)
	}
	readErr = nil
	w.tick(ctx)
	if got := persisted(t, cs); got != base {
		t.Fatalf("after recovery state = %q, want %q", got, base)
	}
}

// Past the bound an unreadable subsystem must not turn the readable ones'
// failures into "ok".
func TestTick_UnreadableKeepsOtherVerdicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kc, cs, flaky := flakyCluster(t)
	w := newProcess(kc)
	*flaky = true
	for range maxIncompleteTicks {
		w.tick(ctx)
	}
	got := persisted(t, cs)
	if !strings.Contains(got, "registry-gc") || !strings.Contains(got, "backup,") || !strings.Contains(got, "unreadable(addon-backups)") {
		t.Fatalf("state = %q", got)
	}
}
