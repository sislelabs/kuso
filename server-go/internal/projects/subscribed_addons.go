// Per-service addon-conn subscription. See KusoService.spec.SubscribedAddons.
//
// Design mirror of shared_env_keys.go but for addon secrets. Before
// v0.16.23 every project addon's <addon>-conn secret was blanket-
// mounted on every service, leaking DATABASE_URL / REDIS_URL etc.
// into pods that never read them. Now each service explicitly
// subscribes to the addons it wants; the kuso server filters
// envFromSecrets at propagation time.

package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// filterEnvFromForSubscription returns envFromSecrets with addon-conn
// entries pruned down to only those in the subscription list. Non-
// addon-conn entries (project-shared, instance-shared, env-scoped
// secrets, etc.) pass through unchanged. When subscribedAddons is nil
// the input is returned as-is (legacy auto-mount-all).
//
// projectAddons is the full list of <addon>-conn secret names that
// belong to the project; we use it to distinguish "addon conn this
// project owns" from "some other -conn secret" (e.g. a user's
// external Secret named foo-conn). Without that, the filter would
// accidentally strip user-created secrets.
func filterEnvFromForSubscription(envFromSecrets []string, subscribedAddons []string, projectAddons []string, project string) []string {
	if subscribedAddons == nil {
		return envFromSecrets
	}
	allow := subscribedConnSet(subscribedAddons, project)
	// Set of all project-owned conn-secret names. Anything NOT in this set
	// passes through unchanged.
	projectAddonSet := make(map[string]bool, len(projectAddons))
	for _, name := range projectAddons {
		projectAddonSet[name] = true
	}

	out := make([]string, 0, len(envFromSecrets))
	for _, sec := range envFromSecrets {
		// Always keep secrets that don't look like a project addon
		// conn-secret. Covers project-shared, kuso-instance-shared,
		// per-service secrets, env-scoped secrets, and user-added
		// foo-conn secrets that aren't an addon.
		if !projectAddonSet[sec] {
			out = append(out, sec)
			continue
		}
		// Project addon conn-secret — gated by the subscription. Env-scoped
		// clones (gadgets-db-staging-conn) are not in projectAddons, so they
		// took the pass-through above; a name that extends a subscribed one
		// ("storage-archive" for "storage") is a different addon.
		if allow[sec] {
			out = append(out, sec)
		}
	}

	// Add subscribed conns the env isn't mounting yet. Without this the
	// function was remove-only: unsubscribing worked, subscribing was a no-op
	// on envFromSecrets, so a service could sit in spec.subscribedAddons —
	// with a ✓ in `kuso project addon list` — while none of the addon's keys
	// ever reached the pod. The tell was a release hook reading $DIRECT_URL
	// and getting an empty value.
	//
	// Only project-scoped conns are added. Env-scoped clones are NOT: a
	// clone belongs to one env, and adding "<project>-<addon>-<scope>-conn"
	// here would mount one env's private database onto another. Clones are
	// passed through above and re-asserted by
	// addons.refreshEnvSecrets from the addon's env label.
	//
	// An env that has its own clone must not also get the project-level
	// source: envFrom is last-source-wins on duplicate keys, so mounting
	// both can silently resolve the env to production.
	for _, conn := range projectAddons {
		if !allow[conn] || slices.Contains(out, conn) {
			continue
		}
		if hasCloneOf(out, conn, projectAddonSet) {
			continue
		}
		out = append(out, conn)
	}
	return out
}

// subscribedConnSet is the exact allow-set of conn-secret names for a
// subscription. Conn secrets follow "<project>-<addon>-conn"; accept both the
// short ("pg" → "<project>-pg-conn") and FQ ("gadgets-pg" → "gadgets-pg-conn")
// shapes the user might write.
func subscribedConnSet(subscribedAddons []string, project string) map[string]bool {
	allow := make(map[string]bool, 2*len(subscribedAddons))
	for _, name := range subscribedAddons {
		allow[name+"-conn"] = true
		if project != "" {
			allow[project+"-"+name+"-conn"] = true
		}
	}
	return allow
}

