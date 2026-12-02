// Subscription mutation API for KusoService.spec.sharedEnvKeys.
// Used by the dashboard's per-key chip toggle and the `kuso env
// share|unshare` CLI. Patches the service spec then runs the
// existing env-propagation chokepoint so envs roll out cleanly.
//
// Returns the updated service so callers can re-baseline; this mirrors
// the SetEnv / PatchService shape.

package projects

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"slices"
)

// ListSubscribableSharedKeys returns the union of keys available
// across the project-shared + instance-shared secrets, alongside
// the per-secret breakdown. The dashboard renders one section per
// secret (matching the chip layout) so we keep them separated rather
// than flatten upfront.
//
// Post-v0.16.11 there is no legacy mode: every service has an
// explicit (possibly empty) subscription list. The startup migration
// seeds existing services from their currently-mounted keys.
type SubscribableSharedKeys struct {
	// Subscribed is the service's current subscription list (copied
	// from spec.sharedEnvKeys). Always non-nil after migration.
	Subscribed []string `json:"subscribed"`
	// Sources groups available keys by the secret they live in.
	// Order matches kube.SharedSecretNames(): project first,
	// instance second.
	Sources []SubscribableKeyGroup `json:"sources"`
	// Values holds the plaintext of each subscribed key, set only on a
	// reveal read by a caller allowed to read secrets.
	Values map[string]string `json:"values,omitempty"`
}

type SubscribableKeyGroup struct {
	Secret string   `json:"secret"`
	Keys   []string `json:"keys"`
}

// ListSubscribableSharedKeys reads both shared secrets, returns
// per-secret key lists + the service's current subscription. Caller
// is the dashboard Variables tab; it renders one chip per (secret,
// key) and toggles via Subscribe/Unsubscribe.
func (s *Service) ListSubscribableSharedKeys(ctx context.Context, project, service string) (*SubscribableSharedKeys, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	out := &SubscribableSharedKeys{Subscribed: svc.Spec.SharedEnvKeys}
	var all []string
	for _, name := range kube.SharedSecretNames(project) {
		keys, err := s.listSecretKeys(ctx, ns, name)
		if err != nil {
			return nil, fmt.Errorf("list keys for secret %s: %w", name, err)
		}
		keys = slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return hiddenSharedKey(name, k) })
		out.Sources = append(out.Sources, SubscribableKeyGroup{
			Secret: name,
			Keys:   keys,
		})
		all = append(all, keys...)
	}
	if out.Subscribed == nil {
		// Unset = every shared key is mounted, so report them all. Not
		// only pre-migration data: a service created since the last
		// server restart is unset too. Reporting [] made `env unshare K`
		// drop every key and `env share K` narrow a mount-all service.
		sort.Strings(all)
		out.Subscribed = dedupeSorted(all)
	}
	return out, nil
}

// SharedEnvValues resolves keys against the shared secrets with the same
// precedence the pod sees: project-shared wins over instance-shared. Keys in
// neither are omitted.
func (s *Service) SharedEnvValues(ctx context.Context, project string, keys []string) (map[string]string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	names := kube.SharedSecretNames(project)
	data := make([]map[string]string, len(names))
	for i, name := range names {
		data[i] = s.readSecretData(ctx, ns, project, name)
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		for i, d := range data {
			if hiddenSharedKey(names[i], k) {
				continue
			}
			if v, ok := d[k]; ok {
				out[k] = v
				break
			}
		}
	}
	return out, nil
}

