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

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Guard is a leader-only loop.
type Guard struct {
	Kube *kube.Client
	// Namespace is kuso's home namespace; project namespaces are found
	// from the KusoProjects there.
	Namespace string
	Emit      func(notify.Event)
	Logger    *slog.Logger
	// Settle is how long after a Secret event its namespace is swept.
	Settle time.Duration
	// Interval is the full sweep period.
	Interval time.Duration

	mu       sync.Mutex
	pending  map[string]bool
	kick     chan struct{}
	reported map[string]bool
}

func (g *Guard) logger() *slog.Logger {
	if g.Logger != nil {
		return g.Logger
	}
	return slog.Default()
}

// Run sweeps every project namespace now and every Interval, and a namespace
// Settle after a managed Secret in it changed. Returns when ctx ends.
func (g *Guard) Run(ctx context.Context) {
	if g.Interval <= 0 {
		g.Interval = 5 * time.Minute
	}
	if g.Settle <= 0 {
		g.Settle = 10 * time.Second
	}
	g.mu.Lock()
	g.pending, g.kick = map[string]bool{}, make(chan struct{}, 1)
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
			nss := make([]string, 0, len(g.pending))
			for ns := range g.pending {
				nss = append(nss, ns)
			}
			g.pending = map[string]bool{}
			g.mu.Unlock()
			sort.Strings(nss)
			for _, ns := range nss {
				if err := g.SweepNamespace(ctx, ns); err != nil {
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
	g.pending[ns] = true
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
// one that is gone, and forgets copies of Secrets no env mounts.
func (g *Guard) SweepNamespace(ctx context.Context, ns string) error {
	envs, err := g.Kube.ListKusoEnvironmentsLive(ctx, ns, nil)
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	mounted := map[serviceKey]map[string]bool{}
	for i := range envs {
		e := &envs[i]
		project, short := e.Labels[kube.LabelProject], e.Labels[kube.LabelService]
		if project == "" || short == "" || e.DeletionTimestamp != nil {
			continue
		}
		key := serviceKey{project, short}
		if mounted[key] == nil {
			mounted[key] = map[string]bool{}
		}
		for _, n := range e.Spec.EnvFromSecrets {
			if n == kube.ServiceSecretName(project, short) || n == kube.EnvScopeSecretName(project, short, e.Labels[kube.LabelEnv]) {
				mounted[key][n] = true
			}
		}
	}
	keys := make([]serviceKey, 0, len(mounted))
	for k := range mounted {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].project+"/"+keys[i].service < keys[j].project+"/"+keys[j].service
	})
	var errs []error
	for _, k := range keys {
		errs = append(errs, g.sweepService(ctx, ns, k, mounted[k]))
	}
	return errors.Join(errs...)
}

func (g *Guard) sweepService(ctx context.Context, ns string, k serviceKey, mounted map[string]bool) error {
	svc, err := g.Kube.GetKusoService(ctx, ns, k.project+"-"+k.service)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read service %s/%s: %w", k.project, k.service, err)
	}
	if svc.DeletionTimestamp != nil || !kube.ServiceOwnedBy(svc, k.project) {
		return nil
	}
	hist, err := g.Kube.LoadConfigHistory(ctx, ns, k.project, k.service)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range hist.LiveSecretNames() {
		if !mounted[name] {
			errs = append(errs, g.Kube.KeepLiveSecret(ctx, ns, k.project, k.service, name, nil))
		}
	}
	names := make([]string, 0, len(mounted))
	for n := range mounted {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		sec, err := g.Kube.GetOwnedSecret(ctx, ns, k.project, name)
		switch {
		case err == nil:
			g.clearReported(ns, name)
			errs = append(errs, g.Kube.KeepLiveSecret(ctx, ns, k.project, k.service, name, sec.Data))
		case apierrors.IsNotFound(err):
			if data, ok := hist.LiveSecret(name); ok {
				errs = append(errs, g.restore(ctx, ns, k, name, data))
			}
		case errors.Is(err, kube.ErrNotOwned):
		default:
			errs = append(errs, fmt.Errorf("read secret %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (g *Guard) restore(ctx context.Context, ns string, k serviceKey, name string, data map[string][]byte) error {
	keys := slices.Sorted(maps.Keys(data))
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{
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
		if g.markReported(ns, name) {
			g.emit(notify.Event{
				Type:     notify.EventPlatformUnhealthy,
				Severity: "error",
				Project:  k.project,
				Service:  k.service,
				Title:    "✗ " + k.project + "/" + k.service + " · variables Secret deleted, not restored",
				Description: fmt.Sprintf("Secret %s was deleted outside kuso and putting it back failed: %v. Pods that start now run without %s.",
					name, err, strings.Join(keys, ", ")),
				Extra: map[string]string{"component": "variables", "secret": name},
			})
		}
		return fmt.Errorf("restore secret %s: %w", name, err)
	}
	g.logger().Warn("secretguard: restored a variables Secret deleted outside kuso", "namespace", ns, "secret", name, "keys", len(keys))
	g.clearReported(ns, name)
	// info, not warn: a warn platform.unhealthy is an attention row that
	// only a platform.recovered closes, and nothing is left to recover.
	g.emit(notify.Event{
		Type:     notify.EventPlatformUnhealthy,
		Severity: "info",
		Project:  k.project,
		Service:  k.service,
		Title:    "⚠ " + k.project + "/" + k.service + " · variables Secret restored",
		Description: fmt.Sprintf("Secret %s was deleted outside kuso. kuso put back the %d variables it last held (%s). A pod that started in between ran without them: restart the service if one did.",
			name, len(keys), strings.Join(keys, ", ")),
		Extra: map[string]string{"component": "variables", "secret": name},
	})
	return nil
}

func (g *Guard) emit(e notify.Event) {
	if g.Emit != nil {
		g.Emit(e)
	}
}

func (g *Guard) markReported(ns, name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reported == nil {
		g.reported = map[string]bool{}
	}
	if g.reported[ns+"/"+name] {
		return false
	}
	g.reported[ns+"/"+name] = true
	return true
}

func (g *Guard) clearReported(ns, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.reported, ns+"/"+name)
}
