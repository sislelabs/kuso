package projects

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// annDomainsOwed, on a service: the hosts whose change its production
// environment, which is what routes, may not have yet, as a JSON list. Written
// with the change itself, so a failure or a crash before the second write
// leaves a record of it.
const annDomainsOwed = "kuso.sislelabs.com/domains-owed"

func owedDomains(svc *kube.KusoService) []string {
	var out []string
	if raw := svc.Annotations[annDomainsOwed]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

func setOwedDomains(svc *kube.KusoService, hosts []string) {
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	if len(hosts) == 0 {
		delete(svc.Annotations, annDomainsOwed)
		return
	}
	raw, err := json.Marshal(hosts)
	if err != nil {
		return
	}
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	svc.Annotations[annDomainsOwed] = string(raw)
}

func oweDomains(svc *kube.KusoService, hosts ...string) {
	setOwedDomains(svc, append(owedDomains(svc), hosts...))
}

// clearOwedDomains drops hosts from the record, in the cluster and on svc. A
// failure is only logged: the repair loop finds nothing to do and drops them.
func (s *Service) clearOwedDomains(ctx context.Context, ns string, svc *kube.KusoService, hosts ...string) {
	drop := func(svc *kube.KusoService) error {
		cur := owedDomains(svc)
		left := slices.DeleteFunc(slices.Clone(cur), func(h string) bool { return slices.Contains(hosts, h) })
		if len(left) == len(cur) {
			return kube.ErrAbortRetry
		}
		setOwedDomains(svc, left)
		return nil
	}
	if drop(svc) != nil {
		return
	}
	name := svc.Name
	_, err := s.Kube.UpdateKusoServiceWithRetry(context.WithoutCancel(ctx), ns, name, drop)
	if err != nil && !errors.Is(err, kube.ErrAbortRetry) && !apierrors.IsNotFound(err) {
		slog.WarnContext(ctx, "domains: could not clear the owed hosts; the repair loop will", "service", name, "err", err)
	}
}

// changedDomains are the hosts that differ between two domain lists.
func changedDomains(before, after []kube.KusoDomain) []string {
	index := func(in []kube.KusoDomain) map[string]kube.KusoDomain {
		out := make(map[string]kube.KusoDomain, len(in))
		for _, d := range in {
			out[strings.ToLower(d.Host)] = d
		}
		return out
	}
	prev, next := index(before), index(after)
	var out []string
	for h, d := range next {
		if old, ok := prev[h]; !ok || old.TLSSecret != d.TLSSecret || !old.KusoDomainRules.Equal(d.KusoDomainRules) {
			out = append(out, h)
		}
	}
	for h := range prev {
		if _, ok := next[h]; !ok {
			out = append(out, h)
		}
	}
	return out
}

// serves reports whether env has d as a domain of its own.
func serves(env *kube.KusoEnvironment, d kube.KusoDomain) bool {
	for _, w := range env.Spec.WildcardDomains {
		if strings.EqualFold(w.Host, d.Host) {
			return w.TLSSecret == d.TLSSecret
		}
	}
	return (strings.EqualFold(env.Spec.Host, d.Host) || extraHost(env, d.Host)) && routeOf(env, d.Host).Equal(d.KusoDomainRules)
}

// extraHost: host is on env besides the one kuso generated.
func extraHost(env *kube.KusoEnvironment, host string) bool {
	return slices.ContainsFunc(env.Spec.AdditionalHosts, func(h string) bool { return strings.EqualFold(h, host) }) ||
		slices.ContainsFunc(env.Spec.WildcardDomains, func(w kube.KusoWildcardDomain) bool { return strings.EqualFold(w.Host, host) })
}

// productionEnvOf is the environment a service's domains are served by, nil
// when there is none.
func (s *Service) productionEnvOf(ctx context.Context, ns, project, service string) (*kube.KusoEnvironment, error) {
	service, env := s.envTarget(ctx, project, service, "production")
	return s.envOrNil(ctx, ns, envCRNameFor(project, service, env))
}

// repairDomains brings the production environments level with the hosts their
// services still owe them.
func (s *Service) repairDomains(ctx context.Context, svcs []kube.KusoService) {
	for i := range svcs {
		svc := &svcs[i]
		hosts := owedDomains(svc)
		if len(hosts) == 0 || svc.DeletionTimestamp != nil || kube.InBin(svc.Annotations) {
			continue
		}
		project := svc.Spec.Project
		if err := s.repairServiceDomains(ctx, svc.Namespace, project, kube.ServiceShort(project, svc.Name), hosts); err != nil {
			slog.WarnContext(ctx, "domains repair: production still lags the service", "project", project, "service", svc.Name, "hosts", hosts, "err", err)
			continue
		}
		slog.InfoContext(ctx, "domains repair: production brought level", "project", project, "service", svc.Name, "hosts", hosts)
	}
}

func (s *Service) repairServiceDomains(ctx context.Context, ns, project, service string, hosts []string) error {
	ctx, unlock, err := s.lockServiceHosts(ctx, project, service, hosts...)
	if err != nil {
		return err
	}
	defer unlock()
	defer s.lockService(project, service).Unlock()
	// Read under the lock: whoever changed them last has finished.
	svc, err := s.getOwnedService(ctx, ns, project, service)
	if err != nil {
		return err
	}
	return s.settleDomains(ctx, ns, project, service, svc, hosts)
}

// settleDomains gives production those of hosts that svc still owes it. The
// caller holds lockHosts for them.
func (s *Service) settleDomains(ctx context.Context, ns, project, service string, svc *kube.KusoService, hosts []string) error {
	var errs []error
	place := func(h string) int {
		return slices.IndexFunc(svc.Spec.Domains, func(d kube.KusoDomain) bool { return strings.EqualFold(d.Host, h) })
	}
	owed := owedDomains(svc)
	// In the service's order; what is to be removed first.
	slices.SortStableFunc(owed, func(a, b string) int { return cmp.Compare(place(a), place(b)) })
	for _, h := range owed {
		if !slices.Contains(hosts, h) {
			continue
		}
		var before, after []kube.KusoDomain
		if i := place(h); i >= 0 {
			after = svc.Spec.Domains[i : i+1]
		} else {
			before = []kube.KusoDomain{{Host: h}}
		}
		err := s.mirrorDomainDiffToProduction(ctx, project, service, before, after)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h, err))
			// Another environment has the host now, or this instance can't
			// serve it: trying again changes nothing.
			if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalid) {
				continue
			}
		}
		s.clearOwedDomains(ctx, ns, svc, h)
	}
	return errors.Join(errs...)
}
