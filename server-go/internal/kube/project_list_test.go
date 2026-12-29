package kube

import (
	"context"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"kuso/server/internal/testsh"
)

// A teardown finds the project's CRs whether the label or only spec.project
// names it, and never another project's.
func TestLiveProjectCRs(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	run := func(name, label, project string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoRun",
			"metadata": map[string]any{"name": name, "namespace": "kuso"},
			"spec":     map[string]any{"project": project},
		}}
		if label != "" {
			u.SetLabels(map[string]string{LabelProject: label})
		}
		return u
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		GVRProjects: "KusoProjectList", GVRServices: "KusoServiceList", GVREnvironments: "KusoEnvironmentList",
		GVRAddons: "KusoAddonList", GVRBuilds: "KusoBuildList", GVRCrons: "KusoCronList", GVRRuns: "KusoRunList",
	}, run("labelled", "p", "p"), run("legacy", "", "p"), run("other", "q", "q"), run("otherlegacy", "", "q"))
	names := func(c *Client) []string {
		t.Helper()
		items, err := c.LiveProjectCRs(context.Background(), GVRRuns, "kuso", "p")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for i := range items {
			out = append(out, items[i].GetName())
		}
		slices.Sort(out)
		return out
	}
	want := []string{"labelled", "legacy"}
	c := &Client{Dynamic: dyn}
	if got := names(c); !slices.Equal(got, want) {
		t.Errorf("cold cache: %v, want %v", got, want)
	}
	c.Cache = NewCache(c)
	c.Cache.Start()
	defer c.Cache.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.Cache.WaitForSync(ctx) {
		t.Fatal("informers did not sync")
	}
	if got := names(c); !slices.Equal(got, want) {
		t.Errorf("warm cache: %v, want %v", got, want)
	}
	// Not in the informer yet.
	c.Cache.Stop()
	if _, err := dyn.Resource(GVRRuns).Namespace("kuso").Create(ctx, run("new", "p", "p"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := names(c); !slices.Equal(got, append(want, "new")) {
		t.Errorf("created just now: %v", got)
	}
}
