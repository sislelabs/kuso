package backupjobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/volbackup"
)

const (
	// notifiedAnnotation marks a Job whose outcome has been announced.
	notifiedAnnotation = "kuso.sislelabs.com/outcome-notified"
	// staleAfter: an outcome older than this was before the last restart or
	// upgrade and is nobody's news any more.
	staleAfter   = time.Hour
	watchEvery   = 15 * time.Second
	watchTimeout = 45 * time.Second
)

// Watcher announces how restores ended and which manual backups and drills
// failed. Runs on the leader.
type Watcher struct {
	Kube   *kube.Client
	Notify *notify.Dispatcher
	Logger *slog.Logger

	now  func() time.Time
	emit func(notify.Event) error

	// settled holds the good backups already checked against open failures.
	settled map[types.UID]bool
	// told holds the outcomes sent whose Job isn't stamped yet.
	told map[types.UID]bool
}

func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(watchEvery)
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
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	jobs, err := w.jobs(ctx)
	if err != nil {
		w.Logger.Warn("backup jobs: list", "err", err)
		return
	}
	now := time.Now()
	if w.now != nil {
		now = w.now()
	}
	w.closeRecovered(ctx, jobs)
	for _, j := range jobs {
		r, ok := Of(j)
		if !ok || j.Annotations[notifiedAnnotation] != "" {
			continue
		}
		at, phase := time.Time{}, ended(j)
		for _, c := range j.Status.Conditions {
			if c.Type == phase {
				at = c.LastTransitionTime.Time
			}
		}
		if phase == "" || now.Sub(at) > staleAfter || (phase == batchv1.JobComplete && r.Kind != "restore") {
			continue
		}
		if err := w.announce(ctx, j, r, phase); err != nil {
			w.Logger.Warn("backup jobs: announce", "job", j.Namespace+"/"+j.Name, "err", err)
		}
	}
}

// closeRecovered ends the open failure of a backup or drill that has since
// worked, a scheduled one included. The good run itself is no news, so it
// shows in the feed only.
func (w *Watcher) closeRecovered(ctx context.Context, jobs []*batchv1.Job) {
	settled := map[types.UID]bool{}
	for _, j := range jobs {
		if ended(j) != batchv1.JobComplete {
			continue
		}
		if settled[j.UID] = w.settled[j.UID]; settled[j.UID] || w.Notify == nil || j.Status.CompletionTime == nil {
			continue
		}
		asked := j.DeepCopy()
		metav1.SetMetaDataAnnotation(&asked.ObjectMeta, manualAnn, "manual")
		if asked.Labels[volbackup.LabelKind] != "" {
			asked.Labels[volbackup.LabelKind] = "manual"
		}
		r, ok := Of(asked)
		if !ok || r.Kind == "restore" {
			settled[j.UID] = true
			continue
		}
		err := w.Notify.EmitIfOpen(ctx, notify.EventBackupFailed, func(o db.NotificationEvent) bool {
			return o.Project == r.Project && o.CreatedAt.Before(j.Status.CompletionTime.Time) &&
				o.Extra["kind"] == r.Kind && o.Extra["addon"] == r.Addon && o.Extra["environment"] == r.Env && o.Extra["volume"] == r.Volume
		}, event(j, r, batchv1.JobComplete, ""))
		if err != nil {
			w.Logger.Warn("backup jobs: list open failures", "err", err)
		}
		settled[j.UID] = err == nil
	}
	w.settled = settled
}

func (w *Watcher) jobs(ctx context.Context) ([]*batchv1.Job, error) {
	if w.Kube.Cache != nil {
		if cached, ok := w.Kube.Cache.ListJobs("", nil); ok {
			return cached, nil
		}
	}
	list, err := w.Kube.Clientset.BatchV1().Jobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*batchv1.Job, len(list.Items))
	for i := range list.Items {
		out[i] = &list.Items[i]
	}
	return out, nil
}

// announce sends the outcome, then records that on the Job. While either
// write fails the next tick tries what is left of it again.
func (w *Watcher) announce(ctx context.Context, j *batchv1.Job, r Run, phase batchv1.JobConditionType) error {
	// The cached Job may predate an earlier stamp.
	j, err := w.Kube.Clientset.BatchV1().Jobs(j.Namespace).Get(ctx, j.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && j.Annotations[notifiedAnnotation] != "" {
		return nil
	}
	if err != nil {
		return err
	}
	ann := map[string]string{notifiedAnnotation: string(phase)}
	reason := ""
	if phase == batchv1.JobFailed {
		reason = Reason(ctx, w.Kube, j)
		ann[ReasonAnnotation] = reason
	}
	if !w.told[j.UID] {
		ev := event(j, r, phase, reason)
		w.Logger.Info("backup job ended", "job", j.Namespace+"/"+j.Name, "kind", r.Kind, "phase", phase)
		if w.emit != nil {
			err = w.emit(ev)
		} else if w.Notify != nil {
			err = w.Notify.EmitDurable(ev)
		}
		if err != nil {
			return err
		}
		if w.told == nil {
			w.told = map[types.UID]bool{}
		}
		w.told[j.UID] = true
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if err != nil {
		return err
	}
	_, err = w.Kube.Clientset.BatchV1().Jobs(j.Namespace).Patch(ctx, j.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	delete(w.told, j.UID)
	return nil
}

func (r Run) target() (name, link, hint string) {
	p := url.PathEscape(r.Project)
	if r.Volume != "" {
		return "volume " + r.Volume + " of " + r.Env, "/projects/" + p, ""
	}
	short := addons.ShortName(r.Project, r.Addon)
	return short, "/projects/" + p + "?addon=" + url.QueryEscape(addons.CRName(r.Project, r.Addon)) + "&tab=backups",
		" See why: kuso addon-backup status " + r.Project + " " + short
}

// event reuses the backup event types, which everyone who wants to hear about
// this already gets.
func event(j *batchv1.Job, r Run, phase batchv1.JobConditionType, reason string) notify.Event {
	name, link, hint := r.target()
	what := map[string]string{"restore": "Restore", "backup": "Backup", "drill": "Restore test"}[r.Kind]
	ev := notify.Event{
		Type: notify.EventBackupOK, Severity: "info", Timestamp: time.Now().UTC(), Project: r.Project, URL: link,
		Title: "✓ " + what + " finished · " + notify.Scope(r.Project, name, ""),
		Body:  fmt.Sprintf("%s of %s finished (job %s).", what, name, j.Name),
		Extra: map[string]string{"job": j.Name, "kind": r.Kind, "addon": r.Addon, "environment": r.Env, "volume": r.Volume},
	}
	if phase == batchv1.JobFailed {
		ev.Type, ev.Severity = notify.EventBackupFailed, "error"
		ev.Title = "✗ " + what + " failed · " + notify.Scope(r.Project, name, "")
		ev.Body = fmt.Sprintf("%s of %s failed (job %s).", what, name, j.Name)
		if why := Public(reason); why != "" {
			ev.Body += " " + why
		}
		if hint != "" {
			ev.Body += hint + " " + j.Name
		}
	}
	ev.Description = ev.Body
	return ev
}
