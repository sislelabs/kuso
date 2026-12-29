package kube

import (
	"context"
	"testing"
	"time"
)

// TestCache_NamespaceFilter ensures the cache respects the namespace
// argument: a CR in ns "other" is invisible to a list scoped to "kuso".
// The cache watches cluster-wide; the namespace filter is applied at
// read time, and we want to be sure that filter actually filters.
func TestCache_NamespaceFilter(t *testing.T) {
	t.Parallel()
	c := fakeClient(t,
		seed(GVRProjects, "KusoProject", "kuso", "alpha", nil),
		seed(GVRProjects, "KusoProject", "other", "gamma", nil),
	)
	c.EnableCache()
	t.Cleanup(func() { c.Cache.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.Cache.WaitForSync(ctx) {
		t.Fatal("informer never synced")
	}

	in, err := c.ListKusoProjects(ctx, "kuso")
	if err != nil {
		t.Fatalf("list kuso: %v", err)
	}
	if len(in) != 1 || in[0].Name != "alpha" {
		t.Errorf("kuso ns: want [alpha], got %+v", in)
	}

	out, err := c.ListKusoProjects(ctx, "other")
	if err != nil {
		t.Fatalf("list other: %v", err)
	}
	if len(out) != 1 || out[0].Name != "gamma" {
		t.Errorf("other ns: want [gamma], got %+v", out)
	}
}

// TestCache_DeepCopyIsolation verifies the cache hands back independent
// copies. A caller that mutates a returned struct must not corrupt the
// next caller's view. Without DeepCopy in listFromCache this would fail.
func TestCache_DeepCopyIsolation(t *testing.T) {
	t.Parallel()
	c := fakeClient(t,
		seed(GVRProjects, "KusoProject", "kuso", "alpha", map[string]any{
			"baseDomain": "alpha.example.com",
		}),
	)
	c.EnableCache()
	t.Cleanup(func() { c.Cache.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.Cache.WaitForSync(ctx) {
		t.Fatal("informer never synced")
	}

	first, err := c.ListKusoProjects(ctx, "kuso")
	if err != nil {
		t.Fatalf("first list: %v", err)
	}
	if len(first) != 1 {
		t.Fatalf("want 1, got %d", len(first))
	}
	// Stomp the returned struct.
	first[0].Spec.BaseDomain = "MUTATED"

	second, err := c.ListKusoProjects(ctx, "kuso")
	if err != nil {
		t.Fatalf("second list: %v", err)
	}
	if len(second) != 1 {
		t.Fatalf("want 1, got %d", len(second))
	}
	if second[0].Spec.BaseDomain != "alpha.example.com" {
		t.Errorf("cache leaked mutation across reads: BaseDomain=%q (want alpha.example.com)",
			second[0].Spec.BaseDomain)
	}
}
