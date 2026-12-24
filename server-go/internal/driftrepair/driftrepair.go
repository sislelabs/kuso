// Package driftrepair notices objects the operator deployed that are gone
// and has it put them back. The operator's own resync is every 30 minutes
// (operator/watches.yaml); this is about a minute.
//
// What should exist is read from each CR's deployed helm release, so nothing
// that kuso leaves out or takes away on purpose (an Ingress of an internal
// service, a scaled Deployment) is ever missing here.
package driftrepair

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/metadata"

	"kuso/server/internal/addonop"
	"kuso/server/internal/db"
	"kuso/server/internal/helmrelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/serverstate"
)

const (
	// Interval between passes. An object counts as missing on the second
	// pass in a row, so a helm upgrade replacing it is never interrupted.
	Interval = 30 * time.Second
	// alertAfter the first attempt, what is still missing is reported.
	alertAfter = 3 * time.Minute
	// maxActionsPerPass keeps a namespace wiped by accident from turning
	// into one operator reconcile per CR at once.
	maxActionsPerPass = 10
	// maxDecodesPerPass spreads the first read of every release.
	maxDecodesPerPass = 150
	// newAddonGrace: kuso-server writes these conn Secrets after the CR.
	newAddonGrace = 2 * time.Minute
)

// backoff between attempts on one CR; the last repeats.
var backoff = []time.Duration{2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// kinds watched, as the manifest names them. Volumes are left out: one that
// was deleted would come back empty.
var kinds = map[schema.GroupKind]schema.GroupVersionResource{
	{Group: "apps", Kind: "Deployment"}:                     {Group: "apps", Version: "v1", Resource: "deployments"},
	{Group: "apps", Kind: "StatefulSet"}:                    {Group: "apps", Version: "v1", Resource: "statefulsets"},
	{Kind: "Service"}:                                       {Version: "v1", Resource: "services"},
	{Kind: "ConfigMap"}:                                     {Version: "v1", Resource: "configmaps"},
	{Kind: "Secret"}:                                        secretsGVR,
	{Group: "networking.k8s.io", Kind: "Ingress"}:           {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
	{Group: "networking.k8s.io", Kind: "NetworkPolicy"}:     {Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},
	{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}: {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},
	{Group: "policy", Kind: "PodDisruptionBudget"}:          {Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"},
	{Group: "batch", Kind: "CronJob"}:                       {Group: "batch", Version: "v1", Resource: "cronjobs"},
}

// charts whose releases are read, by the CR each belongs to.
var charts = map[string]schema.GroupVersionResource{
	"kusoproject":     kube.GVRProjects,
	"kusoservice":     kube.GVRServices,
	"kusoenvironment": kube.GVREnvironments,
	"kusoaddon":       kube.GVRAddons,
	"kusocron":        kube.GVRCrons,
}

type ref struct {
	gvr      schema.GroupVersionResource
	kind     string
	ns, name string
}

func (r ref) String() string { return r.kind + " " + r.name }

type release struct {
	version int
	chart   string
	refs    []ref
}

type episode struct {
	version  int
	passes   int
	since    time.Time
	attempts int
	nextAt   time.Time
	missing  []ref
	project  string
	alerted  bool
	severity string // the alert went out with
}

// Disabled reports the KUSO_DRIFT_REPAIR=off switch.
func Disabled() bool { return os.Getenv("KUSO_DRIFT_REPAIR") == "off" }

// Emitter sends a notification.
type Emitter interface{ EmitDurable(notify.Event) error }

// Watcher runs the passes. Leader only.
type Watcher struct {
	Kube *kube.Client
	// List returns every object of a kind, metadata only.
	List func(ctx context.Context, gvr schema.GroupVersionResource, opts metav1.ListOptions) ([]metav1.PartialObjectMetadata, error)
	// Cached returns "namespace/name" of every object of a kind from an
	// informer that has synced, false to List it instead. Optional.
	Cached func(gvr schema.GroupVersionResource) (map[string]bool, bool)
	// RepairAddon puts an addon's lost Secrets back and makes its datastore
	// agree with them.
	RepairAddon func(ctx context.Context, a *kube.KusoAddon) error
	Notify      Emitter
	// OpenAlerts reads the alerts still open in the feed, so one sent
	// before a restart gets its all-clear. Optional.
	OpenAlerts func(ctx context.Context) ([]db.OpenAlert, error)
	Logger     *slog.Logger
	Now        func() time.Time

	releases map[string]*release
	open     map[string]*episode
	seeded   bool
	partial  bool // the last pass did not judge every CR

	mu        sync.Mutex
	repairing map[string]bool
}

// MetadataLister lists through a metadata client, from the apiserver's cache.
func MetadataLister(md metadata.Interface) func(context.Context, schema.GroupVersionResource, metav1.ListOptions) ([]metav1.PartialObjectMetadata, error) {
	return func(ctx context.Context, gvr schema.GroupVersionResource, opts metav1.ListOptions) ([]metav1.PartialObjectMetadata, error) {
		opts.ResourceVersion = "0"
		list, err := md.Resource(gvr).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	}
}

func (w *Watcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Run blocks until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, Interval)
		if err := w.pass(pctx); err != nil && ctx.Err() == nil {
			w.Logger.Warn("drift repair: pass", "err", err)
		}
		cancel()
		serverstate.LoopHeartbeat(serverstate.LoopDriftRepair)
	}
}

func (w *Watcher) pass(ctx context.Context) error {
	if w.releases == nil {
		w.releases, w.open, w.repairing = map[string]*release{}, map[string]*episode{}, map[string]bool{}
	}
	w.seedOpen(ctx)
	w.partial = false
	if err := w.readReleases(ctx); err != nil {
		return err
	}
	have := map[schema.GroupVersionResource]map[string]bool{}
	var listErr error
	for _, gvr := range kinds {
		if w.Cached != nil {
			if set, ok := w.Cached(gvr); ok {
				have[gvr] = set
				continue
			}
		}
		opts := metav1.ListOptions{}
		if gvr == secretsGVR {
			opts.FieldSelector = "type!=helm.sh/release.v1"
		}
		items, err := w.List(ctx, gvr, opts)
		if err != nil {
			// A kind that can't be read is not missing.
			listErr = errors.Join(listErr, fmt.Errorf("list %s: %w", gvr.Resource, err))
			continue
		}
		set := make(map[string]bool, len(items))
		for i := range items {
			set[items[i].Namespace+"/"+items[i].Name] = true
		}
		have[gvr] = set
	}
	missing := map[string][]ref{}
	for key, rel := range w.releases {
		for _, r := range rel.refs {
			if set, ok := have[r.gvr]; ok && !set[r.ns+"/"+r.name] {
				missing[key] = append(missing[key], r)
			}
		}
	}
	w.missingConns(ctx, have[secretsGVR], missing)
	if listErr == nil && !w.partial {
		w.close(missing)
	}
	w.act(ctx, missing)
	return listErr
}

// readReleases keeps the object list of every deployed release. A revision
// never changes, so each is decoded once.
func (w *Watcher) readReleases(ctx context.Context) error {
	items, err := w.List(ctx, secretsGVR, metav1.ListOptions{LabelSelector: "owner=helm,status=deployed"})
	if err != nil {
		return fmt.Errorf("list releases: %w", err)
	}
	newest := map[string]metav1.PartialObjectMetadata{}
	version := func(m metav1.PartialObjectMetadata) int {
		v, _ := strconv.Atoi(m.Labels["version"])
		return v
	}
	for _, m := range items {
		key := m.Namespace + "/" + m.Labels["name"]
		if cur, ok := newest[key]; !ok || version(m) > version(cur) {
			newest[key] = m
		}
	}
	for key := range w.releases {
		if _, ok := newest[key]; !ok {
			delete(w.releases, key)
		}
	}
	decodes := 0
	for key, m := range newest {
		if cur := w.releases[key]; cur != nil && cur.version == version(m) {
			continue
		}
		if decodes++; decodes > maxDecodesPerPass {
			// Judged by an older revision, it might be found missing
			// something the newer one dropped.
			delete(w.releases, key)
			w.partial = true
			continue
		}
		delete(w.releases, key)
		sec, err := w.Kube.Clientset.CoreV1().Secrets(m.Namespace).Get(ctx, m.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read release: %w", err)
		}
		rel, err := helmrelease.Parse(sec)
		if err != nil {
			w.Logger.Warn("drift repair: unreadable release", "err", err)
			w.releases[key] = &release{version: version(m)}
			continue
		}
		w.releases[key] = &release{version: version(m), chart: rel.Chart, refs: refsOf(rel)}
	}
	return nil
}

func refsOf(rel *helmrelease.Release) []ref {
	if _, ok := charts[rel.Chart]; !ok {
		return nil
	}
	var out []ref
	for i := range rel.Objects {
		o := &rel.Objects[i]
		if gvr, ok := kinds[o.GroupVersionKind().GroupKind()]; ok {
			out = append(out, ref{gvr: gvr, kind: o.GetKind(), ns: o.GetNamespace(), name: o.GetName()})
		}
	}
	return out
}

// missingConns adds the conn Secrets kuso-server writes itself, which are in
// no release.
func (w *Watcher) missingConns(ctx context.Context, secrets map[string]bool, missing map[string][]ref) {
	if secrets == nil || w.RepairAddon == nil {
		return
	}
	err := w.Kube.EachCR(ctx, kube.GVRAddons, "", func(u *unstructured.Unstructured) {
		_, ext, _ := unstructured.NestedMap(u.Object, "spec", "external")
		inst, _, _ := unstructured.NestedString(u.Object, "spec", "useInstanceAddon")
		if (!ext && inst == "") || w.now().Sub(u.GetCreationTimestamp().Time) < newAddonGrace {
			return
		}
		conn := u.GetName() + "-conn"
		if !secrets[u.GetNamespace()+"/"+conn] {
			key := u.GetNamespace() + "/" + u.GetName()
			missing[key] = append(missing[key], ref{gvr: secretsGVR, kind: "Secret", ns: u.GetNamespace(), name: conn})
		}
	})
	if err != nil {
		w.partial = true
		w.Logger.Warn("drift repair: list addons", "err", err)
	}
}

// rulePrefix and the CR's key make the alert's rule id, which pairs the
// all-clear with it. db.alertRuleID spells it the same way.
const rulePrefix = "missing-objects:"

// seedOpen picks up the alerts an earlier process sent and never closed.
func (w *Watcher) seedOpen(ctx context.Context) {
	if w.seeded || w.OpenAlerts == nil {
		return
	}
	alerts, err := w.OpenAlerts(ctx)
	if err != nil {
		w.Logger.Warn("drift repair: read open alerts; retrying next pass", "err", err)
		return
	}
	w.seeded = true
	for _, a := range alerts {
		key, ok := strings.CutPrefix(a.RuleID, rulePrefix)
		if ok && w.open[key] == nil {
			w.open[key] = &episode{since: w.now(), attempts: 1, project: a.Project, alerted: true, severity: a.Severity}
		}
	}
}

// close ends the episodes of CRs that are whole again.
func (w *Watcher) close(missing map[string][]ref) {
	for key, ep := range w.open {
		if len(missing[key]) > 0 {
			continue
		}
		if ep.alerted && w.Notify != nil {
			if err := w.Notify.EmitDurable(notify.AlertResolved("Missing objects", "Nothing that "+key+" was deployed with is missing any more.",
				map[string]string{"project": ep.project, "severity": ep.severity, "rule_id": rulePrefix + key})); err != nil {
				w.Logger.Warn("drift repair: notify", "cr", key, "err", err)
				continue // next pass
			}
		}
		delete(w.open, key)
		if ep.attempts > 0 {
			w.Logger.Info("drift repair: put back", "cr", key, "objects", names(ep.missing), "after", w.now().Sub(ep.since).Round(time.Second))
		}
	}
}

func (w *Watcher) act(ctx context.Context, missing map[string][]ref) {
	now := w.now()
	keys := make([]string, 0, len(missing))
	for key := range missing {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	actions := 0
	for _, key := range keys {
		version := 0
		if rel := w.releases[key]; rel != nil {
			version = rel.version
		}
		ep := w.open[key]
		if ep == nil || ep.version != version {
			prev := ep
			ep = &episode{version: version, since: now}
			if prev != nil {
				// Deployed again and still missing: same trouble.
				ep.since, ep.attempts, ep.nextAt = prev.since, prev.attempts, prev.nextAt
				ep.alerted, ep.project, ep.severity = prev.alerted, prev.project, prev.severity
			}
			w.open[key] = ep
		}
		ep.missing = missing[key]
		if ep.passes++; ep.passes < 2 {
			continue
		}
		if !ep.alerted && ep.attempts > 0 && now.Sub(ep.since) >= alertAfter {
			w.alert(key, ep)
		}
		if now.Before(ep.nextAt) || actions >= maxActionsPerPass {
			continue
		}
		acted, err := w.repair(ctx, key, ep)
		if !acted && err == nil {
			continue
		}
		actions++
		ep.nextAt = now.Add(backoff[min(ep.attempts, len(backoff)-1)])
		ep.attempts++
		if err != nil {
			w.Logger.Warn("drift repair: attempt failed", "cr", key, "objects", names(ep.missing), "err", err)
			continue
		}
		w.Logger.Warn("drift repair: objects are missing; asked the operator to put them back", "cr", key, "objects", names(ep.missing), "attempt", ep.attempts)
	}
}

// repair puts lost Secrets back and has the operator reconcile the CR.
// acted is false when there is nothing to do: the CR is gone or going, busy,
// or the objects are there after all.
func (w *Watcher) repair(ctx context.Context, key string, ep *episode) (acted bool, err error) {
	ns, name, _ := strings.Cut(key, "/")
	gvr := kube.GVRAddons // only addons have objects outside their release
	if rel := w.releases[key]; rel != nil && rel.chart != "" {
		gvr = charts[rel.chart]
	}
	cr, err := w.Kube.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if cr.GetDeletionTimestamp() != nil {
		return false, nil
	}
	ep.project, _, _ = unstructured.NestedString(cr.Object, "spec", "project")
	if gvr == kube.GVRProjects {
		ep.project = name
	}
	if gvr == kube.GVRAddons {
		err := addonop.For(w.Kube).Blocked(ctx, ns, name, addonop.Restart)
		if errors.Is(err, addonop.ErrBusy) {
			return false, nil
		}
		if err != nil {
			return true, err
		}
	}
	lostSecret := slices.ContainsFunc(ep.missing, func(r ref) bool { return r.gvr == secretsGVR })
	if lostSecret {
		rel, err := helmrelease.Deployed(ctx, w.Kube.Clientset, ns, name)
		if err == nil {
			_, err = helmrelease.RestoreSecrets(ctx, w.Kube.Clientset, rel)
		}
		if err != nil && !errors.Is(err, helmrelease.ErrNone) {
			return true, err
		}
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, helmrelease.ForceAnnotation, w.now().UTC().Format(time.RFC3339Nano))
	if _, err := w.Kube.Dynamic.Resource(gvr).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return true, fmt.Errorf("reconcile: %w", err)
	}
	if lostSecret && gvr == kube.GVRAddons && w.RepairAddon != nil {
		w.repairAddon(ctx, ns, name)
	}
	return true, nil
}

// repairAddon may wait for the datastore, so a pass doesn't wait for it.
func (w *Watcher) repairAddon(ctx context.Context, ns, name string) {
	key := ns + "/" + name
	w.mu.Lock()
	busy := w.repairing[key]
	w.repairing[key] = true
	w.mu.Unlock()
	if busy {
		return
	}
	ctx = context.WithoutCancel(ctx)
	safego.Go(w.Logger, "drift-repair-addon", func() {
		defer func() {
			w.mu.Lock()
			delete(w.repairing, key)
			w.mu.Unlock()
		}()
		rctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		a, err := w.Kube.GetKusoAddon(rctx, ns, name)
		if err == nil {
			err = w.RepairAddon(rctx, a)
		}
		if err != nil {
			w.Logger.Warn("drift repair: addon credentials", "addon", key, "err", err)
		}
	})
}

func (w *Watcher) alert(key string, ep *episode) {
	if w.Notify == nil {
		ep.alerted = true
		return
	}
	sev := "warn"
	if slices.ContainsFunc(ep.missing, func(r ref) bool {
		return slices.Contains([]string{"Deployment", "StatefulSet", "Secret", "Service", "Ingress"}, r.kind)
	}) {
		sev = "error"
	}
	ep.severity = sev
	if err := w.Notify.EmitDurable(notify.AlertFired("Missing objects",
		fmt.Sprintf("%s was deployed with %s, which no longer exist. kuso asked the operator to put them back %d time(s) without success; is kuso-operator running?", key, strings.Join(names(ep.missing), ", "), ep.attempts),
		sev, map[string]string{"project": ep.project, "rule_id": rulePrefix + key})); err != nil {
		w.Logger.Warn("drift repair: notify", "cr", key, "err", err)
		return // next pass
	}
	ep.alerted = true
}

func names(refs []ref) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.String())
	}
	sort.Strings(out)
	if len(out) > 8 {
		out = append(out[:8], fmt.Sprintf("%d more", len(out)-8))
	}
	return out
}
