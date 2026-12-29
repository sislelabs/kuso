// Package secretguard keeps a service's managed variables Secrets
// (<project>-<service>-secrets and the per-env scope ones) from being lost
// silently. Pods mount them optionally, so one deleted outside kuso made
// every pod started afterwards run without those variables while nothing
// said so. The guard keeps a copy of what each holds (in the service's
// config-history Secret), puts a deleted one back from it, and says so.
//
// kuso's own deletes go through kube.DeleteManagedSecret, which drops the
// copy first; a Secret no env mounts any more loses its copy too.
package secretguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Notifier is what the guard uses of *notify.Dispatcher.
type Notifier interface {
	Emit(notify.Event)
	EmitDurable(notify.Event) error
	OpenEvents(ctx context.Context, types ...notify.EventType) ([]db.NotificationEvent, error)
	CloseRows(e notify.Event, rows []db.NotificationEvent) error
}

// Guard is a leader-only loop.
type Guard struct {
	Kube *kube.Client
	// Namespace is kuso's home namespace; project namespaces are found
	// from the KusoProjects there.
	Namespace string
	Notify    Notifier
	Logger    *slog.Logger
	// Settle is how long after a Secret event the services mounting it are
	// swept.
	Settle time.Duration
	// Interval is the full sweep period.
	Interval time.Duration
	// MissingFromCopy names the variables the copy of a Secret is known to
	// be behind on (from the variable history); nil checks nothing.
	MissingFromCopy func(ctx context.Context, ns, project, service, secret string, data map[string][]byte) ([]string, error)

	mu sync.Mutex
	// pending is namespace → changed Secret names.
	pending map[string]map[string]bool
	kick    chan struct{}
	// open is Secret name → its problem still needs attention. A Secret's
	// name carries its project, so it is unique across namespaces.
	open map[string]bool
	// openRead: open holds what earlier leaders reported too.
	openRead bool
}

func (g *Guard) logger() *slog.Logger {
	if g.Logger != nil {
		return g.Logger
	}
	return slog.Default()
}

// Run sweeps every project namespace now and every Interval, and the
// services mounting a managed Secret Settle after it changed. Returns when
// ctx ends.
func (g *Guard) Run(ctx context.Context) {
	if g.Interval <= 0 {
		g.Interval = 5 * time.Minute
	}
	if g.Settle <= 0 {
		g.Settle = 10 * time.Second
	}
	g.mu.Lock()
	g.pending, g.kick = map[string]map[string]bool{}, make(chan struct{}, 1)
	g.mu.Unlock()
	stop, err := g.Kube.Cache.OnSecretChange(g.noteSecret)
	if err != nil {
		g.logger().Warn("secretguard: no Secret events, sweeping on the interval only", "err", err)
	}
	defer stop()
	g.SweepAll(ctx)
	full := time.NewTicker(g.Interval)
	defer full.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-full.C:
			g.SweepAll(ctx)
		case <-g.kick:
			select {
			case <-ctx.Done():
				return
			case <-time.After(g.Settle):
			}
			g.mu.Lock()
			pending := g.pending
			g.pending = map[string]map[string]bool{}
			g.mu.Unlock()
			for _, ns := range slices.Sorted(maps.Keys(pending)) {
				if err := g.SweepChanged(ctx, ns, pending[ns]); err != nil {
					g.logger().Warn("secretguard: sweep", "namespace", ns, "err", err)
				}
			}
		}
	}
}

