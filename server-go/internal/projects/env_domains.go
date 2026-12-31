// Per-env custom-domain operations. The KusoEnvironment.spec.host +
// AdditionalHosts pair is what the chart's Ingress reads, so these
// edits go straight to the env CR — no service-level propagation.
//
// Why per-env instead of service-level:
//   - Production and staging serve different hostnames
//     (gadgets.example vs staging.gadgets.example). The service-level
//     spec.domains used to mirror to every env's additionalHosts on
//     every save, so adding gadgets.example in the production tab would
//     make staging start claiming it too → Ingress conflict.
//   - The Networking section in the dashboard binds to the env CR's
//     host + additionalHosts directly; CLI exposes
//     `kuso env add-domain / remove-domain --env <name>` for parity.

package projects

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// AddEnvDomain appends a custom host to env.Spec.AdditionalHosts.
// Same dedupe + TLS-eligibility checks as the service-level AddDomain.
// envName is the user-facing short env name (production, staging,
// preview-pr-N); we resolve to the FQ CR name internally.
//
// Wildcard hosts ("*.example.com") require tlsSecret — the name of a
// pre-provisioned TLS secret (a DNS-01 wildcard cert; Let's Encrypt
// can't HTTP-01 a wildcard). They land in env.Spec.WildcardDomains,
// never in AdditionalHosts/TLSHosts, so no per-host certs are minted
// for covered subdomains.
func (s *Service) AddEnvDomain(ctx context.Context, project, service, envName, host, tlsSecret string) (*kube.KusoEnvironment, error) {
	return s.PutEnvDomain(ctx, project, service, envName, EnvDomain{Host: host, TLSSecret: tlsSecret})
}

// EnvDomain is one host on an environment. Nil Rules leave the host's
// current rules alone; zero Rules clear them.
type EnvDomain struct {
	Host      string
	TLSSecret string
	Rules     *kube.KusoDomainRules
}

