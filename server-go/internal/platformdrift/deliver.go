package platformdrift

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"

	"kuso/server/internal/kube"
	"kuso/server/internal/version"
)

// ReportConfigMap holds the latest Report. The updater Job reads it after
// rolling the server (build/updater/entrypoint.sh).
const ReportConfigMap = "kuso-platform-manifests"

// Report is what ReportConfigMap carries under "report".
type Report struct {
	ServerVersion string    `json:"serverVersion"`
	CheckedAt     time.Time `json:"checkedAt"`
	// Delivery is "waiting" for a running update, "running",
	// "waiting-for-builds" when only that keeps it from finishing, or "idle"
	// when kuso-server has nothing left it can deliver on its own.
	Delivery string `json:"delivery"`
	// Waiting says what waits for builds, one line each.
	Waiting []string `json:"waiting"`
	// Behind lists objects that need a manual apply, Unresolved the ones
	// that wait for `kuso upgrade resolve`; one line each.
	Behind     []string `json:"behind"`
	Unresolved []string `json:"unresolved"`
	Items      []Item   `json:"items"`
}

const (
	deliveryWaiting = "waiting"
	deliveryRunning = "running"
	deliveryIdle    = "idle"
	deliveryBuilds  = "waiting-for-builds"
)

// Deliverer brings the platform objects kuso-server may write up to the
// manifests this release ships. Only one may run at a time.
type Deliverer struct {
	Kube      *kube.Client
	Namespace string
	Logger    *slog.Logger
	// Busy reports that an update is still rolling images.
	Busy func(context.Context) (bool, error)
	// Builds counts the queued and running builds.
	Builds func(context.Context) (int, error)

	// Zero means the default; tests shorten them.
	poll, settle, limit time.Duration
	shipped             []manifest
}

const (
	tickEvery = 15 * time.Second
	// recheckEvery is how soon an edit made between releases is noticed.
	recheckEvery = time.Hour
)

