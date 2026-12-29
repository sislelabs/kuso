package reconcilehealth

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// cond builds an unstructured status with a single condition.
func cond(condType, status, msg string) map[string]any {
	return map[string]any{
		"conditions": []any{
			map[string]any{"type": condType, "status": status, "message": msg},
		},
	}
}

func addon(name, project, kind string, status map[string]any) *kube.KusoAddon {
	return &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				"kuso.sislelabs.com/project":    project,
				"kuso.sislelabs.com/addon-kind": kind,
			},
		},
		Status: status,
	}
}

func TestClassifyAddon_Healthy(t *testing.T) {
	t.Parallel()
	a := addon("acornshop-cache", "acornshop", "redis", cond("ReleaseFailed", "False", ""))
	if _, ok := ClassifyAddon(a); ok {
		t.Fatal("healthy addon should not produce an issue")
	}
	// No status at all = healthy too.
	if _, ok := ClassifyAddon(addon("x", "p", "redis", nil)); ok {
		t.Fatal("addon with no status should be healthy")
	}
}

func TestClassifyAddon_ImmutableVCT(t *testing.T) {
	t.Parallel()
	// The exact helm error from the cluster-wide outage.
	msg := `Upgrade "acornshop-db" failed: cannot patch "acornshop-db" with kind StatefulSet: StatefulSet.apps "acornshop-db" is invalid: spec: Forbidden: updates to statefulset spec for fields other than 'replicas', 'ordinals', 'template', 'updateStrategy', 'revisionHistoryLimit', 'persistentVolumeClaimRetentionPolicy' and 'minReadySeconds' are forbidden`
	a := addon("acornshop-db", "acornshop", "postgres", cond("ReleaseFailed", "True", msg))
	iss, ok := ClassifyAddon(a)
	if !ok {
		t.Fatal("expected an issue")
	}
	if iss.Kind != KindImmutableVCT {
		t.Errorf("Kind = %q, want immutable_vct", iss.Kind)
	}
	if iss.Action != ActionOrphanRecreate {
		t.Errorf("Action = %q, want orphan_recreate_sts", iss.Action)
	}
	// LOOP-13: this message is the same for a selector/serviceName change,
	// where the recreated StatefulSet would not adopt the orphaned pod, so
	// it is offered to the operator but never run unattended.
	if iss.Safe {
		t.Error("generic immutable-field error must not be Safe for unattended orphan-recreate")
	}
	if iss.RunbookCmd == "" {
		t.Error("expected a RunbookCmd")
	}

	explicit := `cannot patch "db" with kind StatefulSet: StatefulSet.apps "db" is invalid: spec.volumeClaimTemplates: Forbidden: field is immutable`
	iss, ok = ClassifyAddon(addon("db", "p", "postgres", cond("ReleaseFailed", "True", explicit)))
	if !ok || iss.Kind != KindImmutableVCT || !iss.Safe {
		t.Errorf("explicit volumeClaimTemplates error: kind=%q safe=%v, want immutable_vct + Safe", iss.Kind, iss.Safe)
	}

	other := `cannot patch "db" with kind StatefulSet: StatefulSet.apps "db" is invalid: spec.template.spec.containers[0].securityContext: Forbidden: disallowed by cluster policy`
	iss, _ = ClassifyAddon(addon("db", "p", "postgres", cond("ReleaseFailed", "True", other)))
	if iss.Action == ActionOrphanRecreate {
		t.Error("an unrelated invalid+forbidden StatefulSet error must not map to orphan-recreate")
	}
}

func TestClassifyAddon_SpecMismatch(t *testing.T) {
	t.Parallel()
	msg := `Rollback "gadgets-queue" failed: no Service with the name "gadgets-queue-cluster" found`
	a := addon("gadgets-queue", "gadgets", "nats", cond("ReleaseFailed", "True", msg))
	iss, ok := ClassifyAddon(a)
	if !ok {
		t.Fatal("expected an issue")
	}
	if iss.Kind != KindSpecMismatch {
		t.Errorf("Kind = %q, want spec_mismatch", iss.Kind)
	}
	if iss.Safe {
		t.Error("spec-mismatch must NOT be auto-safe (needs human direction)")
	}
}

