package projects

import (
	"context"
	"errors"
	"maps"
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
	// The service's values are this env's own when the service exists only
	// for its group: a whole-project copy (labelled with the group) has no
	// production to keep them from.
	production := isProductionEnv(env) || (svc.Labels[labelEnv] != "" && svc.Labels[labelEnv] == env.Labels[labelEnv])

	shared := kube.ServiceSecretName(project, owner)
	winners, err := s.envFromWinners(ctx, ns, env)
	if err != nil {
		return nil, err
	}
	ownWins := map[string]bool{}
	for k, name := range winners {
		if name != shared && isManagedServiceSecretName(name, project, owner) {
			ownWins[k] = true
		}
	}
	svc.Spec.EnvVars = mergeAddonWinners(svc.Spec.EnvVars, winners, addonConnSecretNames(env.Spec.EnvFromSecrets, project), env)
	if kube.MountsServiceSecret(project, env) {
		s.EnrichServiceWithManagedSecretKeys(ctx, project, owner, svc)
	}

	sharedSec := s.readSecret(ctx, ns, project, shared)
	sharedData, kinds := secretStrings(sharedSec), envValueKinds(sharedSec)
	vals := map[string]ResolvedEnvVar{}
	if reveal {
		if vals, _, err = podEnvValues(project, env, s.secretReader(ctx, ns, project)); err != nil {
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
			(!inline && ownWins[e.Name])
		if v, ok := sharedData[e.Name]; ok && e.Source == managedSecretSource {
			ev.Plain = plainState(kinds, e.Name, v)
		}
		switch {
		case ev.EnvOnly && !production:
			ev.Value = ""
			if inline && mine.ValueFrom == nil {
				ev.EnvValue = mine.Value
			}
		case ev.EnvOnly:
			ev.Value = s.sharedValue(ctx, ns, project, shared, e, reveal)
		case !reveal && ev.Plain != nil && *ev.Plain:
			ev.Value = sharedData[e.Name]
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
	// A plain value set for this env only has no service row to sit on.
	for _, e := range env.Spec.EnvVars {
		if !seen[e.Name] && slices.Contains(env.Spec.EnvOverrides, e.Name) {
			seen[e.Name] = true
			ev := EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom, EnvOnly: true, NoServiceValue: true}
			if e.ValueFrom != nil {
				ev.Value, ev.EnvRef = vals[e.Name].Value, addonKeyRef(project, e)
			}
			out = append(out, ev)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(ownWins)) {
		if _, inline := inEnv[k]; !seen[k] && !inline {
			seen[k] = true
			out = append(out, EnvVar{Name: k, Value: vals[k].Value, Source: envSecretSource, EnvOnly: true, NoServiceValue: true})
		}
	}
	return out, nil
}

// sharedValue is the service-level value of a name the env replaces.
func (s *Service) sharedValue(ctx context.Context, ns, project, sharedSecret string, e kube.KusoEnvVar, reveal bool) string {
	switch {
	case !reveal:
		if e.ValueFrom != nil {
			return ""
		}
		return e.Value
	case e.Source == managedSecretSource:
		return s.readSecretData(ctx, ns, project, sharedSecret)[e.Name]
	case e.ValueFrom != nil:
		if skr := secretKeyRefOf(e); skr != nil {
			return s.readSecretData(ctx, ns, project, skr.name)[skr.key]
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
