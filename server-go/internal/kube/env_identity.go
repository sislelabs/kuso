package kube

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// An env CR is identified by (spec.project, spec.service, the env label).
// Its name is opaque: a migrated staging env keeps the name
// "<p>-<svc>-staging-production", so nothing may read "production", a
// service or an env out of it. The helpers here are the one place that
// turns an env CR into the names derived from its identity.

const (
	// AnnManagedSecrets is the ordered, comma-separated list of the env's
	// own managed Secrets. When present it replaces the name derivation
	// in EnvManagedSecrets.
	AnnManagedSecrets = LabelPrefix + "managed-secrets"
	// AnnMigratedFromService is the FQN of the legacy env-group copy an
	// env was moved off.
	AnnMigratedFromService = LabelPrefix + "migrated-from-service"
	// AnnLegacyImageRepo is a registry repo the env may still run or roll
	// back to.
	AnnLegacyImageRepo = LabelPrefix + "legacy-image-repo"
	// AnnHostScheme records how the env's default host was built
	// ("group": buildEnvHost of the legacy group copy).
	AnnHostScheme = LabelPrefix + "host-scheme"
	// LabelRetiredInto marks a legacy copy KusoService that has been
	// folded into "<base-short>.<env>"; service lists skip it.
	LabelRetiredInto = LabelPrefix + "retired-into"
)

// IsPreviewEnv reports whether an env CR is a PR preview.
func IsPreviewEnv(env *KusoEnvironment) bool {
	return env.Spec.Kind == "preview" || env.Spec.PullRequest != nil ||
		strings.HasPrefix(env.Labels[LabelEnv], "preview-pr-")
}

// IsLegacyCopyEnv reports whether e is the only env of a legacy env-group
// copy service: a non-production env that is its service's home env
// "<spec.service>-production". A migrated env has the base service in
// spec.service, so it no longer matches.
func IsLegacyCopyEnv(e *KusoEnvironment) bool {
	scope := e.Labels[LabelEnv]
	return scope != "" && scope != "production" && !IsPreviewEnv(e) && e.Name == e.Spec.Service+"-production"
}

// EnvScope is the env label of e. Unlabelled legacy CRs fall back to
// "production" for kind=production and "" otherwise.
func EnvScope(e *KusoEnvironment) string {
	if g := e.Labels[LabelEnv]; g != "" {
		return g
	}
	if e.Spec.Kind == "production" {
		return "production"
	}
	return ""
}

// EnvManagedSecrets is the ordered list of kuso-managed Secrets env mounts
// after shared keys and addon conns. Every writer of envFromSecrets asks
// this, so a relabelled env can't be handed another env's values.
//
//   - the managed-secrets annotation, when present, is the list;
//   - otherwise the service's Secret (never on a preview: it holds
//     production's values), then the env-scope Secret, then the
//     label-named Secret `kuso secret set --env preview-pr-N` writes when
//     the env already mounts it.
//
// The service is the env's service label; a CR without one mounts none.
func EnvManagedSecrets(project string, env *KusoEnvironment) []string {
	if raw, ok := env.Annotations[AnnManagedSecrets]; ok {
		return ListedManagedSecrets(raw)
	}
	svc := env.Labels[LabelService]
	if svc == "" {
		return nil
	}
	var out []string
	if !IsPreviewEnv(env) {
		out = append(out, ServiceSecretName(project, svc))
	}
	if scope := env.Labels[LabelEnv]; scope != "" {
		out = append(out, EnvScopeSecretName(project, svc, scope))
		if legacy := EnvSecretName(project, svc, scope); !slices.Contains(out, legacy) && slices.Contains(env.Spec.EnvFromSecrets, legacy) {
			out = append(out, legacy)
		}
	}
	return out
}

