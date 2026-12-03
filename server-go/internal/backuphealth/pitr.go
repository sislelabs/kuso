package backuphealth

import (
	"context"
	"sync"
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
	// Unreadable: the archive couldn't be read, so the state is unknown.
	Unreadable bool `json:"unreadable,omitempty"`
}

const pitrCheckTimeout = 15 * time.Second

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
// so an archiver that runs but uploads nothing reads as behind. An archive
// that can't be read is reported on its own row (PITR.Unreadable); false
// means the addons themselves couldn't be listed.
func ApplyPITR(ctx context.Context, kc *kube.Client, namespace string, rows []AddonBackupStatus) bool {
	if kc == nil || kc.Clientset == nil {
		return true
	}
	return applyPITR(ctx, kc, clusterPITR(kc, namespace), rows)
}

func applyPITR(ctx context.Context, kc *kube.Client, check pitrChecker, rows []AddonBackupStatus) bool {
	complete := true
	byNS := map[string]map[string]*kube.KusoAddon{}
	type result struct {
		row     *AddonBackupStatus
		addon   *kube.KusoAddon
		verdict pitr.Verdict
		err     error
	}
	var todo []*result
	for i := range rows {
		r := &rows[i]
		if r.Kind != "postgres" || r.InBin {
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
		todo = append(todo, &result{row: r, addon: a})
	}
	// Each archive gets its own budget, so one bucket that hangs doesn't
	// make every other archive unreadable too.
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, t := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, pitrCheckTimeout)
			defer cancel()
			t.verdict, t.err = check(cctx, t.row.Namespace, t.row.Project, t.addon)
		}()
	}
	wg.Wait()
	for _, t := range todo {
		r, v := t.row, t.verdict
		if t.err != nil {
			r.PITR = &PITRStatus{State: "unknown", Healthy: true, Unreadable: true, Detail: "the WAL archive can't be read: " + t.err.Error()}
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
		} else if r.Unprotected && v.State == pitr.StateArchiving {
			r.Unprotected = false
			r.Detail += "; point-in-time recovery is on"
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

// settlePITRReads counts consecutive failed archive reads. Under the bound
// it returns false: the verdict of that addon is still open. Past it the
// failure becomes the row's own verdict, so one unreadable archive alerts
// by name and never mutes anything else.
func (w *Watcher) settlePITRReads(rows []AddonBackupStatus) bool {
	settled := true
	seen := map[string]int{}
	for i := range rows {
		r := &rows[i]
		if r.PITR == nil || !r.PITR.Unreadable {
			continue
		}
		key := r.Namespace + "/" + r.Addon
		n := w.pitrUnread[key] + 1
		seen[key] = n
		if n < maxIncompleteTicks {
			settled = false
			continue
		}
		r.PITR.Healthy, r.Healthy = false, false
		if r.Detail != "" {
			r.Detail = r.PITR.Detail + " · " + r.Detail
		} else {
			r.Detail = r.PITR.Detail
		}
	}
	w.pitrUnread = seen
	return settled
}
