package pitr

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Watcher finishes what the API started: it reports how restores ended and
// cleans up databases whose archiving was turned off. Runs on the leader.
type Watcher struct {
	Kube      *kube.Client
	Namespace string
	Notify    *notify.Dispatcher
	Audit     *audit.Service
	Logger    *slog.Logger
	Interval  time.Duration
	// Cleanup drops the replication role, slot and pg_hba line from the
	// addon's database (addons.Service.CleanupPITR).
	Cleanup func(ctx context.Context, ns, addonCR string) error
}

func (w *Watcher) Run(ctx context.Context) {
	if w.Interval <= 0 {
		w.Interval = time.Minute
	}
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w.tick(ctx)
	}
}

func (w *Watcher) tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	namespaces := []string{w.Namespace}
	projects, err := w.Kube.ListKusoProjects(ctx, w.Namespace)
	if err != nil {
		w.Logger.Warn("pitr: list projects", "err", err)
		return
	}
	seen := map[string]bool{w.Namespace: true}
	for i := range projects {
		if ns := projects[i].Spec.Namespace; ns != "" && !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	for _, ns := range namespaces {
		list, err := w.Kube.ListKusoAddons(ctx, ns)
		if err != nil {
			w.Logger.Warn("pitr: list addons", "namespace", ns, "err", err)
			continue
		}
		for i := range list {
			a := &list[i]
			if a.DeletionTimestamp != nil {
				continue
			}
			if a.Spec.RestoreFrom != nil {
				w.reportRestore(ctx, ns, a)
			}
			if a.Annotations[CleanupAnnotation] != "" && !a.PITREnabled() {
				w.cleanup(ctx, ns, a)
			}
		}
	}
}

func (w *Watcher) annotate(ctx context.Context, ns, name, key, value string) error {
	_, err := w.Kube.UpdateKusoAddonWithRetry(ctx, ns, name, func(a *kube.KusoAddon) error {
		if value == "" {
			delete(a.Annotations, key)
			return nil
		}
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[key] = value
		return nil
	})
	return err
}

// reportRestore records and announces a restore's end, once per outcome.
func (w *Watcher) reportRestore(ctx context.Context, ns string, a *kube.KusoAddon) {
	var prev RestoreResult
	_ = json.Unmarshal([]byte(a.Annotations[RestoreResultAnnotation]), &prev)
	if prev.Phase == RestoreDone {
		return
	}
	res, err := RestoreStatus(ctx, w.Kube, ns, a)
	if err != nil {
		w.Logger.Warn("pitr: restore status", "addon", a.Name, "err", err)
		return
	}
	if res.Message == restoreSealing && !a.Spec.RestoreFrom.Finished {
		if _, err := w.Kube.UpdateKusoAddonWithRetry(ctx, ns, a.Name, func(a *kube.KusoAddon) error {
			if a.Spec.RestoreFrom != nil {
				a.Spec.RestoreFrom.Finished = true
			}
			return nil
		}); err != nil {
			w.Logger.Warn("pitr: mark restore finished", "addon", a.Name, "err", err)
		}
		return
	}
	if res.Phase == RestoreRunning || res.Phase == prev.Phase {
		return
	}
	raw, _ := json.Marshal(res)
	// Recorded first: a crash in between costs one notification, not a
	// repeat every minute.
	if err := w.annotate(ctx, ns, a.Name, RestoreResultAnnotation, string(raw)); err != nil {
		w.Logger.Warn("pitr: record restore result", "addon", a.Name, "err", err)
		return
	}
	ev := restoreEvent(a, *res)
	w.Logger.Info("pitr: restore ended", "addon", a.Name, "phase", res.Phase, "recoveredTo", res.RecoveredTo, "message", res.Message)
	if a.Labels[kube.LabelRehearsal] != "" {
		// A rehearsal's own copy: the rehearsal reports on it.
		return
	}
	if w.Audit != nil {
		sev := "info"
		if res.Phase == RestoreFailed {
			sev = "error"
		}
		w.Audit.Log(ctx, audit.Entry{User: "system", Severity: sev, Action: "addon.pitr_restore_" + res.Phase,
			Pipeline: a.Spec.Project, App: a.Name, Resource: "kusoaddon", Message: ev.Body})
	}
	if w.Notify != nil {
		w.Notify.Emit(ev)
	}
}

func restoreEvent(a *kube.KusoAddon, res RestoreResult) notify.Event {
	ev := notify.Event{
		Type: notify.EventBackupOK, Severity: "info", Timestamp: time.Now().UTC(), Project: a.Spec.Project,
		URL:   "/projects/" + url.PathEscape(a.Spec.Project) + "?addon=" + url.QueryEscape(a.Name) + "&tab=backups",
		Extra: map[string]string{"kind": "pitr-restore", "addon": res.SourceAddon},
	}
	if res.Phase == RestoreDone {
		at := res.RecoveredTo
		if at == "" {
			at = "the base backup (no later transaction)"
		}
		ev.Title = "✓ Point-in-time restore finished"
		ev.Body = fmt.Sprintf("%s was restored from %s to %s. Last transaction in the copy: %s. No service uses it yet.", a.Name, res.SourceAddon, res.TargetTime, at)
	} else {
		ev.Type, ev.Severity = notify.EventBackupFailed, "error"
		ev.Title = "✗ Point-in-time restore failed"
		ev.Body = fmt.Sprintf("%s could not be restored from %s to %s: %s. The source is untouched.", a.Name, res.SourceAddon, res.TargetTime, res.Message)
	}
	ev.Description = ev.Body
	return ev
}

// cleanup waits for the archiver to be gone (it would re-create what is
// dropped here) and the database to be up.
func (w *Watcher) cleanup(ctx context.Context, ns string, a *kube.KusoAddon) {
	if w.Cleanup == nil {
		return
	}
	gone, err := ArchiverGone(ctx, w.Kube, ns, a.Name)
	if err != nil {
		w.Logger.Warn("pitr: check archiver", "addon", a.Name, "err", err)
		return
	}
	db, err := DatabaseState(ctx, w.Kube, ns, a.Name)
	if err != nil || !gone || db.ReadySince.IsZero() {
		return
	}
	if err := w.Cleanup(ctx, ns, a.Name); err != nil {
		w.Logger.Warn("pitr: clean up after disable (will retry)", "addon", a.Name, "err", err)
		return
	}
	if err := w.annotate(ctx, ns, a.Name, CleanupAnnotation, ""); err != nil {
		w.Logger.Warn("pitr: clear cleanup marker", "addon", a.Name, "err", err)
	}
}