func TestClassifyAddon_GenericFailedRelease(t *testing.T) {
	t.Parallel()
	a := addon("x-db", "x", "postgres", cond("ReleaseFailed", "True", "some other transient helm error"))
	iss, ok := ClassifyAddon(a)
	if !ok {
		t.Fatal("expected an issue")
	}
	if iss.Kind != KindReleaseFailed {
		t.Errorf("Kind = %q, want release_failed", iss.Kind)
	}
	if iss.Action != ActionForceReconcile || !iss.Safe {
		t.Errorf("generic failed release should be a safe force-reconcile, got action=%q safe=%v", iss.Action, iss.Safe)
	}
}

func TestClassifyEnv_FailedIsCritical(t *testing.T) {
	t.Parallel()
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "acornshop-web-production", Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "acornshop"}},
		Status: cond("ReleaseFailed", "True", "rollout failed"),
	}
	iss, ok := ClassifyEnv(e)
	if !ok {
		t.Fatal("expected an issue")
	}
	if iss.Severity != SeverityCritical {
		t.Errorf("env failure should be critical, got %q", iss.Severity)
	}
}

func isolated() *kube.KusoProjectNetworkPolicy {
	on := true
	return &kube.KusoProjectNetworkPolicy{EnvIsolation: &on, IsolateNonProdEnvs: &on}
}

// ISO-5: projects from before env isolation are surfaced, not changed.
func TestClassifyProjectIsolation(t *testing.T) {
	t.Parallel()
	on, off := true, false
	for _, tc := range []struct {
		name string
		np   *kube.KusoProjectNetworkPolicy
		want Severity
	}{
		{"pre-ISO project", nil, SeverityWarning},
		{"explicitly off", &kube.KusoProjectNetworkPolicy{EnvIsolation: &off}, SeverityWarning},
		{"prod-only isolation", &kube.KusoProjectNetworkPolicy{EnvIsolation: &on}, SeverityInfo},
		{"fully isolated", isolated(), ""},
		{"netpol disabled", &kube.KusoProjectNetworkPolicy{Enabled: &off}, ""},
	} {
		iss, ok := ClassifyProjectIsolation(&kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: kube.KusoProjectSpec{NetworkPolicy: tc.np}})
		if ok != (tc.want != "") || iss.Severity != tc.want {
			t.Errorf("%s: got %v %q, want %q", tc.name, ok, iss.Severity, tc.want)
		}
		if ok && (iss.Kind != KindEnvIsolationOff || iss.Action != ActionNone || iss.RunbookCmd != "kuso project isolation enable p") {
			t.Errorf("%s: %+v", tc.name, iss)
		}
	}
}

// ISO-02: "duplicate release name" leaves the CR without any condition.
func TestClassifyProjectInstall(t *testing.T) {
	t.Parallel()
	now := time.Now()
	mk := func(age time.Duration, status map[string]any) *kube.KusoProject {
		return &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p", CreationTimestamp: metav1.NewTime(now.Add(-age))}, Status: status}
	}
	if iss, ok := ClassifyProjectInstall(mk(time.Hour, nil), now); !ok || iss.Severity != SeverityCritical || iss.Kind != KindProjectNotInstalled {
		t.Errorf("never-installed project: %+v %v", iss, ok)
	}
	for name, p := range map[string]*kube.KusoProject{
		"new":       mk(time.Minute, nil),
		"installed": mk(time.Hour, cond("Deployed", "True", "")),
	} {
		if iss, ok := ClassifyProjectInstall(p, now); ok {
			t.Errorf("%s project flagged: %+v", name, iss)
		}
	}
}

func TestClassifyProject(t *testing.T) {
	t.Parallel()
	ok := &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Status: cond("ReleaseFailed", "False", "")}
	if _, bad := ClassifyProject(ok); bad {
		t.Error("healthy project flagged")
	}
	for _, ct := range []string{"ReleaseFailed", "Irreconcilable"} {
		p := &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso"}, Status: cond(ct, "True", "boom")}
		iss, bad := ClassifyProject(p)
		if !bad || iss.Type != "project" || iss.Detail != "boom" || iss.Action != ActionNone {
			t.Errorf("%s: got %+v, %v", ct, iss, bad)
		}
	}
}
