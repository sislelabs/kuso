package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// r9h A9H-2: an environment whose database is still being copied, or whose
// copy failed, says so in `environment get` instead of only listing names.
func TestEnvGroupShowsItsDatabaseSeeds(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 1)
	putCR(srv, "kusoenvironments", "KusoEnvironment", "shop-s00-staging",
		map[string]any{labelService: "s00", labelEnv: "staging"}, map[string]any{"service": "shop-s00", "kind": "custom"})
	for name, ann := range map[string]map[string]any{
		"shop-db-staging":    {kube.AnnSeedPending: "shop-db"},
		"shop-cache-staging": {kube.AnnSeedPending: "shop-cache", kube.AnnSeedFailed: "seed job did not complete"},
		"shop-s3-staging":    {},
	} {
		srv.Put(opCRDs+"kusoaddons", map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoAddon",
			"metadata": map[string]any{"name": name, "namespace": "kuso", "annotations": ann,
				"labels": map[string]any{labelProject: "shop", labelEnv: "staging"}},
			"spec": map[string]any{"project": "shop", "kind": "postgres"},
		})
	}
	g, err := s.GetEnvGroup(context.Background(), "shop", "staging")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]EnvSeed{}
	for _, sd := range g.Seeds {
		got[sd.Addon] = sd
	}
	if len(got) != 2 || got["db-staging"].State != kube.SeedRunning ||
		got["cache-staging"].State != kube.SeedFailed || got["cache-staging"].Reason != "seed job did not complete" {
		t.Fatalf("seeds = %+v", g.Seeds)
	}
}
