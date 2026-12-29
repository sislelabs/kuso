package previewdb

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"log/slog"

	"kuso/server/internal/kube"
)

func TestEnsurePRAddons_ClonesMySQLAndMongoEmpty(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "sql", "mysql"), addonCR("alpha", "docs", "mongodb"),
		addonCR("alpha", "kv", "valkey"), addonCR("alpha", "files", "s3"), addonCR("alpha", "mq", "nats"))
	_, byOrigin, err := c.EnsurePRAddons(context.Background(), "alpha", 7, "staging")
	if err != nil {
		t.Fatal(err)
	}
	if len(byOrigin) != 3 {
		t.Errorf("cloned %v, want sql, docs and kv", byOrigin)
	}
	for _, n := range []string{"alpha-sql-pr-7", "alpha-docs-pr-7", "alpha-kv-pr-7"} {
		if a := getAddon(t, dyn, n); a.Annotations[seedPendingAnnotation] != "" {
			t.Errorf("%s: a seed is owed for a kind that has none", n)
		}
	}
}

// An env with two databases runs its migrations once per image.
func TestWatchAndMigrate_OneCloneOwnsTheHook(t *testing.T) {
	t.Parallel()
	clone := func(name, kind string) *kube.KusoAddon {
		a := addonCR("alpha", name, kind)
		a.Labels[kube.LabelEnv] = "preview-pr-7"
		return a
	}
	for _, tc := range []struct {
		watch string
		conns []string
		jobs  int
	}{
		{"alpha-sql-pr-7", []string{"alpha-sql-pr-7-conn"}, 1},
		{"alpha-sql-pr-7", []string{"alpha-sql-pr-7-conn", "alpha-pg-pr-7-conn"}, 0},
		{"alpha-sql-pr-7", []string{"alpha-sql-pr-7-conn", "alpha-docs-pr-7-conn"}, 0},
		{"alpha-docs-pr-7", []string{"alpha-sql-pr-7-conn", "alpha-docs-pr-7-conn"}, 1},
		{"alpha-pg-pr-7", []string{"alpha-sql-pr-7-conn", "alpha-pg-pr-7-conn"}, 1},
	} {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
		})
		for _, a := range []*kube.KusoAddon{clone("sql-pr-7", "mysql"), clone("docs-pr-7", "mongodb"), clone("pg-pr-7", "postgres")} {
			mustSeed(t, dyn, kube.GVRAddons, "KusoAddon", a)
		}
		env := previewEnvCR("alpha-web-pr-7", tc.conns, []string{"migrate"}, "new")
		env.Labels = map[string]string{kube.LabelEnv: "preview-pr-7"}
		mustSeed(t, dyn, kube.GVREnvironments, "KusoEnvironment", &env)
		c := &Cloner{Kube: &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}, Logger: slog.Default(), Namespace: "kuso", BaseCtx: context.Background()}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		c.watchAndMigrate(ctx, "kuso", "alpha", "preview-pr-7", tc.watch, map[string]string{}, nil, 10*time.Millisecond)
		cancel()
		jobs, err := c.Kube.Clientset.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
		if err != nil || len(jobs.Items) != tc.jobs {
			t.Errorf("%s with %v: %d jobs, want %d (%v)", tc.watch, tc.conns, len(jobs.Items), tc.jobs, err)
		}
	}
}