func (g *Guard) noteSecret(ns, name string) {
	if !strings.HasSuffix(name, "-secrets") {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending == nil {
		return
	}
	if g.pending[ns] == nil {
		g.pending[ns] = map[string]bool{}
	}
	g.pending[ns][name] = true
	select {
	case g.kick <- struct{}{}:
	default:
	}
}

// SweepAll sweeps the home namespace and every project's own namespace.
func (g *Guard) SweepAll(ctx context.Context) {
	nss := []string{g.Namespace}
	if projects, err := g.Kube.ListKusoProjects(ctx, g.Namespace); err == nil {
		for i := range projects {
			if ns := projects[i].Spec.Namespace; ns != "" && ns != g.Namespace {
				nss = append(nss, ns)
			}
		}
	} else {
		g.logger().Warn("secretguard: list projects", "err", err)
	}
	for _, ns := range nss {
		if err := g.SweepNamespace(ctx, ns); err != nil {
			g.logger().Warn("secretguard: sweep", "namespace", ns, "err", err)
		}
	}
}

type serviceKey struct{ project, service string }

// SweepNamespace records what each mounted managed Secret holds, restores
// one that is gone, and forgets copies of Secrets no env mounts. It reads
// the envs and services live: it is the backstop for what the informer
// missed.
func (g *Guard) SweepNamespace(ctx context.Context, ns string) error {
	envs, err := g.Kube.ListKusoEnvironmentsLive(ctx, ns, nil)
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	return g.sweep(ctx, ns, mountedSecrets(envs), false)
}

// SweepChanged sweeps only the services whose envs mount one of names, read
// from the informer cache. A Secret change must not cost a walk of every
// service in the namespace.
func (g *Guard) SweepChanged(ctx context.Context, ns string, names map[string]bool) error {
	mounted := map[serviceKey]map[string]bool{}
	err := g.Kube.EachCR(ctx, kube.GVREnvironments, ns, func(u *unstructured.Unstructured) {
		// Most envs mount none of names: look before copying anything out.
		spec, _ := kube.UnfilteredEnv(u).Object["spec"].(map[string]any)
		from, _ := spec["envFromSecrets"].([]any)
		var hit []string
		for _, v := range from {
			if n, ok := v.(string); ok && names[n] {
				hit = append(hit, n)
			}
		}
		if len(hit) > 0 {
			addMounts(mounted, u, hit)
		}
	})
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	return g.sweep(ctx, ns, mounted, true)
}

func mountedSecrets(envs []kube.KusoEnvironment) map[serviceKey]map[string]bool {
	mounted := map[serviceKey]map[string]bool{}
	for i := range envs {
		addMounts(mounted, &envs[i], envs[i].Spec.EnvFromSecrets)
	}
	return mounted
}

func addMounts(mounted map[serviceKey]map[string]bool, env metav1.Object, from []string) {
	lbls := env.GetLabels()
	project, short := lbls[kube.LabelProject], lbls[kube.LabelService]
	if project == "" || short == "" || env.GetDeletionTimestamp() != nil {
		return
	}
	managed := []string{kube.ServiceSecretName(project, short), kube.EnvScopeSecretName(project, short, lbls[kube.LabelEnv])}
	if raw, listed := env.GetAnnotations()[kube.AnnManagedSecrets]; listed {
		managed = kube.ListedManagedSecrets(raw)
	}
	key := serviceKey{project, short}
	if mounted[key] == nil {
		mounted[key] = map[string]bool{}
	}
	for _, n := range from {
		if slices.Contains(managed, n) {
			mounted[key][n] = true
		}
	}
}

func (g *Guard) sweep(ctx context.Context, ns string, mounted map[serviceKey]map[string]bool, targeted bool) error {
	keys := make([]serviceKey, 0, len(mounted))
	for k := range mounted {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].project+"/"+keys[i].service < keys[j].project+"/"+keys[j].service
	})
	var errs []error
	for _, k := range keys {
		errs = append(errs, g.sweepService(ctx, ns, k, mounted[k], targeted))
	}
	return errors.Join(errs...)
}

func (g *Guard) getService(ctx context.Context, ns, name string, cached bool) (*kube.KusoService, error) {
	if cached {
		if u, found, ok := g.Kube.Cache.GetCR(kube.GVRServices, ns, name); ok {
			if !found {
				return nil, apierrors.NewNotFound(kube.GVRServices.GroupResource(), name)
			}
			var svc kube.KusoService
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &svc); err != nil {
				return nil, fmt.Errorf("decode cached service %s: %w", name, err)
			}
			return &svc, nil
		}
	}
	return g.Kube.GetKusoService(ctx, ns, name)
}