// PutEnvDomain is AddEnvDomain with routing rules.
func (s *Service) PutEnvDomain(ctx context.Context, project, service, envName string, d EnvDomain) (*kube.KusoEnvironment, error) {
	host := strings.ToLower(strings.TrimSpace(d.Host))
	tlsSecret := strings.TrimSpace(d.TLSSecret)
	if host == "" {
		return nil, fmt.Errorf("%w: host required", ErrInvalid)
	}
	wildcard := strings.HasPrefix(host, "*.")
	if wildcard {
		if !validHostname(strings.TrimPrefix(host, "*.")) {
			return nil, fmt.Errorf("%w: %q is not a valid wildcard hostname", ErrInvalid, host)
		}
		if tlsSecret == "" {
			return nil, fmt.Errorf("%w: wildcard host %q needs tlsSecret — the name of a pre-provisioned wildcard cert Secret (Let's Encrypt can't HTTP-01 a wildcard; mint one via a cert-manager DNS-01 Certificate first)", ErrInvalid, host)
		}
		if !validSecretName(tlsSecret) {
			return nil, fmt.Errorf("%w: %q is not a valid Secret name", ErrInvalid, tlsSecret)
		}
	} else {
		if !validHostname(host) {
			return nil, fmt.Errorf("%w: %q is not a valid hostname", ErrInvalid, host)
		}
		if tlsSecret != "" {
			return nil, fmt.Errorf("%w: tlsSecret is only supported for wildcard hosts (*.example.com); non-wildcard hosts get a cert-manager cert automatically", ErrInvalid)
		}
	}
	ctx, rev := s.beginRevision(ctx)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	service, envName = s.envTarget(ctx, project, service, envName)
	envCRName := envCRNameFor(project, service, envName)

	if d.Rules != nil {
		rules, err := normalizeDomainRules(host, *d.Rules)
		if err != nil {
			return nil, err
		}
		if err := s.requireDomainMiddlewares(ctx, rules); err != nil {
			return nil, err
		}
		d.Rules = &rules
	}
	ctx, unlock, err := s.lockHosts(ctx, ns, envCRName, host)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cur, err := s.envOrNil(ctx, ns, envCRName)
	if err != nil {
		return nil, err
	}
	claim := hostClaim{host: host}
	if d.Rules != nil {
		claim.path = d.Rules.Path
	} else if cur != nil {
		claim.path = routeOf(cur, host).Path
	}
	// Pre-flight: the host can't be on another env anywhere in the
	// cluster (neither kube nor Traefik rejects duplicate Ingress hosts).
	if err := s.checkClaimedFree(ctx, project, envCRName, claim); err != nil {
		return nil, err
	}

	var before []string
	updated, err := s.updateNamedEnv(ctx, ns, project, service, envName, func(env *kube.KusoEnvironment) error {
		before = envDomainLabels(env)
		if wildcard {
			// Idempotent upsert: same host re-add updates the secret
			// (lets the operator rotate to a renamed cert secret).
			for i := range env.Spec.WildcardDomains {
				if strings.EqualFold(env.Spec.WildcardDomains[i].Host, host) {
					env.Spec.WildcardDomains[i].TLSSecret = tlsSecret
					return nil
				}
			}
			env.Spec.WildcardDomains = append(env.Spec.WildcardDomains, kube.KusoWildcardDomain{
				Host: host, TLSSecret: tlsSecret,
			})
			return nil
		}
		primary := strings.EqualFold(env.Spec.Host, host)
		if d.Rules != nil {
			// The generated host keeps serving the whole app: it is what
			// remains when every custom domain is removed.
			if primary && d.Rules.Path != "" {
				return fmt.Errorf("%w: %q is the environment's own host and can't be limited to a path", ErrInvalid, host)
			}
			setRoute(env, host, *d.Rules)
			if primary {
				return nil
			}
		}
		// Idempotent: re-adding an existing host is a no-op. The CLI
		// retry path benefits; the UI's "+ Add" doesn't repeat-fire
		// but the safety still matters.
		for _, h := range env.Spec.AdditionalHosts {
			if strings.EqualFold(h, host) {
				return nil
			}
		}
		env.Spec.AdditionalHosts = append(env.Spec.AdditionalHosts, host)
		env.Spec.TLSHosts = computeTLSHosts(env.Spec.Host, env.Spec.AdditionalHosts)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	s.recordEnvDomainsChange(ctx, rev, project, service, envName, before, updated)
	return updated, nil
}

// UnbindEnvDomain is RemoveEnvDomain for a person's request. Production serves
// the service's own domains, so there the host leaves spec.domains as well;
// otherwise the service goes on listing a host nothing answers.
func (s *Service) UnbindEnvDomain(ctx context.Context, project, service, envName, host string) (*kube.KusoEnvironment, error) {
	if svc, env := s.envTarget(ctx, project, service, envName); env == "production" {
		if _, err := s.RemoveDomain(ctx, project, svc, host); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	return s.RemoveEnvDomain(ctx, project, service, envName, host)
}

// RemoveEnvDomain drops a host from env.Spec.AdditionalHosts.
// Idempotent: removing an absent host returns the env unchanged with
// no error (matches the UI's "I clicked X twice" gesture).
func (s *Service) RemoveEnvDomain(ctx context.Context, project, service, envName, host string) (*kube.KusoEnvironment, error) {
	service, envName = s.envTarget(ctx, project, service, envName)
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return nil, fmt.Errorf("%w: host required", ErrInvalid)
	}
	ctx, rev := s.beginRevision(ctx)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	var before []string
	updated, err := s.updateNamedEnv(ctx, ns, project, service, envName, func(env *kube.KusoEnvironment) error {
		before = envDomainLabels(env)
		out := env.Spec.AdditionalHosts[:0]
		for _, h := range env.Spec.AdditionalHosts {
			if !strings.EqualFold(h, host) {
				out = append(out, h)
			}
		}
		env.Spec.AdditionalHosts = out
		setRoute(env, host, kube.KusoDomainRules{})
		env.Spec.TLSHosts = computeTLSHosts(env.Spec.Host, env.Spec.AdditionalHosts)
		// Wildcard entries are removed by the same verb — one namespace
		// of hosts for the user, two storage fields internally.
		wout := env.Spec.WildcardDomains[:0]
		for _, w := range env.Spec.WildcardDomains {
			if !strings.EqualFold(w.Host, host) {
				wout = append(wout, w)
			}
		}
		if len(wout) == 0 {
			env.Spec.WildcardDomains = nil
		} else {
			env.Spec.WildcardDomains = wout
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	s.recordEnvDomainsChange(ctx, rev, project, service, envName, before, updated)
	return updated, nil
}

// validSecretName reports whether s is a valid k8s Secret name
// (RFC 1123 subdomain, ≤253 chars).
func validSecretName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	return secretNameRE.MatchString(s)
}

var secretNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// SetEnvDomains replaces the entire AdditionalHosts list. Used by the
// dashboard's textarea-style editor; for incremental add/remove use
// AddEnvDomain / RemoveEnvDomain.
//
// Same cross-env conflict check as AddEnvDomain, applied to every
// host in the new list.
func (s *Service) SetEnvDomains(ctx context.Context, project, service, envName string, hosts []string) (*kube.KusoEnvironment, error) {
	ctx, rev := s.beginRevision(ctx)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	service, envName = s.envTarget(ctx, project, service, envName)
	envCRName := envCRNameFor(project, service, envName)

	// Normalize: lowercase + trim + dedupe.
	seen := map[string]bool{}
	clean := make([]string, 0, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		if !validHostname(h) {
			return nil, fmt.Errorf("%w: %q is not a valid hostname", ErrInvalid, h)
		}
		seen[h] = true
		clean = append(clean, h)
	}

	// Cross-env conflict scan over hosts this env doesn't already serve:
	// a host it already holds is grandfathered, so an unrelated edit
	// can't fail on a duplicate that predates the cluster-wide check.
	// A missing env falls through to the update below, which reports it.
	held := map[string]bool{}
	cur, err := s.envOrNil(ctx, ns, envCRName)
	if err != nil {
		return nil, err
	}
	if cur != nil {
		for _, h := range envHostsOf(cur) {
			held[strings.ToLower(h)] = true
		}
	}
	var added []string
	for _, h := range clean {
		if !held[h] {
			added = append(added, h)
		}
	}
	ctx, unlock, err := s.lockHosts(ctx, ns, envCRName, added...)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.checkClaimedHostsFree(ctx, project, envCRName, added...); err != nil {
		return nil, err
	}

	var before []string
	updated, err := s.updateNamedEnv(ctx, ns, project, service, envName, func(env *kube.KusoEnvironment) error {
		before = envDomainLabels(env)
		env.Spec.AdditionalHosts = clean
		for _, r := range slices.Clone(env.Spec.DomainRoutes) {
			if !seen[strings.ToLower(r.Host)] && !strings.EqualFold(r.Host, env.Spec.Host) {
				setRoute(env, r.Host, kube.KusoDomainRules{})
			}
		}
		env.Spec.TLSHosts = computeTLSHosts(env.Spec.Host, env.Spec.AdditionalHosts)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update env: %w", err)
	}
	s.recordEnvDomainsChange(ctx, rev, project, service, envName, before, updated)
	return updated, nil
}

// SetEnvScopedVar upserts a single env var directly on ONE environment's
// CR (env.Spec.EnvVars). Unlike the service-level SetEnvVar — which writes
// the service spec and propagates to every env — this writes the env CR
// leaf the chart reads, so the value applies ONLY to that env. It survives
// later service-level propagation as a per-env override: the merge in
// resolveSharedEnvKeysForEnv layers env.Spec.EnvVars on top of the service
// vars (env wins for a duplicate key), so e.g. a staging env can hold
// NEXT_PUBLIC_ENVIRONMENT=staging while production stays =production.
//
// No propagation call: the env CR is the leaf (mirrors AddEnvDomain).
func (s *Service) SetEnvScopedVar(ctx context.Context, project, service, envName, name string, req SetEnvVarRequest) (*kube.KusoEnvironment, error) {
	service, envName = s.envTarget(ctx, project, service, envName)
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: env var name required", ErrInvalid)
	}
	if !validEnvVarName(name) {
		return nil, fmt.Errorf("%w: env var name %q must match [A-Za-z_][A-Za-z0-9_]*", ErrInvalid, name)
	}
	if reason := envNameReserved(name); reason != "" {
		return nil, fmt.Errorf("%w: %q is reserved — %s", ErrInvalid, name, reason)
	}
	hasValue := req.Value != ""
	hasRef := req.SecretRef != nil && req.SecretRef.Name != "" && req.SecretRef.Key != ""
	if hasValue == hasRef {
		return nil, fmt.Errorf("%w: exactly one of value or secretRef must be set", ErrInvalid)
	}

	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	ctx, done := s.captureEnvVars(ctx, ns, project, service, envName, name)
	defer done()

	next := kube.KusoEnvVar{Name: name}
	callerGroup := "production"
	if hasValue {
		// Resolve ${{ addon.KEY }} / ${{ svc.URL }} refs at set time,
		// exactly like the service-level SetEnv path does. Without this
		// the raw `${{ }}` literal was stored verbatim — so (a) the pod
		// got the literal string instead of the resolved value, and
		// (b) the next service-level propagation dropped it as an
		// "unresolved ref" (extractEnvOnlyOverrides), silently destroying
		// the user's per-env override. Rewriting here makes a genuine
		// override always a concrete value or a resolved secretKeyRef —
		// the invariant that drop logic relies on.
		svcResolver, group, rerr := s.buildServiceResolver(ctx, project, ns, service)
		if rerr != nil {
			return nil, fmt.Errorf("resolve services: %w", rerr)
		}
		callerGroup = group
		addonResolver := s.buildAddonResolver(ctx, project)
		rewritten, rerr := RewriteEnvVar(EnvVar{Name: name, Value: req.Value}, svcResolver, addonResolver)
		if rerr != nil {
			return nil, rerr
		}
		if err := s.checkRefs(ctx, ns, project, service, []EnvVar{{Name: name, Value: req.Value}}, []EnvVar{rewritten}); err != nil {
			return nil, err
		}
		next.Value = rewritten.Value
		next.ValueFrom = rewritten.ValueFrom
	} else {
		if err := s.validateSecretRefName(ctx, project, service, req.SecretRef.Name); err != nil {
			return nil, err
		}
		if err := rejectHiddenSharedKeyRef(req.SecretRef.Name, req.SecretRef.Key); err != nil {
			return nil, err
		}
		next.ValueFrom = map[string]any{
			"secretKeyRef": map[string]any{"name": req.SecretRef.Name, "key": req.SecretRef.Key},
		}
	}

	var cloneByOrigin map[string]string
	cloneMapLoaded := false
	updated, err := s.updateNamedEnv(ctx, ns, project, service, envName, func(env *kube.KusoEnvironment) error {
		// The resolvers above target production (<svc>-production, the
		// project-level <addon>-conn). This var is pinned as an override and
		// never re-scoped by propagation, so scope it to THIS env now —
		// otherwise a staging override points at the production DB/service.
		v := next
		if hasValue {
			envScope := env.Labels[labelEnv]
			if envScope == "" {
				envScope = "production"
			}
			// An env-group clone's resolver already targeted its group's
			// siblings; only a non-clone service's named env rescopes.
			svcRefScope := envScope
			if callerGroup != "production" {
				svcRefScope = "production"
			}
			siblings, err := s.scopeSiblingEnvs(ctx, ns, project, svcRefScope)
			if err != nil {
				return err
			}
			v = rescopeServiceRefLiterals([]kube.KusoEnvVar{v}, ns, svcRefScope, siblings)[0]
			// Only a resolved ref is rescoped: a typed production URL in an
			// override is the user's deliberate choice.
			if svcRefScope != "production" && !addons.IsPreviewEnv(env) && strings.Contains(req.Value, "${{") {
				hosts, err := s.namedEnvPublicHosts(ctx, ns, project, envScope, "", "")
				if err != nil {
					return err
				}
				v = rescopePublicHosts([]kube.KusoEnvVar{v}, hosts)[0]
			}
			if envScope != "production" {
				if !cloneMapLoaded {
					if cloneByOrigin, err = s.envCloneConnByOrigin(ctx, ns, project, envScope); err != nil {
						return err
					}
					cloneMapLoaded = true
				}
				v = rescopeAddonConnRefsByOrigin([]kube.KusoEnvVar{v}, cloneByOrigin)[0]
				if conn, _ := secretRefNameOf(v.ValueFrom); conn != "" && !addons.IsPreviewEnv(env) {
					if err := s.checkGroupAddonRefs(ctx, ns, project, envScope, addons.OwnsAddons(env.Annotations), env.Spec.EnvFromSecrets, []string{conn}); err != nil {
						return err
					}
				}
			}
		}
		// Record this name as a DELIBERATE per-env override so later
		// service-level propagation preserves it instead of re-stamping
		// the service value over it. This explicit marker is what lets
		// extractEnvOnlyOverrides tell a genuine override from a stale
		// inherited seed (see KusoEnvironmentSpec.EnvOverrides).
		if !slices.Contains(env.Spec.EnvOverrides, name) {
			env.Spec.EnvOverrides = append(env.Spec.EnvOverrides, name)
		}
		for i := range env.Spec.EnvVars {
			if env.Spec.EnvVars[i].Name == name {
				env.Spec.EnvVars[i] = v
				return nil
			}
		}
		env.Spec.EnvVars = append(env.Spec.EnvVars, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	recordEnvOverrides(ctx, rev, project, service, envName, "env set "+name, updated)
	return updated, nil
}

// UnsetEnvScopedVar removes a per-env override from one env CR. ErrNotFound
// when the var isn't present on that env (distinguishes idempotent retry
// from a typo).
func (s *Service) UnsetEnvScopedVar(ctx context.Context, project, service, envName, name string) (*kube.KusoEnvironment, error) {
	service, envName = s.envTarget(ctx, project, service, envName)
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: env var name required", ErrInvalid)
	}
	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	ctx, done := s.captureEnvVars(ctx, ns, project, service, envName, name)
	defer done()
	var notFound bool
	updated, err := s.updateNamedEnv(ctx, ns, project, service, envName, func(env *kube.KusoEnvironment) error {
		notFound = false
		out := make([]kube.KusoEnvVar, 0, len(env.Spec.EnvVars))
		found := false
		for _, e := range env.Spec.EnvVars {
			if e.Name == name {
				found = true
				continue
			}
			out = append(out, e)
		}
		if !found {
			notFound = true
			return kube.ErrAbortRetry
		}
		env.Spec.EnvVars = out
		// Drop the override marker too — once the user unsets their
		// per-env value, the var should fall back to inheriting from
		// the service on the next propagation, not stay pinned to a
		// now-absent override.
		env.Spec.EnvOverrides = slices.DeleteFunc(env.Spec.EnvOverrides, func(s string) bool { return s == name })
		return nil
	})
	if notFound {
		return nil, fmt.Errorf("%w: env var %q", ErrNotFound, name)
	}
	if err != nil {
		return updated, err
	}
	recordEnvOverrides(ctx, rev, project, service, envName, "env unset "+name, updated)
	if err := s.reinheritServiceVars(ctx, ns, project, service, envName, []string{name}); err != nil {
		return updated, err
	}
	return updated, nil
}

// envTarget is kube.ServiceEnvTarget in the project's namespace.
func (s *Service) envTarget(ctx context.Context, project, service, env string) (string, string) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return service, env
	}
	return s.Kube.ServiceEnvTarget(ctx, ns, project, service, env)
}

// envCRNameFor returns the kube CR name for a (project, service, env)
// tuple. Production = "<project>-<service>-production"; custom envs
// follow the same shape. Mirror of the construction in AddService.
func envCRNameFor(project, service, envName string) string {
	// Service may already carry the "<project>-" prefix; if so, don't
	// double it.
	short := kube.ServiceShort(project, service)
	return fmt.Sprintf("%s-%s-%s", project, short, envName)
}

// GetEnvScoped returns the env-var overrides set on ONE environment — what
// `kuso env set --env <name>` writes. The service-level list (GetEnv) never
// showed these, so an override was invisible in both the CLI and the
// Variables tab; the only way to learn it existed was to read the pod.
//
// Propagation stamps every service var and subscribed shared key onto the env
// CR, so the CR's spec.envVars is NOT the override set. An override is a name
// the user pinned on this env (spec.envOverrides) or one that exists nowhere
// upstream (neither a service var nor a subscribed shared key). reveal
// resolves secretKeyRef overrides to plaintext; the caller gates it.
func (s *Service) GetEnvScoped(ctx context.Context, project, service, envName string, reveal bool) ([]EnvVar, error) {
	service, envName = s.envTarget(ctx, project, service, envName)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	envCR, err := s.Kube.GetKusoEnvironment(ctx, ns, envCRNameFor(project, service, envName))
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: environment %q", ErrNotFound, envName)
		}
		return nil, fmt.Errorf("get env: %w", err)
	}
	// Tenancy: the resolved env must belong to (project, service). Mirrors
	// ListPods — without it a viewer of project A could read project B's
	// overrides by passing a fully-qualified env name.
	fqn := kube.ServiceFQN(project, service)
	if (envCR.Spec.Project != "" && envCR.Spec.Project != project) ||
		(envCR.Spec.Service != "" && envCR.Spec.Service != fqn) {
		return nil, fmt.Errorf("%w: environment %q", ErrNotFound, envName)
	}
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	upstream := make(map[string]bool, len(svc.Spec.EnvVars)+len(svc.Spec.SharedEnvKeys))
	for _, e := range svc.Spec.EnvVars {
		upstream[e.Name] = true
	}
	for _, k := range svc.Spec.SharedEnvKeys {
		upstream[k] = true
	}
	out := make([]EnvVar, 0)
	for _, e := range envCR.Spec.EnvVars {
		if upstream[e.Name] && !slices.Contains(envCR.Spec.EnvOverrides, e.Name) {
			continue
		}
		ev := EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom}
		if reveal {
			if skr := secretKeyRefOf(e); skr != nil {
				ev.Value = s.readSecretData(ctx, ns, project, skr.name)[skr.key]
			}
		}
		out = append(out, ev)
	}
	// A secret set for this env only lives in the env's own Secret, not on
	// the CR: list it too, so the read shows everything the env sets.
	winners, err := s.envFromWinners(ctx, ns, envCR)
	if err != nil {
		return nil, err
	}
	short, shared := kube.ServiceShort(project, service), kube.ServiceSecretName(project, kube.ServiceShort(project, service))
	for _, k := range slices.Sorted(maps.Keys(winners)) {
		name := winners[k]
		if name == shared || !isManagedServiceSecretName(name, project, short) || slices.ContainsFunc(out, func(e EnvVar) bool { return e.Name == k }) {
			continue
		}
		ev := EnvVar{Name: k, Source: envSecretSource}
		if reveal {
			ev.Value = s.readSecretData(ctx, ns, project, name)[k]
		}
		out = append(out, ev)
	}
	return out, nil
}