// Run delivers now and whenever an answer comes in, until ctx ends.
func (d *Deliverer) Run(ctx context.Context) {
	var last time.Time
	answered := ""
	for {
		cm, err := d.Kube.Clientset.CoreV1().ConfigMaps(d.Namespace).Get(ctx, requestConfigMap, metav1.GetOptions{})
		now := ""
		if err == nil {
			now = cm.ResourceVersion
		}
		if last.IsZero() || now != answered || time.Since(last) > recheckEvery {
			done, err := d.Pass(ctx)
			if err != nil && ctx.Err() == nil {
				d.Logger.Warn("platform manifests: delivery will be tried again", "err", err)
			}
			if done && err == nil {
				last, answered = time.Now(), now
			} else {
				last = time.Time{}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(tickEvery):
		}
	}
}

func (d *Deliverer) plan(ctx context.Context) ([]*unit, error) {
	if d.shipped != nil {
		return planOf(ctx, d.Kube, d.Namespace, d.shipped)
	}
	return plan(ctx, d.Kube, d.Namespace)
}

// Pass finishes an interrupted delivery and then delivers every pending
// unit. False means it has to run again soon.
func (d *Deliverer) Pass(ctx context.Context) (bool, error) {
	if err := d.recover(ctx); err != nil {
		return false, err
	}
	if disabled() {
		return true, d.report(ctx, deliveryIdle)
	}
	if err := d.applyAnswers(ctx); err != nil {
		return false, err
	}
	tried, postponed := map[string]bool{}, map[string]bool{}
	for {
		units, err := d.plan(ctx)
		if err != nil {
			return false, err
		}
		var next *unit
		for _, u := range units {
			if (u.state == StatePending || u.state == StateWaiting) && !postponed[u.lead().key()] {
				next = u
				break
			}
		}
		if next == nil {
			for _, u := range units {
				if u.state == StateCurrent {
					d.stamp(ctx, u)
				}
			}
			if len(postponed) > 0 {
				return false, d.report(ctx, deliveryBuilds)
			}
			return true, d.report(ctx, deliveryIdle)
		}
		if busy, err := d.busy(ctx); err != nil || busy {
			return false, errors.Join(err, d.report(ctx, deliveryWaiting))
		}
		if key := next.lead().key(); tried[key] {
			// Something in the cluster undoes the patch; don't fight it.
			rec := record{Version: version.Version(), Hash: next.hash(), Started: time.Now().UTC()}
			if err := d.fail(ctx, key, rec, "the update went through but something on this cluster changes it back"); err != nil {
				return false, err
			}
			continue
		} else {
			tried[key] = true
		}
		if wait, err := d.waitForBuilds(ctx, next); err != nil {
			return false, err
		} else if wait {
			postponed[next.lead().key()] = true
			delete(tried, next.lead().key())
			continue
		}
		if err := d.report(ctx, deliveryRunning); err != nil {
			return false, err
		}
		if err := d.deliver(ctx, next); err != nil {
			return false, fmt.Errorf("%s: %w", next.lead().id(), err)
		}
	}
}

// waitForBuilds reports whether u has to wait for the builds that run now,
// and records that. The others go on meanwhile; Run asks again every tick.
func (d *Deliverer) waitForBuilds(ctx context.Context, u *unit) (bool, error) {
	if d.Builds == nil || !u.breaksBuilds() {
		return false, nil
	}
	n, err := d.Builds(ctx)
	if err != nil {
		return false, fmt.Errorf("count running builds: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	records, err := readJournal(ctx, d.Kube, d.Namespace)
	if err != nil {
		return false, err
	}
	key := u.lead().key()
	rec := record{State: recordWaiting, Version: version.Version(), Hash: u.hash(), Started: time.Now().UTC(),
		Reason: fmt.Sprintf("waits for %d running builds, which its restart would fail", n)}
	if n == 1 {
		rec.Reason = "waits for 1 running build, which its restart would fail"
	}
	old := records[key]
	if old.State == recordWaiting && old.Hash == rec.Hash {
		if old.Reason == rec.Reason {
			return true, nil
		}
		rec.Started = old.Started
	} else {
		d.Logger.Info("platform manifests: waiting for builds", "object", u.lead().id(), "builds", n)
	}
	return true, writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, rec, key)
}

func (d *Deliverer) busy(ctx context.Context) (bool, error) {
	if d.Busy == nil {
		return false, nil
	}
	return d.Busy(ctx)
}

// stamp records the shipped manifest as the next merge's base. Metadata
// only: nothing restarts.
func (d *Deliverer) stamp(ctx context.Context, u *unit) {
	for _, o := range u.objs {
		if !o.stamp || o.live == nil {
			continue
		}
		if err := d.patch(ctx, o.kind(), o.obj.GetName(), o.live, o.merged); err != nil {
			d.Logger.Warn("platform manifests: record the delivered manifest", "object", o.id(), "err", err)
		}
	}
}

// deliver updates one unit and puts it back when its Deployment doesn't come
// up. A nil error with a failed record means it was handled.
func (d *Deliverer) deliver(ctx context.Context, u *unit) error {
	log := d.Logger.With("object", u.lead().id())
	if u.deployment() && !u.templateChanges() && u.configChanges() {
		// The process read the old config at start.
		notes := sub(u.workload.merged, "spec", "template", "metadata")
		if notes == nil {
			notes = map[string]any{}
			sub(u.workload.merged, "spec", "template")["metadata"] = notes
		}
		a, _ := notes["annotations"].(map[string]any)
		if a == nil {
			a = map[string]any{}
			notes["annotations"] = a
		}
		a["kubectl.kubernetes.io/restartedAt"] = time.Now().UTC().Format(time.RFC3339)
	}
	rec := record{State: recordApplying, Version: version.Version(), Hash: u.hash(), Started: time.Now().UTC()}
	for _, o := range u.objs {
		if o.live == nil {
			continue
		}
		if err := d.patch(ctx, o.kind(), o.obj.GetName(), o.live, o.merged, metav1.DryRunAll); refused(err) {
			log.Warn("platform manifests: the API server refuses the update; nothing was changed", "err", err)
			return d.fail(ctx, u.lead().key(), rec, "nothing was changed: "+err.Error())
		} else if err != nil {
			return err
		}
		before, err := pack(o.live)
		if err != nil {
			return err
		}
		after, err := pack(o.merged)
		if err != nil {
			return err
		}
		rec.Changes = append(rec.Changes, change{Kind: o.kind(), Name: o.obj.GetName(), Before: before, After: after})
	}
	if err := writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, rec, u.lead().key()); err != nil {
		return err
	}
	for _, o := range u.objs {
		err := error(nil)
		if o.live == nil {
			err = d.create(ctx, o)
		} else {
			err = d.patch(ctx, o.kind(), o.obj.GetName(), o.live, o.merged)
		}
		if err != nil {
			log.Warn("platform manifests: update stopped, putting the old state back", "err", err)
			if uerr := d.undo(ctx, rec); uerr != nil {
				return errors.Join(err, uerr) // recover tries again
			}
			if refused(err) {
				return d.fail(ctx, u.lead().key(), rec, "put back: "+err.Error())
			}
			return errors.Join(err, writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, nil, u.lead().key()))
		}
	}
	log.Info("platform manifests: updated to this release", "fields", strings.Join(shorten(u.lead().fields), ", "))
	if err := d.finish(ctx, u.lead().key(), rec); err != nil {
		return err
	}
	return d.dropAnswers(ctx, u)
}