// subscribedClones keeps the clone conns whose SOURCE addon the service
// subscribes to. cloneByOrigin (source conn -> clone conn) comes from
// previewdb.EnsureEnvAddonsMapped; the source is never re-derived from the
// clone's name, which is not invertible. nil subscription = legacy mount-all.
func subscribedClones(clones []string, cloneByOrigin map[string]string, subscribedAddons []string, project string) []string {
	if subscribedAddons == nil {
		return clones
	}
	allow := subscribedConnSet(subscribedAddons, project)
	keep := make(map[string]bool, len(cloneByOrigin))
	for origin, clone := range cloneByOrigin {
		if allow[origin] {
			keep[clone] = true
		}
	}
	out := make([]string, 0, len(clones))
	for _, c := range clones {
		if keep[c] {
			out = append(out, c)
		}
	}
	return out
}

// hasCloneOf reports whether mounted already contains an env-scoped clone of
// the project-level conn secret — "<project>-db-staging-conn" for "<project>-db-conn".
// The clone replaces its source, so the source must not be added alongside it.
// A project addon is never a clone, even when its name extends the source's
// ("<project>-db-analytics-conn").
func hasCloneOf(mounted []string, projectConn string, projectAddonSet map[string]bool) bool {
	base := strings.TrimSuffix(projectConn, "-conn")
	if base == projectConn {
		return false
	}
	for _, sec := range mounted {
		if sec == projectConn || projectAddonSet[sec] {
			continue
		}
		// A clone is "<base>-<scope>-conn": same prefix, longer, still a conn.
		if strings.HasPrefix(sec, base+"-") && strings.HasSuffix(sec, "-conn") {
			return true
		}
	}
	return false
}

