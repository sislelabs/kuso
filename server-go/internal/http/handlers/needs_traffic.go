package handlers

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"kuso/server/internal/drains"
	"kuso/server/internal/needs"
	"kuso/server/internal/notify"
)

// A service whose pods run fine can still answer every request with a
// 5xx (a missing table, a bad config value). Nothing else on the list
// sees that, so the ingress counts decide it, with no baseline needed.
const (
	serverErrorsWindow   = "15m"
	serverErrorsMinCount = 20
	serverErrorsRatio    = 0.5
)

var (
	serverErrorsReqQuery = `sum by (service) (increase(traefik_service_requests_total[` + serverErrorsWindow + `]))`
	serverErrorsErrQuery = `sum by (service) (increase(traefik_service_requests_total{code=~"5.."}[` + serverErrorsWindow + `]))`
)

type envTraffic struct {
	env              needsEnv
	requests, errors float64
}

// needsServerErrors is one item per env that answered more than half of
// at least serverErrorsMinCount requests with a 5xx over the window. Two
// Prometheus queries cover every env; skip names envs another source
// already reports (a crashing env also answers 5xx).
func (h *ProjectsHandler) needsServerErrors(ctx context.Context, envs map[string]needsEnv, skip map[string]bool) ([]needs.Item, error) {
	if h.Kube == nil && h.PromByService == nil {
		return nil, nil
	}
	query := h.PromByService
	if query == nil {
		query = promQueryByService
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reqs, err := query(qctx, serverErrorsReqQuery)
	if err != nil {
		return nil, err
	}
	errs, err := query(qctx, serverErrorsErrQuery)
	if err != nil {
		return nil, err
	}
	refs := make([]drains.EnvRef, 0, len(envs))
	for key, e := range envs {
		refs = append(refs, drains.EnvRef{Namespace: e.ns, Name: e.cr, Project: e.project, Service: key})
	}
	byKey := map[string]*envTraffic{}
	add := func(m map[string]float64, isErr bool) {
		for label, v := range m {
			ref, ok := drains.MatchTraefikService(label, refs)
			if !ok {
				continue
			}
			t := byKey[ref.Service]
			if t == nil {
				t = &envTraffic{env: envs[ref.Service]}
				byKey[ref.Service] = t
			}
			if isErr {
				t.errors += v
			} else {
				t.requests += v
			}
		}
	}
	add(reqs, false)
	add(errs, true)
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	day := time.Now().UTC().Format(time.DateOnly)
	var out []needs.Item
	for _, k := range keys {
		t := byKey[k]
		e := t.env
		if t.requests < serverErrorsMinCount || t.errors/t.requests <= serverErrorsRatio {
			continue
		}
		if skip[needs.ID("", e.project, e.service, e.env)] {
			continue
		}
		reqN, errN := int(math.Round(t.requests)), int(math.Round(t.errors))
		sev := needs.Critical
		if e.env != "production" {
			sev = needs.High
		}
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindServerErrors, e.project, e.service, e.env), Kind: needs.KindServerErrors, Severity: sev,
			Project: e.project, Service: e.service, Env: e.env,
			Title:  fmt.Sprintf("%s (%s) is answering most requests with an error", e.service, e.env),
			Cause:  fmt.Sprintf("%d of %d requests in the last 15 minutes got a server error (5xx). Its pods are running, so the app itself is failing them.", errN, reqN),
			Impact: "Visitors see errors until it is fixed.",
			// Prometheus has no start time for this; a dismissal holds for
			// the rest of the day.
			Episode: day,
			Fixes: []needs.Fix{
				needs.CommandFix("See the failing requests", fmt.Sprintf("kuso requests %s %s --env %s --status 5xx --since 15m", e.project, e.service, e.env), notify.ServiceLink(e.project, e.service, "metrics", e.env)),
				needs.CommandFix("Read its logs", fmt.Sprintf("kuso logs %s %s --env %s", e.project, e.service, e.env), notify.ServiceLink(e.project, e.service, "logs", e.env)),
			},
		})
	}
	return out, nil
}