// listSecretKeys returns the keys of a secret, sorted. Treats
// not-found as an empty list — neither shared secret is guaranteed
// to exist on a fresh project.
func (s *Service) listSecretKeys(ctx context.Context, ns, name string) ([]string, error) {
	// Serve key NAMES from the informer cache when it's warm. This runs
	// once per service while rendering the projects dashboard, so at
	// 100 projects × 10 services it was ~1,000 live Secret GETs per
	// page load. The cache holds no Secret VALUES at all (an informer
	// Transform strips them before indexing), which is exactly the
	// shape this caller needs.
	//
	// A miss on a synced cache is "no such Secret": most services never
	// get a <svc>-secrets, and falling through to a live 404 GET per
	// service throttled the dashboard summary on the client-go limiter.
	// Only an unsynced cache (boot) goes live.
	if s.Kube != nil && s.Kube.Cache != nil {
		if keys, ok := s.Kube.Cache.SecretKeysOnly(ns, name); ok {
			return keys, nil
		}
		if s.Kube.Cache.SecretsSynced() {
			return []string{}, nil
		}
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []string{}, nil
		}
		return nil, err
	}
	keys := make([]string, 0, len(sec.Data))
	for k := range sec.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// SetSharedEnvKeys replaces the subscription list outright. Pass []
// (or nil — coerced to [] internally) to subscribe to nothing. A non-nil
// expected is a precondition with the same meaning as in
// SetSubscribedAddons (unset counts as every shared key).
func (s *Service) SetSharedEnvKeys(ctx context.Context, project, service string, keys, expected []string) (*kube.KusoService, error) {
	if keys == nil {
		keys = []string{}
	}
	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()

	// Validate + normalize: trim, drop empty, dedupe, lowercase-allowed
	// (POSIX env names) but we don't restrict here — env vars can be
	// any non-empty string by convention. The secret-lookup path will
	// silently drop keys that don't exist in either shared secret, so
	// a typo'd key doesn't crashloop the pod; it just doesn't mount.
	seen := make(map[string]bool, len(keys))
	clean := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		clean = append(clean, k)
	}
	sort.Strings(clean)

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	var allKeys []string
	if expected != nil {
		list, err := s.ListSubscribableSharedKeys(ctx, project, service)
		if err != nil {
			return nil, err
		}
		for _, g := range list.Sources {
			allKeys = append(allKeys, g.Keys...)
		}
	}
	// RMW under optimistic concurrency (WithRetry) — the in-process
	// service lock doesn't span replicas, so fetch-mutate-update so a
	// concurrent spec edit on another pod isn't clobbered.
	var before []string
	updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, func(svc *kube.KusoService) error {
		before = svc.Spec.SharedEnvKeys
		if expected != nil {
			current := svc.Spec.SharedEnvKeys
			if current == nil {
				current = allKeys
			}
			if !sameNameSet(current, expected) {
				return fmt.Errorf("%w: shared env keys changed since they were read (now %v) — reload and retry", ErrConflict, current)
			}
		}
		svc.Spec.SharedEnvKeys = clean
		markPropagation(svc, changedFields{EnvVars: true})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update service sharedEnvKeys: %w", err)
	}
	added, removed := stringsDiff(before, clean)
	rev.record(ctx, project, "service", shortServiceName(project, service),
		joinSummary("env share", added, "env unshare", removed),
		revisionSnapshot{Op: revOpSharedEnvKeys, SharedEnvKeys: &clean, Before: listBefore(before, func(l *[]string) *revisionSnapshot {
			return &revisionSnapshot{Op: revOpSharedEnvKeys, SharedEnvKeys: l}
		})})
	// Propagate to envs — sharedEnvKeys flows through the EnvVars
	// branch of propagateChangedToEnvs (which we extended to resolve
	// subscribed keys to valueFrom entries).
	return updated, s.propagateChangedToEnvs(ctx, ns, project, service, updated, changedFields{EnvVars: true})
}

