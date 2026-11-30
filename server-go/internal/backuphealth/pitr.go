package backuphealth

import (
	"context"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// PITRStatus is continuous archiving's share of an addon's backup row.
type PITRStatus struct {
	State          string `json:"state"`
	LastArchivedAt string `json:"lastArchivedAt,omitempty"`
	Healthy        bool   `json:"healthy"`
	Detail         string `json:"detail,omitempty"`
}

// pitrChecker judges one addon's archive; pitr.Check in production.
type pitrChecker func(ctx context.Context, ns, project string, a *kube.KusoAddon) (pitr.Verdict, error)

func clusterPITR(kc *kube.Client, homeNS string) pitrChecker {
	return func(ctx context.Context, ns, project string, a *kube.KusoAddon) (pitr.Verdict, error) {
		_, v, err := pitr.Check(ctx, kc, homeNS, ns, project, a, time.Now())
		return v, err
	}
}

// ApplyPITR adds the archiving verdict to the rows of addons that have
// point-in-time recovery on. The verdict comes from what is in the bucket,
// so an archiver that runs but uploads nothing reads as behind. false: an
// archive couldn't be read, so its row's verdict is unknown.
func ApplyPITR(ctx context.Context, kc *kube.Client, namespace string, rows []AddonBackupStatus) bool {
	if kc == nil || kc.Clientset == nil {
		return true
	}
	return applyPITR(ctx, kc, clusterPITR(kc, namespace), rows)
}

func applyPITR(ctx context.Context, kc *kube.Client, check pitrChecker, rows []AddonBackupStatus) bool {
	complete := true
	byNS := map[string]map[string]*kube.KusoAddon{}
	for i := range rows {
		r := &rows[i]
		if r.Kind != "postgres" {
			continue
		}
		if byNS[r.Namespace] == nil {
			list, err := kc.ListKusoAddons(ctx, r.Namespace)
			if err != nil {
				complete = false
				continue
			}
			m := make(map[string]*kube.KusoAddon, len(list))
			for j := range list {
				m[list[j].Name] = &list[j]
			}
			byNS[r.Namespace] = m
		}
		a := byNS[r.Namespace][r.Addon]
		if !a.PITREnabled() {
			continue
		}
		v, err := check(ctx, r.Namespace, r.Project, a)
		if err != nil {
			complete = false
			r.PITR = &PITRStatus{State: "unknown", Healthy: true, Detail: "the WAL archive can't be read: " + err.Error()}
			continue
		}
		p := &PITRStatus{State: v.State, Healthy: v.Healthy, Detail: v.Detail}
		if !v.LastArchivedAt.IsZero() {
			p.LastArchivedAt = v.LastArchivedAt.UTC().Format(time.RFC3339)
		}
		r.PITR = p
		if !r.Covered {
			// Archiving is the backup here; there is no dump schedule to judge.
			r.Covered, r.SecretPresent, r.Unprotected = true, true, false
			r.LastSuccessAt = p.LastArchivedAt
			r.Detail = "no scheduled dump; point-in-time recovery is on"
		}
		if !v.Healthy {
			r.Healthy = false
			msg := "point-in-time recovery " + v.State + ": " + v.Detail
			if r.Detail != "" {
				msg += " · " + r.Detail
			}
			r.Detail = msg
		}
	}
	return complete
}