// getSecret is GetOwnedSecret, answered NotFound without a call when the
// synced informer has no such Secret.
func (g *Guard) getSecret(ctx context.Context, ns, project, name string) (*corev1.Secret, error) {
	if exists, ok := g.Kube.Cache.SecretExists(ns, name); ok && !exists {
		return nil, apierrors.NewNotFound(corev1.Resource("secrets"), name)
	}
	return g.Kube.GetOwnedSecret(ctx, ns, project, name)
}

func (g *Guard) sweepService(ctx context.Context, ns string, k serviceKey, mounted map[string]bool, targeted bool) error {
	svc, err := g.getService(ctx, ns, k.project+"-"+k.service, targeted)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read service %s/%s: %w", k.project, k.service, err)
	}
	if svc.DeletionTimestamp != nil || !kube.ServiceOwnedBy(svc, k.project) {
		return nil
	}
	hist := kube.EmptyConfigHistory()
	if exists, ok := g.Kube.Cache.SecretExists(ns, kube.ConfigHistorySecretName(k.project, k.service)); !ok || exists {
		if hist, err = g.Kube.LoadConfigHistory(ctx, ns, k.project, k.service); err != nil {
			return err
		}
	}
	var errs []error
	// A targeted sweep sees only the changed Secrets of a service, not all
	// it mounts: forgetting is the full sweep's.
	for _, name := range hist.LiveSecretNames() {
		if !targeted && !mounted[name] {
			errs = append(errs, g.Kube.KeepLiveSecret(ctx, ns, k.project, k.service, name, nil))
		}
	}
	names := make([]string, 0, len(mounted))
	for n := range mounted {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		sec, err := g.getSecret(ctx, ns, k.project, name)
		switch {
		case err == nil:
			g.closeOver(ctx, ns, k, name, sec.Data)
			errs = append(errs, g.Kube.KeepLiveSecret(ctx, ns, k.project, k.service, name, sec))
		case apierrors.IsNotFound(err):
			if data, ok := hist.LiveSecret(name); ok {
				errs = append(errs, g.restore(ctx, ns, k, name, data, hist.LiveSecretAnnotations(name)))
			}
		case errors.Is(err, kube.ErrNotOwned):
		default:
			errs = append(errs, fmt.Errorf("read secret %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (g *Guard) restore(ctx context.Context, ns string, k serviceKey, name string, data map[string][]byte, ann map[string]string) error {
	keys := slices.Sorted(maps.Keys(data))
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: ann, Labels: map[string]string{
			kube.LabelProject: k.project,
			kube.LabelService: k.service,
		}},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	_, err := g.Kube.CreateProjectSecret(ctx, ns, sec)
	// A project being deleted removes its Secrets before its CRs.
	if apierrors.IsAlreadyExists(err) || errors.Is(err, kube.ErrProjectDeleting) {
		return nil
	}
	if err != nil {
		if !g.isOpen(ctx, name) {
			sent := g.notifier().EmitDurable(notify.Event{
				Type:     notify.EventPlatformUnhealthy,
				Severity: "error",
				Project:  k.project,
				Service:  k.service,
				Title:    "✗ " + k.project + "/" + k.service + " · variables Secret deleted, not restored",
				Description: fmt.Sprintf("Secret %s was deleted outside kuso and putting it back failed: %v. Pods that start now run without %s.",
					name, err, strings.Join(keys, ", ")),
				Extra: map[string]string{"component": component, "secret": name},
			})
			if sent == nil {
				g.setOpen(name, true)
			}
		}
		return fmt.Errorf("restore secret %s: %w", name, err)
	}
	g.logger().Warn("secretguard: restored a variables Secret deleted outside kuso", "namespace", ns, "secret", name, "keys", len(keys))
	g.closeOver(ctx, ns, k, name, nil)
	var behind []string
	if g.MissingFromCopy != nil {
		var err error
		if behind, err = g.MissingFromCopy(ctx, ns, k.project, k.service, name, data); err != nil {
			g.logger().Warn("secretguard: compare the restored copy with the variable history", "secret", name, "err", err)
		}
	}
	// info, not warn: a warn platform.unhealthy is an attention row that
	// only a platform.recovered closes, and nothing is left to recover.
	// A copy that is behind is different: those values are gone.
	desc := fmt.Sprintf("Secret %s was deleted outside kuso. kuso put back the %d variables it last held (%s). A pod that started in between ran without them: restart the service if one did.",
		name, len(keys), strings.Join(keys, ", "))
	title, severity := "⚠ "+k.project+"/"+k.service+" · variables Secret restored", "info"
	if len(behind) > 0 {
		title, severity = "✗ "+k.project+"/"+k.service+" · variables Secret "+olderCopy, "error"
		desc += fmt.Sprintf(" The copy predates the latest change to %s: set %s again.",
			strings.Join(behind, ", "), map[bool]string{true: "it", false: "them"}[len(behind) == 1])
	}
	g.notifier().Emit(notify.Event{
		Type:        notify.EventPlatformUnhealthy,
		Severity:    severity,
		Project:     k.project,
		Service:     k.service,
		Title:       title,
		Description: desc,
		Extra:       map[string]string{"component": component, "secret": name},
	})
	if len(behind) > 0 {
		g.setOpen(name, true)
	}
	return nil
}

// component marks the guard's events.
const component = "variables"

// olderCopy is in the title of a restore that brought back stale values.
const olderCopy = "restored from an older copy"

// notifier is Notify, or one that drops everything when it isn't set.
func (g *Guard) notifier() Notifier {
	if g.Notify == nil {
		return (*notify.Dispatcher)(nil)
	}
	return g.Notify
}

// isOpen reports whether a problem with the Secret was reported and is still
// open, by this process or by one before it.
func (g *Guard) isOpen(ctx context.Context, name string) bool {
	g.mu.Lock()
	read := g.openRead
	g.mu.Unlock()
	if !read {
		if rows, err := g.openRows(ctx); err != nil {
			g.logger().Warn("secretguard: list open events", "err", err)
		} else {
			for _, r := range rows {
				g.setOpen(r.Extra["secret"], true)
			}
			g.mu.Lock()
			g.openRead = true
			g.mu.Unlock()
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open[name]
}

func (g *Guard) setOpen(name string, open bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.open == nil {
		g.open = map[string]bool{}
	}
	if open {
		g.open[name] = true
	} else {
		delete(g.open, name)
	}
}

func (g *Guard) openRows(ctx context.Context) ([]db.NotificationEvent, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := g.notifier().OpenEvents(ctx, notify.EventPlatformUnhealthy)
	return slices.DeleteFunc(rows, func(r db.NotificationEvent) bool { return r.Extra["component"] != component }), err
}

// closeOver closes what was reported about a Secret that exists again. A
// restore from an older copy is over once data, what it holds now, has the
// variables the copy lacked.
func (g *Guard) closeOver(ctx context.Context, ns string, k serviceKey, name string, data map[string][]byte) {
	if !g.isOpen(ctx, name) {
		return
	}
	rows, err := g.openRows(ctx)
	if err != nil {
		g.logger().Warn("secretguard: list open events", "err", err)
		return
	}
	var over []db.NotificationEvent
	left := false
	for _, r := range rows {
		if r.Extra["secret"] != name {
			continue
		}
		if strings.Contains(r.Title, olderCopy) {
			if data == nil || g.MissingFromCopy == nil {
				left = true
				continue
			}
			behind, err := g.MissingFromCopy(ctx, ns, k.project, k.service, name, data)
			if err != nil || len(behind) > 0 {
				left = true
				continue
			}
		}
		over = append(over, r)
	}
	why := "Secret " + name + " is there and up to date."
	if err := g.notifier().CloseRows(notify.Event{
		Type: notify.EventPlatformRecovered, Project: k.project, Service: k.service,
		Title: "✓ " + k.project + "/" + k.service + " · variables Secret back", Description: why, Body: why,
	}, over); err != nil {
		g.logger().Warn("secretguard: close events", "secret", name, "err", err)
		return
	}
	g.setOpen(name, left)
}
