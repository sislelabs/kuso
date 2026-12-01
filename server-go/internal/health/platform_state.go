package health

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// PlatformSeenSetting lists the platform components that have been seen
// running here. One of them missing is an outage; one never seen was never
// installed.
const PlatformSeenSetting = "health.platform_components_seen"

// PlatformAbsentEnv names components that were removed on purpose, so their
// absence is not reported.
const PlatformAbsentEnv = "KUSO_PLATFORM_ABSENT"

// platformReadTimeout bounds one component's reads.
const platformReadTimeout = 3 * time.Second

// PlatformStatus is one component that is not serving.
type PlatformStatus struct {
	Component string
	Namespace string
	Name      string
	Reason    string
}

// PlatformProblems reads every platform component now and returns the ones
// that don't serve. seen is PlatformSeenSetting's value. A component that
// can't be read is not reported.
func PlatformProblems(ctx context.Context, k *kube.Client, home, seen string) []PlatformStatus {
	all := observeAll(ctx, k, home)
	resolveMissing(ctx, k, all, home, parseSeen(seen))
	var out []PlatformStatus
	for _, o := range all {
		if o.err != nil || o.obs.absent || (o.obs.crash == "" && !o.obs.unready) {
			continue
		}
		out = append(out, PlatformStatus{Component: o.t.Component, Namespace: o.ns, Name: o.t.name(), Reason: o.obs.reason()})
	}
	return out
}

func (t PlatformTarget) name() string {
	if t.Deployment != "" {
		return t.Deployment
	}
	_, v, _ := strings.Cut(t.Selector, "=")
	return v
}

func (o platformObservation) reason() string {
	switch {
	case o.crash != "":
		return o.crash
	case o.missing:
		return "it was running here and no longer exists (if that is deliberate, list it in " + PlatformAbsentEnv + " on kuso-server)"
	case o.scaledToZero:
		return "Deployment scaled to 0 replicas (annotate it " + IntentionallyOffAnnotation + "=true if that is deliberate)"
	}
	return "no ready pod"
}

// observed is one target's reading.
type observed struct {
	t    PlatformTarget
	ns   string
	key  string
	obs  platformObservation
	pods []corev1.Pod
	err  error
}

func observeAll(ctx context.Context, k *kube.Client, home string) []observed {
	out := make([]observed, len(platformTargets))
	var wg sync.WaitGroup
	for i, t := range platformTargets {
		ns := t.Namespace
		if ns == "" {
			ns = home
		}
		out[i] = observed{t: t, ns: ns, key: t.key(home)}
		wg.Add(1)
		go func(o *observed) {
			defer wg.Done()
			tctx, cancel := context.WithTimeout(ctx, platformReadTimeout)
			defer cancel()
			o.obs, o.pods, o.err = observeTarget(tctx, k, o.t, o.ns)
		}(&out[i])
	}
	wg.Wait()
	return out
}

// observeTarget reads one target. missing is not resolved yet (resolveMissing).
func observeTarget(ctx context.Context, k *kube.Client, t PlatformTarget, ns string) (platformObservation, []corev1.Pod, error) {
	selector := t.Selector
	if t.Deployment != "" {
		dep, err := k.Clientset.AppsV1().Deployments(ns).Get(ctx, t.Deployment, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return platformObservation{missing: true, unready: true}, nil, nil
		}
		if err != nil {
			return platformObservation{}, nil, err
		}
		if dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0 {
			if !t.Core || dep.Annotations[IntentionallyOffAnnotation] == "true" {
				return platformObservation{absent: true}, nil, nil
			}
			return platformObservation{unready: true, scaledToZero: true}, nil, nil
		}
		sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
		if err == nil && sel.Empty() {
			err = errors.New("deployment has no selector")
		}
		if err != nil {
			return platformObservation{}, nil, err
		}
		selector = sel.String()
	}
	pods, err := k.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return platformObservation{}, nil, err
	}
	if len(pods.Items) == 0 {
		// A selector-only target with no pods may never have been here; a
		// Deployment that wants replicas but has no pods is down.
		missing := t.Deployment == "" && !cnpgClusterExists(ctx, k, ns, t.CNPGCluster)
		return platformObservation{unready: true, missing: missing}, nil, nil
	}
	var obs platformObservation
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		if r := podBadReason(p); r != "" && obs.crash == "" {
			obs.crash = r
			if term := lastTermination(p); term != "" {
				obs.crash += " (last exit: " + term + ")"
			}
			obs.crash += " · pod " + p.Name
		}
		obs.ready = obs.ready || podReady(p)
	}
	obs.unready = !obs.ready
	return obs, pods.Items, nil
}