func (u *unit) configChanges() bool {
	for _, o := range u.objs {
		if o != u.workload && len(o.fields) > 0 {
			return true
		}
	}
	return false
}

// finish waits for the recorded unit's Deployment and either forgets the
// record or puts the old state back.
func (d *Deliverer) finish(ctx context.Context, key string, rec record) error {
	kind, name, _ := strings.Cut(key, ".")
	if kind != "Deployment" {
		return writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, nil, key)
	}
	why, err := d.gate(ctx, name, rec.Started)
	if err != nil {
		return err
	}
	if why == "" {
		return writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, nil, key)
	}
	d.Logger.Warn("platform manifests: the update did not come up, putting the old state back", "object", kind+"/"+name, "why", why)
	if err := d.undo(ctx, rec); err != nil {
		return err
	}
	reason := why + "; the previous state was put back"
	if again, err := d.gate(ctx, name, time.Now()); err != nil {
		return err
	} else if again != "" {
		reason = why + "; the previous state was put back but isn't up either: " + again
	}
	return d.fail(ctx, key, rec, reason)
}

func (d *Deliverer) fail(ctx context.Context, key string, rec record, reason string) error {
	rec.State, rec.Changes = recordFailed, nil
	if r := []rune(reason); len(r) > 600 {
		reason = string(r[:600]) + "…"
	}
	rec.Reason = reason
	return writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, rec, key)
}

// recover finishes a delivery whose leader went away in the middle, which
// updating kuso-server itself always does.
func (d *Deliverer) recover(ctx context.Context) error {
	records, err := readJournal(ctx, d.Kube, d.Namespace)
	if err != nil {
		return err
	}
	for key, rec := range records {
		if rec.State != recordApplying {
			continue
		}
		d.Logger.Info("platform manifests: finishing an interrupted update", "object", strings.Replace(key, ".", "/", 1))
		if err := d.redo(ctx, rec); err != nil {
			return fmt.Errorf("finish %s: %w", key, err)
		}
		if err := d.finish(ctx, key, rec); err != nil {
			return fmt.Errorf("finish %s: %w", key, err)
		}
	}
	return nil
}

// applyAnswers moves answers about failed updates into the journal. Answers
// about conflicts are read by the merge.
func (d *Deliverer) applyAnswers(ctx context.Context) error {
	answers, err := readAnswers(ctx, d.Kube, d.Namespace)
	if err != nil {
		return err
	}
	records, err := readJournal(ctx, d.Kube, d.Namespace)
	if err != nil {
		return err
	}
	for key, a := range answers {
		rec, ok := records[key]
		if !ok || rec.State == recordApplying || rec.State == recordWaiting || rec.Hash != a.Release {
			continue
		}
		var next any
		if a.Answer == KeepMine {
			rec.State, rec.Reason = recordSkipped, ""
			next = rec
		}
		if err := writeEntry(ctx, d.Kube, d.Namespace, journalConfigMap, next, key); err != nil {
			return err
		}
		if err := writeEntry(ctx, d.Kube, d.Namespace, requestConfigMap, nil, key); err != nil {
			return err
		}
	}
	return nil
}

func (d *Deliverer) dropAnswers(ctx context.Context, u *unit) error {
	records, err := readJournal(ctx, d.Kube, d.Namespace)
	if err != nil {
		return err
	}
	if records[u.lead().key()].State == recordFailed {
		return nil // a retry needs them again
	}
	var keys []string
	for _, o := range u.objs {
		keys = append(keys, o.key())
	}
	return writeEntry(ctx, d.Kube, d.Namespace, requestConfigMap, nil, keys...)
}

// undo puts back what a record changed. A field somebody changed since then
// keeps their value.
func (d *Deliverer) undo(ctx context.Context, rec record) error {
	for i := len(rec.Changes) - 1; i >= 0; i-- {
		if err := d.move(ctx, rec.Changes[i], true); err != nil {
			return fmt.Errorf("put back %s/%s: %w", rec.Changes[i].Kind, rec.Changes[i].Name, err)
		}
	}
	return nil
}

// redo writes what a delivery had not written yet when its leader went away
// between two objects. A restart for a changed config is in no manifest, so
// the next plan would not see it missing.
func (d *Deliverer) redo(ctx context.Context, rec record) error {
	for _, c := range rec.Changes {
		if err := d.move(ctx, c, false); err != nil {
			return fmt.Errorf("write %s/%s: %w", c.Kind, c.Name, err)
		}
	}
	return nil
}

