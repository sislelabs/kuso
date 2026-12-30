package addons

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/helmrelease"
	"kuso/server/internal/kube"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func healService(t *testing.T, spec kube.KusoAddonSpec, cluster map[string]any, objs ...runtime.Object) (*Service, *k8sfake.Clientset) {
	t.Helper()
	spec.Project = "alpha"
	seeds := []seed{typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
		Spec: spec,
	})}
	if cluster != nil {
		u := &unstructured.Unstructured{Object: cluster}
		u.SetAPIVersion("postgresql.cnpg.io/v1")
		u.SetKind("Cluster")
		u.SetNamespace("kuso")
		seeds = append(seeds, seed{gvr: GVRCNPGCluster, obj: u})
	}
	s := fakeService(t, seeds...)
	cs := k8sfake.NewSimpleClientset(objs...)
	s.Kube.Clientset = cs
	return s, cs
}

func addonLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "alpha-db"}
}

func addonSTS(policy appsv1.PodManagementPolicyType, annotation string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", UID: "sts-1", Labels: addonLabels(),
			Annotations: map[string]string{annPodManagement: annotation}},
		Spec:   appsv1.StatefulSetSpec{PodManagementPolicy: policy, Selector: &metav1.LabelSelector{MatchLabels: addonLabels()}},
		Status: appsv1.StatefulSetStatus{Replicas: 1, UpdateRevision: "new"},
	}
}

// One pod that can't start (its node is gone) keeps an ordered StatefulSet
// from recreating any other, and the field can't be changed in place.
func TestHealReplacesAnOrderedStatefulSetAndKeepsItsPods(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sts  *appsv1.StatefulSet
		want bool
	}{
		{"ordered, chart wants parallel", addonSTS(appsv1.OrderedReadyPodManagement, "Parallel"), true},
		{"already parallel", addonSTS(appsv1.ParallelPodManagement, "Parallel"), false},
		{"chart wants ordered", addonSTS(appsv1.OrderedReadyPodManagement, ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, cs := healService(t, kube.KusoAddonSpec{Kind: "redis", HA: true}, nil, tc.sts)
			s.healWorkloads(context.Background(), quiet)
			var opts *metav1.DeleteOptions
			for _, a := range cs.Actions() {
				if d, ok := a.(k8stesting.DeleteActionImpl); ok && d.Resource.Resource == "statefulsets" {
					opts = &d.DeleteOptions
				}
			}
			a, err := s.Kube.GetKusoAddon(context.Background(), "kuso", "alpha-db")
			if err != nil {
				t.Fatal(err)
			}
			if nudged := a.Annotations[helmrelease.ForceAnnotation] != ""; (opts != nil) != tc.want || nudged != tc.want {
				t.Fatalf("deleted = %v, rendered again = %v, want %v", opts != nil, nudged, tc.want)
			}
			if tc.want && (opts.PropagationPolicy == nil || *opts.PropagationPolicy != metav1.DeletePropagationOrphan || *opts.Preconditions.UID != "sts-1") {
				t.Errorf("delete options = %+v, want this one only, pods orphaned", opts)
			}
		})
	}
}

// Undoing a placement no node matched left the database Pending on the old
// template: a StatefulSet waits for that pod to become ready first.
func TestHealReplacesAPodThatCannotStartOnTheOldSettings(t *testing.T) {
	t.Parallel()
	yes := true
	pod := func(rev string, age time.Duration, st corev1.PodStatus) *corev1.Pod {
		l := addonLabels()
		l[appsv1.ControllerRevisionHashLabelKey] = rev
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-0", Namespace: "kuso", Labels: l, CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
				OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "alpha-db", UID: "sts-1", Controller: &yes}}},
			Status: st,
		}
	}
	unschedulable := corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse}}}
	pull := corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}}
	starting := corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}}
	for _, tc := range []struct {
		name string
		pod  *corev1.Pod
		want bool
	}{
		{"no node takes it", pod("old", 5*time.Minute, unschedulable), true},
		{"its image can't be pulled", pod("old", 5*time.Minute, pull), true},
		{"it is starting", pod("old", 5*time.Minute, starting), false},
		{"it runs", pod("old", 5*time.Minute, corev1.PodStatus{Phase: corev1.PodRunning}), false},
		{"it already has the current settings", pod("new", 5*time.Minute, unschedulable), false},
		{"it is new", pod("old", 5*time.Second, unschedulable), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, cs := healService(t, kube.KusoAddonSpec{Kind: "postgres"}, nil, addonSTS(appsv1.OrderedReadyPodManagement, ""), tc.pod)
			s.healWorkloads(context.Background(), quiet)
			_, err := cs.CoreV1().Pods("kuso").Get(context.Background(), "alpha-db-0", metav1.GetOptions{})
			if gone := apierrors.IsNotFound(err); gone != tc.want {
				t.Errorf("replaced = %v, want %v", gone, tc.want)
			}
		})
	}
}

