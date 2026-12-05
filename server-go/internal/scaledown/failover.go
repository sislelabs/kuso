package scaledown

import (
	"context"
	"log/slog"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/serverstate"
)

// Failover keeps awake services reachable while kuso-activator is down. A
// service that can sleep is routed through the activator even while it is
// up (that is what keeps its serve-stale copies and its idle clock), so an
// activator outage would take it down with its pods healthy. While no
// activator replica is ready, the Ingress of every awake one points at its
// own pods (spec.activatorBypass). Passwords, address allowlists and limits
// sit on the Ingress and stay; nothing is put to sleep meanwhile.
//
// Not for stopped envs and ones in maintenance: there the activator is what
// keeps visitors out.
type Failover struct {
	Kube *kube.Client
	// Namespace of kuso-activator.
	Namespace string
	Logger    *slog.Logger
	Now       func() time.Time

	downSince, upSince time.Time
	// restored: no env is bypassed any more.
	restored bool
}

const (
	// FailoverInterval between checks: a cache read, so cheap.
	FailoverInterval = 5 * time.Second
	// failoverAfter the last ready replica went. A rolling update keeps one,
	// so this only rides out a probe blip; every second of it is a second
	// awake sleep-enabled services answer 504 (r5 L1).
	failoverAfter = 10 * time.Second
	// failbackAfter a replica has been ready that long.
	failbackAfter = time.Minute
	// failoverPerTick paces the Ingress changes. Each is a helm upgrade the
	// operator runs 4 at a time, so a bigger batch doesn't route envs
	// sooner, it only queues them there ahead of everyone's deploys.
	failoverPerTick = 25
)

func (f *Failover) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Run blocks until ctx ends. Leader only.
func (f *Failover) Run(ctx context.Context) {
	t := time.NewTicker(FailoverInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.tick(ctx)
		serverstate.LoopHeartbeat(serverstate.LoopActivatorFailover)
	}
}

func (f *Failover) tick(ctx context.Context) {
	now := f.now()
	ready, err := f.activatorReady(ctx)
	if err != nil {
		// An API server that doesn't answer is not an activator outage.
		f.Logger.Warn("activator failover: read the activator", "err", err)
		return
	}
	if ready {
		f.downSince = time.Time{}
		if f.upSince.IsZero() {
			f.upSince = now
		}
	} else {
		f.upSince = time.Time{}
		if f.downSince.IsZero() {
			f.downSince = now
		}
	}
	down := !f.downSince.IsZero() && now.Sub(f.downSince) >= failoverAfter
	up := !f.upSince.IsZero() && now.Sub(f.upSince) >= failbackAfter
	if down {
		f.restored = false
	}
	if !down && (!up || f.restored) {
		return
	}
	// While the activator is down a bypass stays, also over a restart of the
	// app; it ends when the activator is back.
	var todo []types.NamespacedName
	if err := f.Kube.EachCR(ctx, kube.GVREnvironments, "", func(u *unstructured.Unstructured) {
		bypassed, _, _ := unstructured.NestedBool(u.Object, "spec", "activatorBypass")
		sleep, _, _ := unstructured.NestedBool(u.Object, "spec", "sleep", "enabled")
		auto, _, _ := unstructured.NestedBool(u.Object, "spec", "autoSleep")
		if bypassed == up && (up || sleep || auto) {
			todo = append(todo, types.NamespacedName{Namespace: u.GetNamespace(), Name: u.GetName()})
		}
	}); err != nil {
		f.Logger.Warn("activator failover: list environments", "err", err)
		return
	}
	f.restored = up && len(todo) == 0
	changed := 0
	for _, id := range todo {
		if down {
			e, err := f.Kube.GetKusoEnvironment(ctx, id.Namespace, id.Name)
			if err != nil || !f.bypassable(ctx, e) {
				continue
			}
		}
		if changed++; changed > failoverPerTick {
			return
		}
		if _, err := f.Kube.UpdateKusoEnvironmentWithRetry(ctx, id.Namespace, id.Name, func(cur *kube.KusoEnvironment) error {
			cur.Spec.ActivatorBypass = down
			return nil
		}); err != nil {
			f.Logger.Warn("activator failover: route", "env", id.String(), "bypass", down, "err", err)
			continue
		}
		f.Logger.Warn("activator failover: routed", "env", id.String(), "bypass", down)
	}
}

func (f *Failover) activatorReady(ctx context.Context) (bool, error) {
	if dep, ok := f.Kube.Cache.GetDeployment(f.Namespace, activatorDeployment); ok {
		return dep.Status.ReadyReplicas >= 1, nil
	}
	gctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dep, err := f.Kube.Clientset.AppsV1().Deployments(f.Namespace).Get(gctx, activatorDeployment, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return dep.Status.ReadyReplicas >= 1, nil
}

// bypassable: routed through the activator because it can sleep, and awake.
func (f *Failover) bypassable(ctx context.Context, e *kube.KusoEnvironment) bool {
	sleeps := e.Spec.AutoSleep || (e.Spec.Sleep != nil && e.Spec.Sleep.Enabled)
	if !sleeps || e.Spec.Stopped || e.Spec.InMaintenance() || e.Spec.Internal || e.Spec.Runtime == "worker" || e.DeletionTimestamp != nil {
		return false
	}
	dep, ok := f.Kube.Cache.GetDeployment(e.Namespace, e.Name)
	if !ok {
		d, err := f.Kube.Clientset.AppsV1().Deployments(e.Namespace).Get(ctx, e.Name, metav1.GetOptions{})
		if err != nil {
			return false
		}
		dep = d
	}
	return dep.Status.ReadyReplicas > 0 && (dep.Spec.Replicas == nil || *dep.Spec.Replicas > 0)
}