// DropSharedKeyFromServices unsubscribes every service in the project from a
// shared-secret key and re-propagates their envs. Called when the key is
// deleted from the shared Secret.
//
// A subscribed key reaches the pod as a NON-optional secretKeyRef. Deleting the
// key and then rolling the pods — which is what `shared-secret unset` did —
// left that ref on the env CR, so the forced restart failed with
// CreateContainerConfigError and the unset itself took the service down.
// Removing the subscription first means the propagation drops the ref before
// any pod restarts. Returns the number of services that were subscribed.
func (s *Service) DropSharedKeyFromServices(ctx context.Context, project, key string) (int, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return 0, err
	}
	services, err := s.ListServices(ctx, project)
	if err != nil {
		return 0, fmt.Errorf("list services: %w", err)
	}
	touched := 0
	for i := range services {
		svc := &services[i]
		if !slices.Contains(svc.Spec.SharedEnvKeys, key) {
			continue
		}
		short := strings.TrimPrefix(svc.Name, project+"-")
		mu := s.lockService(project, short)
		updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, short, func(live *kube.KusoService) error {
			live.Spec.SharedEnvKeys = slices.DeleteFunc(slices.Clone(live.Spec.SharedEnvKeys), func(k string) bool { return k == key })
			markPropagation(live, changedFields{EnvVars: true})
			return nil
		})
		mu.Unlock()
		if err != nil {
			return touched, fmt.Errorf("unsubscribe %s from %s: %w", short, key, err)
		}
		if err := s.propagateChangedToEnvs(ctx, ns, project, short, updated, changedFields{EnvVars: true}); err != nil {
			return touched, fmt.Errorf("propagate %s: %w", short, err)
		}
		touched++
	}
	return touched, nil
}

// ResyncSharedKeySubscribers re-propagates the envs of every service that
// subscribes to key by name. Called after the key is written to the shared
// Secret: a service that subscribed before the key existed had it dropped
// as unresolvable, so its envs carry no secretKeyRef and no restart would
// deliver the value. Propagation re-resolves the subscription, adds the ref
// and so rolls the pod. Returns the number of services re-propagated.
func (s *Service) ResyncSharedKeySubscribers(ctx context.Context, project, key string) (int, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return 0, err
	}
	services, err := s.ListServices(ctx, project)
	if err != nil {
		return 0, fmt.Errorf("list services: %w", err)
	}
	touched := 0
	var errs []error
	for i := range services {
		svc := &services[i]
		if !slices.Contains(svc.Spec.SharedEnvKeys, key) {
			continue
		}
		short := strings.TrimPrefix(svc.Name, project+"-")
		if err := s.propagateChangedToEnvs(ctx, ns, project, short, svc, changedFields{EnvVars: true}); err != nil {
			errs = append(errs, fmt.Errorf("propagate %s: %w", short, err))
			continue
		}
		touched++
	}
	return touched, errors.Join(errs...)
}

// ResyncServiceSharedKey re-propagates service's envs when it subscribes to
// key. Called after a service- or env-scoped secret write of that key: the
// subscription is an inline secretKeyRef to the shared Secret, which beats
// the scoped Secret's envFrom, so without a re-resolve the override (or
// its removal) never reached the pod (ISO-2). Propagation drops the shared
// ref wherever a mounted scoped Secret holds the key and restores it where
// none does. A service that doesn't subscribe to key is left alone.
func (s *Service) ResyncServiceSharedKey(ctx context.Context, project, service, key string) error {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	short := kube.ServiceShort(project, service)
	svc, err := s.getOwnedService(ctx, ns, project, short)
	if err != nil {
		return err
	}
	if !slices.Contains(svc.Spec.SharedEnvKeys, key) {
		return nil
	}
	return s.propagateChangedToEnvs(ctx, ns, project, short, svc, changedFields{EnvVars: true})
}

