package projects

import (
	"context"
	"errors"
	"slices"

	"kuso/server/internal/kube"
)

// envSecretSource tags a key that only the environment's own Secret
// (<project>-<service>-<env>-secrets) carries.
const envSecretSource = "env-secret"

// GetEnvForEnv is GetEnv as one environment reads it: addon keys come from
// the conn Secrets that env mounts (a staging clone's, not production's),
// refs resolve through the env CR, and a value the env replaces is marked
// EnvOnly. reveal fills plaintext; CALLERS MUST gate it on secrets:read.
func (s *Service) GetEnvForEnv(ctx context.Context, project, service, envName string, reveal bool) ([]EnvVar, error) {
	env, ns, err := s.accessEnv(ctx, project, service, envName)
	if errors.Is(err, ErrNotFound) && envName == "production" {
		// A service that hasn't deployed yet still has its list.
		return s.getEnv(ctx, project, service, reveal)
	}
	if err != nil {
		return nil, err
	}
	owner := shortServiceName(project, env.Spec.Service)
	svc, err := s.GetService(ctx, project, owner)
	if err != nil {
		return nil, err
	}
	production := isProductionEnv(env)
	s.EnrichServiceWithManagedSecretKeys(ctx, project, owner, svc)

	shared := kube.ServiceSecretName(project, owner)
	var ownKeys []string
	for _, name := range env.Spec.EnvFromSecrets {
		if name == shared || !isManagedServiceSecretName(name, project, owner) {
			continue
		}
		keys, kerr := s.listSecretKeys(ctx, ns, name)
		if kerr != nil {
			return nil, kerr
		}
		ownKeys = append(ownKeys, keys...)
	}

	addonOf := addonConnSecretNames(env.Spec.EnvFromSecrets, project)
	// A later envFrom mount wins, so the last addon carrying a key names it.
	for _, name := range slices.Backward(env.Spec.EnvFromSecrets) {
		short, ok := addonOf[name]
		if !ok {
			continue
		}
		keys, kerr := s.listSecretKeys(ctx, ns, name)
		if kerr != nil {
			return nil, kerr
		}
		svc.Spec.EnvVars = mergeAddonSecretKeys(svc.Spec.EnvVars, name, short, keys)
	}

	vals := map[string]ResolvedEnvVar{}
	if reveal {
		if vals, _, err = podEnvValues(project, env, s.secretReader(ctx, ns)); err != nil {
			return nil, err
		}
	}
	inEnv := make(map[string]kube.KusoEnvVar, len(env.Spec.EnvVars))
	for _, e := range env.Spec.EnvVars {
		inEnv[e.Name] = e
	}

	out := make([]EnvVar, 0, len(svc.Spec.EnvVars))
	seen := map[string]bool{}
	for _, e := range svc.Spec.EnvVars {
		seen[e.Name] = true
		ev := EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom, Source: e.Source, Addon: e.Addon}
		mine, inline := inEnv[e.Name]
		ev.EnvOnly = slices.Contains(env.Spec.EnvOverrides, e.Name) ||
			(!inline && slices.Contains(ownKeys, e.Name))
		switch {
		case ev.EnvOnly && !production:
			ev.Value = ""
		case ev.EnvOnly:
			ev.Value = s.sharedValue(ctx, ns, shared, e, reveal)
		case e.Source != "":
			ev.Value = vals[e.Name].Value
		case e.ValueFrom != nil:
			ev.Value = vals[e.Name].Value
			if inline {
				ev.EnvRef = addonKeyRef(project, mine)
			}
		case inline && mine.ValueFrom == nil && mine.Value != e.Value:
			ev.EnvValue = mine.Value
		}
		out = append(out, ev)
	}
	for _, k := range ownKeys {
		if _, inline := inEnv[k]; !seen[k] && !inline {
			seen[k] = true
			out = append(out, EnvVar{Name: k, Value: vals[k].Value, Source: envSecretSource, EnvOnly: true})
		}
	}
	return out, nil
}

// sharedValue is the service-level value of a name the env replaces.
func (s *Service) sharedValue(ctx context.Context, ns, sharedSecret string, e kube.KusoEnvVar, reveal bool) string {
	switch {
	case !reveal:
		if e.ValueFrom != nil {
			return ""
		}
		return e.Value
	case e.Source == managedSecretSource:
		return s.readSecretData(ctx, ns, sharedSecret)[e.Name]
	case e.ValueFrom != nil:
		if skr := secretKeyRefOf(e); skr != nil {
			return s.readSecretData(ctx, ns, skr.name)[skr.key]
		}
		return ""
	}
	return e.Value
}

// addonKeyRef is "<addon>.<KEY>" for a var read from an addon conn Secret.
func addonKeyRef(project string, e kube.KusoEnvVar) string {
	skr := secretKeyRefOf(e)
	if skr == nil {
		return ""
	}
	short := addonConnSecretNames([]string{skr.name}, project)[skr.name]
	if short == "" {
		return ""
	}
	return short + "." + skr.key
}
