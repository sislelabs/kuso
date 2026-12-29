package handlers

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
)

// r9h A9H-2: a failed database copy into an environment is a needs item,
// not only a log line; a running or landed one is not.
func TestSeedNeeds(t *testing.T) {
	t.Parallel()
	clone := func(name string, ann map[string]string) kube.KusoAddon {
		return kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann,
			Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "staging"}}}
	}
	items := seedNeeds([]kube.KusoAddon{
		clone("shop-db-staging", map[string]string{kube.AnnSeedPending: "shop-db", kube.AnnSeedFailed: "seed job did not complete"}),
		clone("shop-cache-staging", map[string]string{kube.AnnSeedPending: "shop-cache"}),
		clone("shop-s3-staging", map[string]string{kube.AnnSeededAt: "2026-12-05T00:00:00Z"}),
	})
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.Kind != needs.KindSeedFailed || it.Addon != "db-staging" || it.Env != "staging" || it.Cause != "seed job did not complete" ||
		len(it.Fixes) != 1 || !strings.Contains(it.Fixes[0].CLI, "kuso environment delete shop staging") {
		t.Fatalf("item = %+v", it)
	}
}
