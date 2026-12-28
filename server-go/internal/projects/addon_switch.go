package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

var errSwitchNoChange = errors.New("nothing to switch")

// SwitchAddon moves every service and cron of the project from one addon to
// another (short names): subscriptions and ${{ }} references. A service that
// mounts every addon gets an explicit list, or it would mount both. Safe to
// repeat; returns the services that still needed the change.
func (s *Service) SwitchAddon(ctx context.Context, project, from, to string) ([]string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	fromConn, toConn := project+"-"+from+"-conn", project+"-"+to+"-conn"
	refs := map[string]string{fromConn: toConn}
	autoConns, err := s.seedConnSecrets(ctx, project, nil)
	if err != nil {
		return nil, err
	}
	auto := shortConnNames(project, autoConns)
	var changed []string
	for i := range svcs {
		service := strings.TrimPrefix(svcs[i].Name, project+"-")
		did, err := s.switchServiceAddon(ctx, ns, project, service, from, to, auto, refs)
		if err != nil {
			return changed, fmt.Errorf("service %s: %w", service, err)
		}
		if did {
			changed = append(changed, service)
		}
	}
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return changed, fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		if crons[i].Spec.Project != project {
			continue
		}
		_, err := s.Kube.UpdateKusoCronWithRetry(ctx, ns, crons[i].Name, func(c *kube.KusoCron) error {
			hit := false
			for j, n := range c.Spec.EnvFromSecrets {
				if n == fromConn {
					c.Spec.EnvFromSecrets[j], hit = toConn, true
				}
			}
			for j, e := range c.Spec.Env {
				out := rescopeAddonConnRefsByOrigin([]kube.KusoEnvVar{{Name: e.Name, ValueFrom: e.ValueFrom}}, refs)[0]
				if secretRefName(out.ValueFrom) != secretRefName(e.ValueFrom) {
					c.Spec.Env[j].ValueFrom, hit = out.ValueFrom, true
				}
			}
			if !hit {
				return errSwitchNoChange
			}
			return nil
		})
		if err != nil && !errors.Is(err, errSwitchNoChange) {
			return changed, fmt.Errorf("cron %s: %w", crons[i].Name, err)
		}
	}
	return changed, nil
}

func secretRefName(vf map[string]any) string {
	ref, _ := vf["secretKeyRef"].(map[string]any)
	name, _ := ref["name"].(string)
	return name
}

func (s *Service) switchServiceAddon(ctx context.Context, ns, project, service, from, to string, auto []string, refs map[string]string) (bool, error) {
	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()
	var subs []string
	updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, func(svc *kube.KusoService) error {
		next := slices.Clone(svc.Spec.SubscribedAddons)
		hit := false
		if next == nil {
			// Both addons may be in auto: which one is mounted by default
			// flips around the switch.
			mounts := slices.Contains(auto, from) || slices.Contains(auto, to)
			if mounts {
				next = slices.DeleteFunc(slices.Clone(auto), func(n string) bool { return n == from || n == to })
				next, hit = append(next, to), true
			}
		} else {
			for i, n := range next {
				if n == from || n == project+"-"+from {
					next[i], hit = to, true
				}
			}
		}
		for _, e := range svc.Spec.EnvVars {
			hit = hit || refs[secretRefName(e.ValueFrom)] != ""
		}
		if !hit {
			return errSwitchNoChange
		}
		if next != nil {
			next = cleanAddonNames(next)
		}
		svc.Spec.SubscribedAddons, subs = next, next
		svc.Spec.EnvVars = rescopeAddonConnRefsByOrigin(svc.Spec.EnvVars, refs)
		markPropagation(svc, changedFields{EnvVars: true})
		return nil
	})
	if errors.Is(err, errSwitchNoChange) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if subs == nil {
		return true, s.propagateChangedToEnvs(ctx, ns, project, service, updated, changedFields{EnvVars: true})
	}
	rev.record(ctx, project, "service", shortServiceName(project, service), "addon switch "+from+" → "+to,
		revisionSnapshot{Op: revOpSubscribedAddons, SubscribedAddons: &subs})
	return true, s.propagateChangedToEnvs(ctx, ns, project, service, updated, changedFields{EnvVars: true})
}