// seedConnSecrets is the addon conn list a new env starts from. A service
// with no subscription list mounts everything that auto-mounts; one with a
// list is filtered by the caller, so it needs the full set.
func (s *Service) seedConnSecrets(ctx context.Context, project string, subscribed []string) ([]string, error) {
	list := s.AddonConnSecrets
	if subscribed == nil && s.AutoMountConnSecrets != nil {
		list = s.AutoMountConnSecrets
	}
	if list == nil {
		return nil, nil
	}
	secs, err := list(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	return secs, nil
}

// listProjectAddonConnSecrets resolves the full list of addon-conn
// secret names owned by the project, using the wired AddonConnSecrets
// callback. Returns the empty slice when the callback isn't wired
// (test harnesses + early-boot) so the filter degrades to a no-op
// rather than stripping every secret.
func (s *Service) listProjectAddonConnSecrets(ctx context.Context, project string) ([]string, error) {
	if s.AddonConnSecrets == nil {
		return nil, nil
	}
	secs, err := s.AddonConnSecrets(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	out := make([]string, 0, len(secs))
	for _, sec := range secs {
		if strings.HasSuffix(sec, "-conn") {
			out = append(out, sec)
		}
	}
	sort.Strings(out)
	return out, nil
}

// rescopeAddonConnRefsByOrigin rewrites explicit secretKeyRef env-vars that
// point at a project addon conn-secret so they instead point at the env's own
// clone of that addon. cloneByOrigin is source conn -> clone conn, recorded
// while the source addon was in hand (EnvAddons' cloneByOrigin, env-group's
// freshAddonRename, or the clone CR's recorded provenance). Refs to a conn
// absent from the map are left alone.
//
// Without this, a ${{ db.DATABASE_URL }} ref resolved against production lands
// in the service spec as an explicit env[].valueFrom.secretKeyRef{name:
// "<project>-db-conn"}. When that EnvVars list is adopted verbatim by a new
// staging env, the explicit secretKeyRef is copied unchanged — and an explicit
// env entry WINS over envFromSecrets on key collision in Kubernetes. So even
// though envFromSecrets correctly carries "<project>-db-staging-conn", the
// staging pod's DATABASE_URL still resolves to the PRODUCTION database.
func rescopeAddonConnRefsByOrigin(in []kube.KusoEnvVar, cloneByOrigin map[string]string) []kube.KusoEnvVar {
	if len(in) == 0 || len(cloneByOrigin) == 0 {
		return in
	}
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		out[i] = e
		if e.ValueFrom == nil {
			continue
		}
		skr, ok := e.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := skr["name"].(string)
		clone, hit := cloneByOrigin[name]
		if !hit || clone == "" {
			continue
		}
		// Deep-copy the ValueFrom map so we don't mutate the source service
		// spec's slice (shared with the production env's EnvVars).
		newVF := make(map[string]any, len(e.ValueFrom))
		for k, v := range e.ValueFrom {
			newVF[k] = v
		}
		newSKR := make(map[string]any, len(skr))
		for k, v := range skr {
			newSKR[k] = v
		}
		newSKR["name"] = clone
		newVF["secretKeyRef"] = newSKR
		out[i].ValueFrom = newVF
	}
	return out
}

// unclonedAddonRefs returns "VAR -> secret" for every explicit secretKeyRef
// that targets a project addon a new isolated env won't get a clone of:
// external addons (never cloned) and kinds outside the requested set.
// rescopeAddonConnRefsByOrigin can only redirect refs that have a clone.
func (s *Service) unclonedAddonRefs(ctx context.Context, project string, vars []kube.KusoEnvVar, kinds []string) ([]string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	byConn := make(map[string]*kube.KusoAddon, len(list))
	for i := range list {
		if list[i].Labels[labelEnv] != "" {
			continue
		}
		byConn[list[i].Name+"-conn"] = &list[i]
	}
	var out []string
	for _, e := range vars {
		skr, _ := e.ValueFrom["secretKeyRef"].(map[string]any)
		name, _ := skr["name"].(string)
		a, ok := byConn[name]
		if !ok {
			continue
		}
		external := a.Spec.External != nil && a.Spec.External.SecretName != ""
		if external || !slices.Contains(kinds, a.Spec.Kind) {
			out = append(out, e.Name+" -> "+name)
		}
	}
	return out, nil
}

// dropProjectAddonConns removes the project's own addon conn-secrets from a
// list, leaving shared / instance / per-service / foo-conn secrets intact. Used
// when a per-env env swaps the shared project addons for its own per-env clones.
func dropProjectAddonConns(secrets, projectAddonConns []string) []string {
	if len(projectAddonConns) == 0 {
		return secrets
	}
	drop := make(map[string]bool, len(projectAddonConns))
	for _, n := range projectAddonConns {
		drop[n] = true
	}
	out := make([]string, 0, len(secrets))
	for _, sec := range secrets {
		if !drop[sec] {
			out = append(out, sec)
		}
	}
	return out
}

// unlistedSubscription is what a service without a subscription list mounts,
// as short addon names: what its production env already reads, plus addons
// it would get that don't take over variables it has (GuardAutoMounts).
func (s *Service) unlistedSubscription(ctx context.Context, project, service string) ([]string, error) {
	auto, err := s.seedConnSecrets(ctx, project, nil)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, ns, productionEnvName(project, shortServiceName(project, service)))
	if apierrors.IsNotFound(err) {
		return shortConnNames(project, auto), nil
	}
	if err != nil {
		return nil, fmt.Errorf("get production env: %w", err)
	}
	all, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	mounted := env.Spec.EnvFromSecrets
	conns, err := s.listProjectAddonConnSecrets(ctx, project)
	if err != nil {
		return nil, err
	}
	var want []string
	for _, conn := range conns {
		if slices.Contains(mounted, conn) || slices.Contains(auto, conn) {
			want = append(want, conn)
		}
	}
	return shortConnNames(project, addons.GuardAutoMounts(mounted, want, all)), nil
}

// SubscribableAddons is the response shape for the GET endpoint that
// powers the dashboard's "addon mounts" chip toggle. Subscribed is
// the service's current list; Available is the full project addon
// set (so the UI can render outline chips for unsubscribed addons).
type SubscribableAddons struct {
	Subscribed []string `json:"subscribed"`
	Available  []string `json:"available"`
}

func shortConnNames(project string, conns []string) []string {
	out := make([]string, 0, len(conns))
	for _, c := range conns {
		out = append(out, strings.TrimPrefix(strings.TrimSuffix(c, "-conn"), project+"-"))
	}
	sort.Strings(out)
	return out
}

