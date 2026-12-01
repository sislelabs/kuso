package builds

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// annPredeploySnapshots records, per env, the snapshot taken before this
// attempt's release hook. A promotion that is re-entered (restart, lost
// lease, the promote budget) finds it here: a second snapshot would be of a
// database the hook has already changed.
const annPredeploySnapshots = "kuso.sislelabs.com/predeploy-snapshots"

// annPredeploySnapshotKeys lists every snapshot taken for the build, oldest
// first, so the one from before the first attempt stays known.
const annPredeploySnapshotKeys = "kuso.sislelabs.com/predeploy-snapshot-keys"

type predeploySnapshot struct {
	// Attempt is the release retry it belongs to, "" for the first run.
	Attempt string   `json:"attempt,omitempty"`
	Keys    []string `json:"keys"`
}

func predeploySnapshots(b *kube.KusoBuild) map[string]predeploySnapshot {
	out := map[string]predeploySnapshot{}
	_ = json.Unmarshal([]byte(b.Annotations[annPredeploySnapshots]), &out)
	return out
}

// snapshotBeforeRelease takes the env's snapshot once per attempt and records
// it on the build before the hook may start.
func (p *Poller) snapshotBeforeRelease(ctx context.Context, ns string, b *kube.KusoBuild, e *kube.KusoEnvironment) ([]string, error) {
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name)
	if err != nil {
		return nil, fmt.Errorf("read build: %w", err)
	}
	attempt := cur.Annotations[annRetryRelease]
	if s, ok := predeploySnapshots(cur)[e.Name]; ok && s.Attempt == attempt {
		return s.Keys, nil
	}
	keys, err := runPredeploySnapshot(ctx, ns, e, p.Snapshotter)
	if err != nil {
		return nil, err
	}
	if cur, err = p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name); err != nil {
		return nil, fmt.Errorf("record snapshot: %w", err)
	}
	all := predeploySnapshots(cur)
	all[e.Name] = predeploySnapshot{Attempt: attempt, Keys: keys}
	rec, err := json.Marshal(all)
	if err != nil {
		return nil, err
	}
	var listed []string
	if prev := cur.Annotations[annPredeploySnapshotKeys]; prev != "" {
		listed = strings.Split(prev, ",")
	}
	for _, k := range keys {
		if !slices.Contains(listed, k) {
			listed = append(listed, k)
		}
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		annPredeploySnapshots: string(rec), annPredeploySnapshotKeys: strings.Join(listed, ","),
	}}})
	if err != nil {
		return nil, err
	}
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return nil, fmt.Errorf("record snapshot: %w", err)
	}
	return keys, nil
}

// forgetSnapshot drops the env's record: the hook it was taken for did not
// start. The key stays listed.
func (p *Poller) forgetSnapshot(ctx context.Context, ns string, b *kube.KusoBuild, e *kube.KusoEnvironment) error {
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name)
	if err != nil {
		return fmt.Errorf("read build: %w", err)
	}
	all := predeploySnapshots(cur)
	if _, ok := all[e.Name]; !ok {
		return nil
	}
	delete(all, e.Name)
	rec, err := json.Marshal(all)
	if err != nil {
		return err
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, annPredeploySnapshots, rec)
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("drop snapshot record: %w", err)
	}
	return nil
}