// resolveMissing tells an outage from a component that isn't part of this
// install: never seen here, declared absent, provided under another name
// (Traefik in kube-system), or with no node left to run on.
func resolveMissing(ctx context.Context, k *kube.Client, all []observed, home string, seen map[string]bool) {
	elsewhere := map[string]bool{}
	for _, o := range all {
		if o.err == nil && !o.obs.missing {
			elsewhere[o.t.Component] = true
		}
	}
	declared := declaredAbsent()
	for i := range all {
		o := &all[i]
		if o.err != nil || !o.obs.missing {
			continue
		}
		if !seen[o.key] || elsewhere[o.t.Component] || declared[strings.ToLower(o.t.Component)] ||
			(o.t.BuildNodes && !hasBuildNode(ctx, k)) {
			o.obs = platformObservation{absent: true}
		}
	}
}

func declaredAbsent() map[string]bool {
	out := map[string]bool{}
	for _, c := range strings.Split(os.Getenv(PlatformAbsentEnv), ",") {
		out[strings.ToLower(strings.TrimSpace(c))] = true
	}
	return out
}

// hasBuildNode mirrors the node affinity in deploy/buildkitd.yaml.
func hasBuildNode(ctx context.Context, k *kube.Client) bool {
	nodes, ok := k.Cache.ListNodes()
	if !ok {
		list, err := k.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return true
		}
		for i := range list.Items {
			nodes = append(nodes, &list.Items[i])
		}
	}
	return slices.ContainsFunc(nodes, func(n *corev1.Node) bool {
		_, controlPlane := n.Labels["node-role.kubernetes.io/control-plane"]
		daemon := n.Labels["kuso.sislelabs.com/build-daemon"]
		return daemon == "on" || (!controlPlane && daemon != "off")
	})
}

func parseSeen(raw string) map[string]bool {
	var keys []string
	_ = json.Unmarshal([]byte(raw), &keys)
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

// noteSeen remembers the targets that are here now, across restarts.
func (w *Watcher) noteSeen(ctx context.Context, all []observed) map[string]bool {
	w.mu.Lock()
	if w.platformHere == nil {
		w.platformHere = map[string]bool{}
	}
	loaded := w.platformHereLoaded || w.Store == nil
	w.mu.Unlock()
	if !loaded {
		raw, err := w.Store.GetSetting(ctx, PlatformSeenSetting)
		w.mu.Lock()
		if err == nil {
			for k := range parseSeen(raw) {
				w.platformHere[k] = true
			}
			w.platformHereLoaded, loaded = true, true
		}
		w.mu.Unlock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := false
	for _, o := range all {
		if o.err == nil && !o.obs.missing && !w.platformHere[o.key] {
			w.platformHere[o.key], changed = true, true
		}
	}
	if changed && loaded && w.Store != nil {
		keys := make([]string, 0, len(w.platformHere))
		for k := range w.platformHere {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		raw, _ := json.Marshal(keys)
		if err := w.Store.SetSetting(ctx, PlatformSeenSetting, string(raw), "system"); err != nil {
			w.Logger.Warn("health: remember platform components", "err", err)
			w.platformHereLoaded = false // read, merge and write again next tick
		}
	}
	out := make(map[string]bool, len(w.platformHere))
	for k := range w.platformHere {
		out[k] = true
	}
	return out
}