type memStore map[string]string

func (m memStore) GetSetting(_ context.Context, k string) (string, error) { return m[k], nil }
func (m memStore) UpdateSettingLocked(_ context.Context, k, _ string, fn func(string) (string, error)) error {
	v, err := fn(m[k])
	if err == nil {
		m[k] = v
	}
	return err
}

func nodeClaim(name, node, provisioner string, labels map[string]string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: "pvc-1", Labels: labels,
			Annotations: map[string]string{annSelectedNode: node, annProvisioner: provisioner}},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
}

func claimPod(name, claim, node string, ready bool) *corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: addonLabels()},
		Spec: corev1.PodSpec{NodeName: node, Volumes: []corev1.Volume{{VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
	}
}

func cnpgCluster(name, primary string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "labels": map[string]any{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": name}},
		"spec":     map[string]any{"instances": int64(3)},
		"status":   map[string]any{"currentPrimary": primary},
	}
}

// A removed node's claims are only deleted for a replica another healthy
// member can rebuild: everything else on that node may still be recovered.
func TestLostReplicaClaimIsDeletedOnlyWithAHealthyCopy(t *testing.T) {
	t.Parallel()
	pgLabels := map[string]string{labelCNPGCluster: "alpha-db", labelCNPGInstance: "alpha-db-2"}
	redis := kube.KusoAddonSpec{Kind: "redis", HA: true}
	pg := kube.KusoAddonSpec{Kind: "postgres", HA: true}
	node2 := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2"}}
	for _, tc := range []struct {
		name     string
		spec     kube.KusoAddonSpec
		cluster  map[string]any
		claim    *corev1.PersistentVolumeClaim
		objs     []runtime.Object
		role     string
		recorded bool
		deleted  bool
	}{
		{name: "redis with a live master", spec: redis, claim: nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels()),
			objs: []runtime.Object{claimPod("alpha-db-1", "data-alpha-db-1", "n2", true)}, role: "master\n", recorded: true, deleted: true},
		{name: "redis with replicas only", spec: redis, claim: nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels()),
			objs: []runtime.Object{claimPod("alpha-db-1", "data-alpha-db-1", "n2", true)}, role: "slave\n", recorded: true},
		{name: "postgres with a ready primary", spec: pg, cluster: cnpgCluster("alpha-db", "alpha-db-1"), claim: nodeClaim("alpha-db-2", "n1", localPath, pgLabels),
			objs: []runtime.Object{claimPod("alpha-db-1", "alpha-db-1", "n2", true)}, recorded: true, deleted: true},
		{name: "postgres whose primary was the lost one", spec: pg, cluster: cnpgCluster("alpha-db", "alpha-db-2"), claim: nodeClaim("alpha-db-2", "n1", localPath, pgLabels),
			objs: []runtime.Object{claimPod("alpha-db-1", "alpha-db-1", "n2", true)}, recorded: true},
		{name: "postgres whose primary is not ready", spec: pg, cluster: cnpgCluster("alpha-db", "alpha-db-1"), claim: nodeClaim("alpha-db-2", "n1", localPath, pgLabels),
			objs: []runtime.Object{claimPod("alpha-db-1", "alpha-db-1", "n2", false)}, recorded: true},
		{name: "the only copy", spec: kube.KusoAddonSpec{Kind: "redis"}, claim: nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels()), role: "master\n"},
		{name: "a service's volume", spec: redis, claim: nodeClaim("uploads", "n1", localPath, map[string]string{"kuso.sislelabs.com/volume": "uploads"}), role: "master\n"},
		{name: "network storage", spec: redis, claim: nodeClaim("data-alpha-db-0", "n1", "csi.hetzner.cloud", addonLabels()), role: "master\n"},
		{name: "the node came back", spec: redis, claim: nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels()),
			objs: []runtime.Object{claimPod("alpha-db-1", "data-alpha-db-1", "n2", true), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}}, role: "master\n", recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			waiting := claimPod("waiting", tc.claim.Name, "", false)
			s, cs := healService(t, tc.spec, tc.cluster, append([]runtime.Object{node2, tc.claim, waiting}, tc.objs...)...)
			s.execFn = func(context.Context, string, string, string, []string) (string, string, error) {
				return tc.role, "", nil
			}
			store := memStore{}
			got, err := s.RecordLostClaims(ctx, store, []LostClaim{{Namespace: "kuso", Name: tc.claim.Name, UID: "pvc-1", Node: "n1"}})
			if err != nil || (len(got) == 1) != tc.recorded {
				t.Fatalf("recorded %v (%v), want %v", got, err, tc.recorded)
			}
			if err := s.dropLostClaims(ctx, quiet, store); err != nil {
				t.Fatal(err)
			}
			_, err = cs.CoreV1().PersistentVolumeClaims("kuso").Get(ctx, tc.claim.Name, metav1.GetOptions{})
			_, perr := cs.CoreV1().Pods("kuso").Get(ctx, "waiting", metav1.GetOptions{})
			if gone := apierrors.IsNotFound(err); gone != tc.deleted || apierrors.IsNotFound(perr) != tc.deleted {
				t.Errorf("claim deleted = %v, waiting pod deleted = %v, want %v", gone, apierrors.IsNotFound(perr), tc.deleted)
			}
			nodeBack := tc.name == "the node came back"
			if left := store[lostClaimsKey] != ""; left != (tc.recorded && !tc.deleted && !nodeBack) {
				t.Errorf("still waiting = %q", store[lostClaimsKey])
			}
		})
	}
}

