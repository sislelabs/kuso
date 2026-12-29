package registrybackup

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// NewWorker is a Worker on this instance's registry and backup storage. A
// handler uses one to read the bucket; only the leader's is Run.
func NewWorker(db Settings, kc *kube.Client, ns string, logger *slog.Logger) *Worker {
	return &Worker{
		DB: db, Kube: kc, Namespace: ns, RegistryHost: builds.RegistryHost, Logger: logger,
		Registry: &HTTPRegistry{Base: "http://" + builds.RegistryHost, HTTP: builds.RegistryHTTPClient(0)},
	}
}

// OtherKeys lists the key ids of trees in the bucket that this instance's
// key doesn't open, as after a rebuilt cluster made itself a new one.
func (v *Vault) OtherKeys(ctx context.Context) ([]string, error) {
	return v.Bucket.Children(ctx, Root, v.prefix)
}

// leftBehind says which trees no run cleans up: only their own key tells what
// their snapshots need.
func (v *Vault) leftBehind(ctx context.Context) string {
	ids, err := v.OtherKeys(ctx)
	if err != nil || len(ids) == 0 {
		return ""
	}
	return fmt.Sprintf("Backups under another key are never cleaned up: %s in the backup bucket. Delete those folders once you don't need them", Root+strings.Join(ids, ", "+Root))
}