// move takes one recorded change back to its state before, or on to the
// one after. A field changed since stays as it is.
func (d *Deliverer) move(ctx context.Context, c change, back bool) error {
	from, err := unpack(c.Before)
	if err != nil {
		return err
	}
	to, err := unpack(c.After)
	if err != nil {
		return err
	}
	if back {
		from, to = to, from
	}
	err = kube.RetryOnConflict(kube.DefaultBackoff, func() error {
		live, err := getObject(ctx, d.Kube, d.Namespace, c.Kind, c.Name)
		if err != nil {
			return err
		}
		g := &merger{trust: baseShipped, undo: true}
		return d.patch(ctx, c.Kind, c.Name, live, mergeObject(g, from, live, to))
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (d *Deliverer) create(ctx context.Context, o *object) error {
	raw, err := json.Marshal(o.merged)
	if err != nil {
		return err
	}
	var cm corev1.ConfigMap
	if err := json.Unmarshal(raw, &cm); err != nil {
		return err
	}
	_, err = d.Kube.Clientset.CoreV1().ConfigMaps(d.Namespace).Create(ctx, &cm, metav1.CreateOptions{FieldManager: serverName})
	return err
}

// patch turns live into want. It is refused if the object changed since live
// was read.
func (d *Deliverer) patch(ctx context.Context, kind, name string, live, want map[string]any, dryRun ...string) error {
	from, err := json.Marshal(live)
	if err != nil {
		return err
	}
	to, err := json.Marshal(want)
	if err != nil {
		return err
	}
	typed := map[string]any{"Deployment": appsv1.Deployment{}, "CronJob": batchv1.CronJob{}, "ConfigMap": corev1.ConfigMap{}}[kind]
	body, err := strategicpatch.CreateTwoWayMergePatch(from, to, typed)
	if err != nil {
		return err
	}
	var p map[string]any
	if err := json.Unmarshal(body, &p); err != nil {
		return err
	}
	if len(p) == 0 {
		return nil
	}
	u := &unstructured.Unstructured{Object: p}
	u.SetResourceVersion((&unstructured.Unstructured{Object: live}).GetResourceVersion())
	if body, err = json.Marshal(p); err != nil {
		return err
	}
	opts := metav1.PatchOptions{FieldManager: serverName, DryRun: dryRun}
	switch kind {
	case "Deployment":
		_, err = d.Kube.Clientset.AppsV1().Deployments(d.Namespace).Patch(ctx, name, types.StrategicMergePatchType, body, opts)
	case "CronJob":
		_, err = d.Kube.Clientset.BatchV1().CronJobs(d.Namespace).Patch(ctx, name, types.StrategicMergePatchType, body, opts)
	case "ConfigMap":
		_, err = d.Kube.Clientset.CoreV1().ConfigMaps(d.Namespace).Patch(ctx, name, types.StrategicMergePatchType, body, opts)
	default:
		err = fmt.Errorf("kind %s is not delivered", kind)
	}
	return err
}

// refused: the same patch will be refused next time too.
func refused(err error) bool {
	return apierrors.IsInvalid(err) || apierrors.IsForbidden(err) || apierrors.IsBadRequest(err) || apierrors.IsRequestEntityTooLargeError(err)
}

func (d *Deliverer) report(ctx context.Context, delivery string) error {
	items, err := Check(ctx, d.Kube, d.Namespace)
	if err != nil {
		return err
	}
	r := Report{ServerVersion: version.Version(), CheckedAt: time.Now().UTC(), Delivery: delivery,
		Behind: []string{}, Unresolved: []string{}, Waiting: []string{}, Items: items}
	for _, it := range items {
		switch it.State {
		case StateOutdated:
			line := fmt.Sprintf("%s/%s (deploy/%s)", it.Kind, it.Name, it.File)
			r.Behind = append(r.Behind, line)
			if delivery == deliveryIdle {
				d.Logger.Warn("platform manifest is older than this release; apply it by hand", "file", "deploy/"+it.File,
					"kind", it.Kind, "name", it.Name, "fields", strings.Join(it.Fields, ", "), "why", it.Detail)
			}
		case StateWaiting:
			r.Waiting = append(r.Waiting, fmt.Sprintf("%s/%s %s", it.Kind, it.Name, it.Detail))
		case StateConflict:
			r.Unresolved = append(r.Unresolved, fmt.Sprintf("%s/%s was changed on this cluster and by the release", it.Kind, it.Name))
		case StateFailed:
			r.Unresolved = append(r.Unresolved, fmt.Sprintf("%s/%s could not be updated (%s)", it.Kind, it.Name, it.Detail))
		}
	}
	return publish(ctx, d.Kube, d.Namespace, r)
}

func publish(ctx context.Context, kc *kube.Client, ns string, r Report) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ReportConfigMap, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"}},
		Data: map[string]string{"report": string(raw)},
	}
	api := kc.Clientset.CoreV1().ConfigMaps(ns)
	if _, err = api.Update(ctx, cm, metav1.UpdateOptions{}); apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, cm, metav1.CreateOptions{})
	}
	return err
}