// NamedEnvInheritanceWarnings lists what a just-created named env of
// service reads with production's value (ISO-3): every key of the service's
// managed secret (mounted as-is) and every project shared key it inherits.
// Best-effort: it only feeds the create response.
func (s *Service) NamedEnvInheritanceWarnings(ctx context.Context, project, service, env string) []string {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil
	}
	short := kube.ServiceShort(project, service)
	svc, err := s.getOwnedService(ctx, ns, project, short)
	if err != nil {
		return nil
	}
	var out []string
	if keys, err := s.listSecretKeys(ctx, ns, kube.ServiceSecretName(project, short)); err == nil && len(keys) > 0 {
		keys = slices.Sorted(slices.Values(keys))
		out = append(out, fmt.Sprintf("%s: %d secret(s) shared with production, same value (%s); give %s its own with `kuso secret set %s %s KEY VALUE --env %s`",
			env, len(keys), strings.Join(keys, ", "), env, project, short, env))
	}
	if keys := s.inheritedSharedKeys(ctx, ns, project, svc.Spec.SharedEnvKeys); len(keys) > 0 {
		out = append(out, fmt.Sprintf("%s: %d project shared secret(s) inherited with production's value (%s); override with `kuso secret set %s %s KEY VALUE --env %s --force`",
			env, len(keys), strings.Join(keys, ", "), project, short, env))
	}
	return append(out, s.missingSiblingWarnings(ctx, ns, project, svc, env)...)
}

// missingSiblingWarnings names the ${{ svc.URL }} refs of svc that point
// nowhere in env: a ref follows the env it is read in, and a sibling
// service without that env has no address there.
func (s *Service) missingSiblingWarnings(ctx context.Context, ns, project string, svc *kube.KusoService, env string) []string {
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil
	}
	// Keyed by (service, env label): a sibling's staging env is the one
	// labelled staging, whatever its CR is named. Unlabelled legacy CRs
	// can only be matched by name.
	exists := make(map[[2]string]bool, len(envs))
	unlabelled := map[string]bool{}
	for i := range envs {
		if g := envs[i].Labels[labelEnv]; g != "" && envs[i].Spec.Service != "" {
			exists[[2]string{envs[i].Spec.Service, g}] = true
		} else {
			unlabelled[envs[i].Name] = true
		}
	}
	has := func(sibling, scope string) bool {
		return exists[[2]string{sibling, scope}] || unlabelled[sibling+"-"+scope]
	}
	var out []string
	suffix := "-production." + ns + ".svc.cluster.local"
	for _, e := range svc.Spec.EnvVars {
		host := strings.TrimPrefix(e.Value, "http://")
		sibling, ok := strings.CutSuffix(strings.SplitN(host, "/", 2)[0], suffix)
		if !ok || sibling == svc.Name || !has(sibling, "production") || has(sibling, env) {
			continue
		}
		short := kube.ServiceShort(project, sibling)
		out = append(out, fmt.Sprintf("%s: %s points at %s, which has no %s environment, so the address does not exist; create it with `kuso environment add %s %s %s --branch <branch>`, or set the variable for this environment with `kuso env set %s %s %s=<url> --env %s`",
			env, e.Name, short, env, project, short, env, project, kube.ServiceShort(project, svc.Name), e.Name, env))
	}
	return out
}

// inheritedSharedKeys names the project/instance shared-secret keys an env
// built from a service with this subscription reads, sorted: the resolvable
// subscribed keys, or every shared key for a legacy nil subscription (which
// mounts the shared Secrets whole). Best-effort: a read error yields nil,
// since this only feeds a warning.
func (s *Service) inheritedSharedKeys(ctx context.Context, ns, project string, keys []string) []string {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	var out []string
	if keys == nil {
		all, err := s.collectAvailableSharedKeys(ctx, ns, project)
		if err != nil {
			return nil
		}
		out = all
	} else {
		resolved, _, err := s.expandSharedEnvKeysToEnvVars(ctx, ns, project, keys)
		if err != nil {
			return nil
		}
		for _, e := range resolved {
			out = append(out, e.Name)
		}
	}
	sort.Strings(out)
	return dedupeSorted(out)
}

// dedupeSorted drops adjacent duplicates from a sorted slice; never nil.
func dedupeSorted(in []string) []string {
	out := make([]string, 0, len(in))
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}