// ListedManagedSecrets reads an AnnManagedSecrets value.
func ListedManagedSecrets(raw string) []string {
	var out []string
	for _, n := range strings.Split(raw, ",") {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// EnvMountsManagedSecret reports whether name is one of env's managed
// Secrets.
func EnvMountsManagedSecret(project string, env *KusoEnvironment, name string) bool {
	return slices.Contains(EnvManagedSecrets(project, env), name)
}

// EnvOwnSecrets are env's managed Secrets no other env mounts: all but the
// service's own Secret, which production and the other envs share.
func EnvOwnSecrets(project string, env *KusoEnvironment) []string {
	shared := ServiceSecretName(project, env.Labels[LabelService])
	return slices.DeleteFunc(EnvManagedSecrets(project, env), func(n string) bool { return n == shared })
}

// EnvWriteSecret is the Secret a value set for env alone goes to, given the
// scope the caller named it by. An env that lists its Secrets takes it in
// the last one, which wins.
func EnvWriteSecret(project, service, scope string, env *KusoEnvironment) string {
	if _, listed := env.Annotations[AnnManagedSecrets]; listed {
		if own := EnvOwnSecrets(project, env); len(own) > 0 {
			return own[len(own)-1]
		}
	}
	return EnvSecretName(project, service, scope)
}

// MountsServiceSecret reports whether env is one of the envs that take the
// service's own managed Secret.
func MountsServiceSecret(project string, env *KusoEnvironment) bool {
	return EnvMountsManagedSecret(project, env, ServiceSecretName(project, env.Labels[LabelService]))
}

// FindServiceEnv returns the env of serviceFQN in project whose env scope
// is scope, or nil.
func FindServiceEnv(envs []KusoEnvironment, project, serviceFQN, scope string) *KusoEnvironment {
	for i := range envs {
		e := &envs[i]
		if e.DeletionTimestamp == nil && EnvOwnedBy(e, project, serviceFQN) && EnvScope(e) == scope {
			return e
		}
	}
	return nil
}

// ServiceEnvByScope finds the env of serviceFQN labelled scope ("" means
// production). An unlabelled legacy CR named "<fqn>-production" still
// counts as production. Missing → the apiserver NotFound shape via
// ErrEnvNotFound.
func (c *Client) ServiceEnvByScope(ctx context.Context, ns, project, serviceFQN, scope string) (*KusoEnvironment, error) {
	if scope == "" {
		scope = "production"
	}
	envs, err := c.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{LabelProject: project, LabelEnv: scope})
	if err != nil {
		return nil, fmt.Errorf("list envs of %s: %w", serviceFQN, err)
	}
	if e := FindServiceEnv(envs, project, serviceFQN, scope); e != nil {
		return e, nil
	}
	if scope == "production" {
		e, gerr := c.GetOwnedEnv(ctx, ns, project, serviceFQN, serviceFQN+"-production")
		if gerr == nil && e.Labels[LabelEnv] == "" {
			return e, nil
		}
		if gerr != nil && !IsNotFoundOrNotOwned(gerr) {
			return nil, gerr
		}
	}
	return nil, fmt.Errorf("%w: %q of %s", ErrEnvNotFound, scope, serviceFQN)
}

// CronSourceEnv is the env a service cron follows: the env of its service
// labelled with the cron's envScope. A cron without envScope predates the
// stamp and keeps following "<fqn>-production", whatever its label.
func (c *Client) CronSourceEnv(ctx context.Context, ns, project string, cron *KusoCron) (*KusoEnvironment, error) {
	fqn := ServiceFQN(project, cron.Spec.Service)
	if cron.Spec.EnvScope != "" {
		return c.ServiceEnvByScope(ctx, ns, project, fqn, cron.Spec.EnvScope)
	}
	return c.HomeEnvOf(ctx, ns, project, fqn)
}

// HomeEnvOf is the env a service-level action without an env (a new cron,
// a run) uses: the service's production env, or for a legacy env-group
// copy its only env "<fqn>-production", which is labelled with the group.
func (c *Client) HomeEnvOf(ctx context.Context, ns, project, fqn string) (*KusoEnvironment, error) {
	e, err := c.ServiceEnvByScope(ctx, ns, project, fqn, "production")
	if err == nil {
		return e, nil
	}
	if !errors.Is(err, ErrEnvNotFound) {
		return nil, err
	}
	// Missing → the apiserver NotFound (or ErrNotOwned), as GetOwnedEnv.
	return c.GetOwnedEnv(ctx, ns, project, fqn, fqn+"-production")
}