func TestLostClaimIsNotDeletedWhenItWasReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := healService(t, kube.KusoAddonSpec{Kind: "redis", HA: true}, nil,
		nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels()), claimPod("alpha-db-1", "data-alpha-db-1", "n2", true))
	s.execFn = func(context.Context, string, string, string, []string) (string, string, error) {
		return "master", "", nil
	}
	raw, _ := json.Marshal([]LostClaim{{Namespace: "kuso", Name: "data-alpha-db-0", UID: "an-older-one", Node: "n1"}})
	store := memStore{lostClaimsKey: string(raw)}
	if err := s.dropLostClaims(ctx, quiet, store); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(ctx, "data-alpha-db-0", metav1.GetOptions{}); err != nil {
		t.Errorf("claim: %v", err)
	}
	if store[lostClaimsKey] != "" {
		t.Errorf("still waiting = %q", store[lostClaimsKey])
	}
}

func TestSetPlacement_RefusesToLeaveTheDataBehind(t *testing.T) {
	t.Parallel()
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	for _, tc := range []struct {
		name, provisioner, dataOn, pin string
		refused                        bool
	}{
		{"another node", localPath, "n1", "n2", true},
		{"the same node", localPath, "n1", "n1", false},
		{"storage that moves", "csi.hetzner.cloud", "n1", "n2", false},
		{"the data's node is gone", localPath, "n9", "n2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := healService(t, kube.KusoAddonSpec{Kind: "postgres"}, nil, node("n1"), node("n2"),
				nodeClaim("data-alpha-db-0", tc.dataOn, tc.provisioner, addonLabels()))
			err := s.SetPlacement(context.Background(), "alpha", "db", &kube.KusoPlacement{Nodes: []string{tc.pin}})
			if refused := errors.Is(err, ErrInvalid); refused != tc.refused || (err != nil && !refused) {
				t.Fatalf("err = %v, want refused %v", err, tc.refused)
			}
			if tc.refused && !strings.Contains(err.Error(), "data-alpha-db-0 is stored on node n1") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// A pin that lands while the scheduler is still choosing where the first
// volume goes left the addon Pending for good.
func TestSetPlacement_WaitsForANewAddonsVolume(t *testing.T) {
	t.Parallel()
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	unbound := nodeClaim("data-alpha-db-0", "n1", localPath, addonLabels())
	unbound.Status.Phase = corev1.ClaimPending
	external := &kube.KusoAddonExternal{SecretName: "x"}
	for _, tc := range []struct {
		name  string
		age   time.Duration
		spec  kube.KusoAddonSpec
		claim *corev1.PersistentVolumeClaim
		wait  bool
	}{
		{"no volume yet", 5 * time.Second, kube.KusoAddonSpec{Kind: "postgres"}, nil, true},
		{"volume being made", 5 * time.Second, kube.KusoAddonSpec{Kind: "postgres"}, unbound, true},
		{"volume ready", 5 * time.Second, kube.KusoAddonSpec{Kind: "postgres"}, nodeClaim("data-alpha-db-0", "n2", localPath, addonLabels()), false},
		{"can't start where it is", time.Hour, kube.KusoAddonSpec{Kind: "postgres"}, unbound, false},
		{"runs elsewhere", 5 * time.Second, kube.KusoAddonSpec{Kind: "postgres", External: external}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []runtime.Object{node("n1"), node("n2")}
			if tc.claim != nil {
				objs = append(objs, tc.claim)
			}
			s, _ := healService(t, tc.spec, nil, objs...)
			ctx := context.Background()
			if _, err := s.Kube.UpdateKusoAddonWithRetry(ctx, "kuso", "alpha-db", func(a *kube.KusoAddon) error {
				a.CreationTimestamp = metav1.NewTime(time.Now().Add(-tc.age))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			err := s.SetPlacement(ctx, "alpha", "db", &kube.KusoPlacement{Nodes: []string{"n2"}})
			if waits := errors.Is(err, ErrConflict); waits != tc.wait || (err != nil && !waits) {
				t.Fatalf("err = %v, want a wait: %v", err, tc.wait)
			}
		})
	}
}
