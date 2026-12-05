package platformharden

import (
	"context"
	"io"
	"log/slog"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func replicaDeployment(ns, name string, replicas int32, annotations map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: annotations},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
}

func nodes(n int) []runtime.Object {
	out := make([]runtime.Object, 0, n)
	for i := range n {
		out = append(out, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-" + string(rune('a'+i))}})
	}
	return out
}

func rightSize(t *testing.T, objs ...runtime.Object) map[string]*appsv1.Deployment {
	t.Helper()
	cs := fake.NewSimpleClientset(objs...)
	RightSizeSingleNode(context.Background(), &kube.Client{Clientset: cs}, "kuso", slog.New(slog.NewTextHandler(io.Discard, nil)))
	list, err := cs.AppsV1().Deployments("").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*appsv1.Deployment{}
	for i := range list.Items {
		d := &list.Items[i]
		out[d.Namespace+"/"+d.Name] = d
	}
	return out
}

func TestRightSizeSingleNode_ScalesOldDefaultToOne(t *testing.T) {
	got := rightSize(t, append(nodes(1),
		replicaDeployment("kuso", "kuso-activator", 2, nil),
		replicaDeployment("kuso", "kuso-pgbouncer", 2, nil),
		replicaDeployment("tenant", "kuso-activator", 2, nil),
		replicaDeployment("kuso", "kuso-server", 2, nil),
	)...)
	for _, key := range []string{"kuso/kuso-activator", "kuso/kuso-pgbouncer"} {
		d := got[key]
		if *d.Spec.Replicas != 1 {
			t.Errorf("%s: replicas = %d, want 1", key, *d.Spec.Replicas)
		}
		if _, ok := d.Annotations[SingleNodeReplicasAnnotation]; !ok {
			t.Errorf("%s: not annotated: %v", key, d.Annotations)
		}
	}
	for _, key := range []string{"tenant/kuso-activator", "kuso/kuso-server"} {
		if r := *got[key].Spec.Replicas; r != 2 {
			t.Errorf("%s: replicas = %d, must be left at 2", key, r)
		}
	}
}

func TestRightSizeSingleNode_LeavesEverythingElseAlone(t *testing.T) {
	cases := map[string]struct {
		nodes       int
		replicas    int32
		annotations map[string]string
	}{
		"two nodes":                   {2, 2, nil},
		"three nodes":                 {3, 2, nil},
		"no nodes listed":             {0, 2, nil},
		"operator set 3":              {1, 3, nil},
		"already one":                 {1, 1, nil},
		"scaled before, back up at 2": {1, 2, map[string]string{SingleNodeReplicasAnnotation: "scaled from 2 to 1"}},
	}
	for name, tc := range cases {
		got := rightSize(t, append(nodes(tc.nodes),
			replicaDeployment("kuso", "kuso-activator", tc.replicas, tc.annotations),
			replicaDeployment("kuso", "kuso-pgbouncer", tc.replicas, tc.annotations),
		)...)
		for _, key := range []string{"kuso/kuso-activator", "kuso/kuso-pgbouncer"} {
			if r := *got[key].Spec.Replicas; r != tc.replicas {
				t.Errorf("%s: %s replicas = %d, want %d", name, key, r, tc.replicas)
			}
		}
	}
}

func TestRightSizeSingleNode_MissingDeploymentsAreSkipped(t *testing.T) {
	got := rightSize(t, append(nodes(1), replicaDeployment("kuso", "kuso-activator", 2, nil))...)
	if r := *got["kuso/kuso-activator"].Spec.Replicas; r != 1 {
		t.Errorf("activator replicas = %d, want 1", r)
	}
}

// One replica under a minAvailable PDB would make the node undrainable.
// The minAvailable: 1 every install before the single-node sizing got is
// switched to the maxUnavailable: 1 current manifests ship (the same with
// two replicas); any other minAvailable is an operator's and stays, with
// the Deployment left at 2.
func TestRightSizeSingleNode_PDBs(t *testing.T) {
	one, two := intstr.FromInt32(1), intstr.FromInt32(2)
	pdb := func(name string, spec policyv1.PodDisruptionBudgetSpec) *policyv1.PodDisruptionBudget {
		return &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: name, ResourceVersion: "7"}, Spec: spec}
	}
	cs := fake.NewSimpleClientset(append(nodes(1),
		replicaDeployment("kuso", "kuso-activator", 2, nil),
		replicaDeployment("kuso", "kuso-pgbouncer", 2, nil),
		pdb("kuso-activator", policyv1.PodDisruptionBudgetSpec{MinAvailable: &one}),
		pdb("kuso-pgbouncer", policyv1.PodDisruptionBudgetSpec{MinAvailable: &two}),
	)...)
	RightSizeSingleNode(context.Background(), &kube.Client{Clientset: cs}, "kuso", slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	act, _ := cs.AppsV1().Deployments("kuso").Get(ctx, "kuso-activator", metav1.GetOptions{})
	if r := *act.Spec.Replicas; r != 1 {
		t.Errorf("activator under the old minAvailable: 1 PDB: replicas = %d, want 1", r)
	}
	actPDB, _ := cs.PolicyV1().PodDisruptionBudgets("kuso").Get(ctx, "kuso-activator", metav1.GetOptions{})
	if actPDB.Spec.MinAvailable != nil || actPDB.Spec.MaxUnavailable == nil || actPDB.Spec.MaxUnavailable.IntValue() != 1 {
		t.Errorf("activator PDB = %+v, want maxUnavailable: 1 only", actPDB.Spec)
	}
	pool, _ := cs.AppsV1().Deployments("kuso").Get(ctx, "kuso-pgbouncer", metav1.GetOptions{})
	if r := *pool.Spec.Replicas; r != 2 {
		t.Errorf("pgbouncer under minAvailable: 2: replicas = %d, want 2", r)
	}
	poolPDB, _ := cs.PolicyV1().PodDisruptionBudgets("kuso").Get(ctx, "kuso-pgbouncer", metav1.GetOptions{})
	if poolPDB.Spec.MinAvailable == nil || poolPDB.Spec.MinAvailable.IntValue() != 2 || poolPDB.Spec.MaxUnavailable != nil {
		t.Errorf("operator's pgbouncer PDB changed: %+v", poolPDB.Spec)
	}
}

func TestSingleNodePatch_GuardsWithResourceVersion(t *testing.T) {
	d := replicaDeployment("kuso", "kuso-activator", 2, nil)
	d.ResourceVersion = "42"
	p := singleNodePatch(d)
	if rv := p["metadata"].(map[string]any)["resourceVersion"]; rv != "42" {
		t.Errorf("resourceVersion = %v, want 42", rv)
	}
}