// ListSubscribableAddons returns the (subscribed, available) pair so
// the dashboard can render a chip per addon with the right state.
// Names are short-form ("pg" not "gadgets-pg") for UI consumption.
func (s *Service) ListSubscribableAddons(ctx context.Context, project, service string) (*SubscribableAddons, error) {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	available, err := s.listProjectAddonConnSecrets(ctx, project)
	if err != nil {
		return nil, err
	}
	// Strip "-conn" + project prefix to get short addon names.
	shortAvailable := make([]string, 0, len(available))
	for _, full := range available {
		short := strings.TrimSuffix(full, "-conn")
		short = strings.TrimPrefix(short, project+"-")
		shortAvailable = append(shortAvailable, short)
	}
	sort.Strings(shortAvailable)

	subscribed := svc.Spec.SubscribedAddons
	if subscribed == nil {
		// Unset = mount every addon, so report every addon as subscribed.
		// This is not only pre-migration data: a service created since
		// the last server restart is unset too. Reporting [] made the UI
		// and CLI believe it mounted nothing, and `addon unsubscribe`
		// (current minus one) then dropped every addon.
		if subscribed, err = s.unlistedSubscription(ctx, project, service); err != nil {
			return nil, err
		}
	}
	return &SubscribableAddons{
		Subscribed: subscribed,
		Available:  shortAvailable,
	}, nil
}

// SetSubscribedAddons replaces the subscription list outright and
// re-propagates envFromSecrets to every env of the service. A non-nil
// expected is a precondition: the list the caller read (as GET reports it,
// so unset counts as every addon). If the live list differs, nothing is
// written and ErrConflict is returned. nil skips the check.
func (s *Service) SetSubscribedAddons(ctx context.Context, project, service string, names, expected []string) (*kube.KusoService, error) {
	if names == nil {
		names = []string{}
	}
	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()

	clean := cleanAddonNames(names)

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	var unlisted []string
	if expected != nil {
		list, err := s.ListSubscribableAddons(ctx, project, service)
		if err != nil {
			return nil, err
		}
		unlisted = list.Subscribed
	}
	// RMW via WithRetry: the in-process lockService above serializes
	// writers within one replica, but NOT across replicas. Fetch-mutate-
	// update under optimistic concurrency so a concurrent spec edit on
	// another pod (or a mid-flight operator status patch) can't be
	// clobbered — the mutation re-runs against the fresh object on 409.
	var before []string
	updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, func(svc *kube.KusoService) error {
		before = svc.Spec.SubscribedAddons
		if expected != nil {
			current := svc.Spec.SubscribedAddons
			if current == nil {
				current = unlisted
			}
			if !sameNameSet(current, expected) {
				return fmt.Errorf("%w: subscribed addons changed since they were read (now %v) — reload and retry", ErrConflict, current)
			}
		}
		svc.Spec.SubscribedAddons = clean
		markPropagation(svc, changedFields{EnvVars: true})
		return nil
	})
	if err != nil {
		return nil, err
	}
	added, removed := stringsDiff(before, clean)
	rev.record(ctx, project, "service", shortServiceName(project, service),
		joinSummary("addon subscribe", added, "addon unsubscribe", removed),
		revisionSnapshot{Op: revOpSubscribedAddons, SubscribedAddons: &clean, Before: listBefore(before, func(l *[]string) *revisionSnapshot {
			return &revisionSnapshot{Op: revOpSubscribedAddons, SubscribedAddons: l}
		})})
	return updated, errors.Join(s.copyForOwnEnvs(ctx, ns, project, service, added),
		s.propagateChangedToEnvs(ctx, ns, project, service, updated, changedFields{EnvVars: true}))
}

// cleanAddonNames trims, dedupes and sorts a subscription list, dropping
// empty entries. Never nil: an empty list means "mount no addon".
func cleanAddonNames(addons []string) []string {
	seen := make(map[string]bool, len(addons))
	clean := make([]string, 0, len(addons))
	for _, a := range addons {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		clean = append(clean, a)
	}
	sort.Strings(clean)
	return clean
}

// sameNameSet compares two name lists as sets, ignoring order, duplicates,
// surrounding whitespace and empty entries.
func sameNameSet(a, b []string) bool {
	norm := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, v := range in {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}
