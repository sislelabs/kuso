package handlers

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/snapshot"
)

const (
	// A build costs one certificate list and one DNS lookup per custom
	// domain, so open pages share it for longer than the other fleet reads.
	fleetDomainsFresh = time.Minute
	fleetDomainsMax   = 5 * time.Minute
)

// fleetDomainsEnv is one production environment that has custom domains.
type fleetDomainsEnv struct {
	Service string         `json:"service"`
	Env     string         `json:"env"`
	Domains []domainStatus `json:"domains"`
}

type fleetDomainsResponse struct {
	CheckedAt   string                       `json:"checkedAt"`
	ExpectedIPs []string                     `json:"expectedIPs"`
	Projects    map[string][]fleetDomainsEnv `json:"projects"`
}

// GET /api/domains/status
// DNS and TLS state of the custom domains of every production environment
// the caller can see: GetEnvDomainsStatus for all of them in one request.
func (h *ProjectsHandler) FleetDomainsStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	names, ok := visibleProjectNames(ctx, w, h.Kube, h.Namespace, h.DB, h.Logger)
	if !ok {
		return
	}
	h.fleetDomainsOnce.Do(func() {
		h.fleetDomains = &fleetCache[fleetDomainsResponse]{c: snapshot.Cache[fleetDomainsResponse]{
			Fresh: fleetDomainsFresh, Max: fleetDomainsMax, Timeout: fleetBudget,
		}}
	})
	all, err := h.fleetDomains.get(ctx, func(ctx context.Context) (fleetDomainsResponse, error) {
		return h.buildFleetDomains(ctx, net.DefaultResolver)
	})
	if err != nil {
		h.fail(w, "fleet domains status", err)
		return
	}
	out := fleetDomainsResponse{CheckedAt: all.CheckedAt, ExpectedIPs: all.ExpectedIPs, Projects: make(map[string][]fleetDomainsEnv, len(names))}
	for _, p := range names {
		out.Projects[p] = append([]fleetDomainsEnv{}, all.Projects[p]...)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) buildFleetDomains(ctx context.Context, resolver hostcheck.Resolver) (fleetDomainsResponse, error) {
	now := time.Now()
	out := fleetDomainsResponse{CheckedAt: now.UTC().Format(time.RFC3339), ExpectedIPs: []string{}, Projects: map[string][]fleetDomainsEnv{}}
	envs, err := h.Kube.ListKusoEnvironments(ctx, "")
	if err != nil {
		return out, err
	}
	envs = notInBin(envs)
	var checks []domainCheck
	for i := range envs {
		e := &envs[i]
		if !kube.IsProductionEnv(e) {
			continue
		}
		var custom []envDomain
		for _, d := range envDomainsOf(e) {
			// An added domain can also be the env's own host, when it equals
			// the name kuso would have picked.
			if d.kind == domainKindCustom || d.kind == domainKindAuto && listsHost(e.Spec.AdditionalHosts, d.host) {
				custom = append(custom, d)
			}
		}
		if len(custom) > 0 {
			checks = append(checks, domainCheck{e, custom})
		}
	}
	if len(checks) == 0 {
		return out, nil
	}
	certs, certErr := h.insightsCerts.list(ctx, h.Kube.Dynamic)
	for i, res := range h.checkEnvDomains(ctx, checks, certs, certErr, now, resolver) {
		e := checks[i].env
		if len(res.ExpectedIPs) > 0 {
			out.ExpectedIPs = res.ExpectedIPs
		}
		for j := range res.Domains {
			// One slow resolver would otherwise turn every domain of the
			// fleet into "no DNS record" at once.
			if d := &res.Domains[j]; d.DNS.timedOut {
				d.DNS.Status, d.DNS.Message = dnsSkipped, "the DNS lookup timed out"
				if d.TLS.Cause == causeDNSNotPointed {
					d.TLS.Cause = ""
				}
			}
		}
		out.Projects[e.Spec.Project] = append(out.Projects[e.Spec.Project], fleetDomainsEnv{
			Service: kube.ServiceShort(e.Spec.Project, e.Spec.Service), Env: e.Name, Domains: res.Domains,
		})
	}
	return out, nil
}

func listsHost(hosts []string, host string) bool {
	return slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(strings.TrimSpace(h), host) })
}
