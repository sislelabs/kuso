package handlers

import (
	"context"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/snapshot"
)

// Every open home and insights page polls the fleet endpoints. What they read
// about the whole cluster is the same for everybody and is kept for a few
// seconds; what a caller may see of it is decided per request.
const (
	fleetFresh  = 10 * time.Second
	fleetMax    = 30 * time.Second
	fleetBudget = 15 * time.Second
)

type fleetCache[T any] struct{ c snapshot.Cache[T] }

func (f *fleetCache[T]) get(ctx context.Context, build func(context.Context) (T, error)) (T, error) {
	v, _, err := f.c.Get(ctx, build)
	return v, err
}

func newFleetCache[T any]() *fleetCache[T] {
	return &fleetCache[T]{c: snapshot.Cache[T]{Fresh: fleetFresh, Max: fleetMax, Timeout: fleetBudget}}
}

// fleetEnv is what the fleet charts need of an environment.
type fleetEnv struct {
	ns, name, project, service string
	production, preview        bool
	branch                     string
	hosts                      []string
	resources                  *insightsResources
}

func listFleetEnvs(ctx context.Context, kc *kube.Client) ([]fleetEnv, error) {
	envs, err := kc.ListKusoEnvironments(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]fleetEnv, len(envs))
	for i := range envs {
		e := &envs[i]
		out[i] = fleetEnv{
			ns: e.Namespace, name: e.Name, project: e.Spec.Project, service: e.Spec.Service,
			production: kube.IsProductionEnv(e), preview: kube.IsPreviewEnv(e), branch: e.Spec.Branch,
			resources: parseResources(e.Spec.Resources),
		}
		for _, host := range append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...) {
			if host != "" {
				out[i].hosts = append(out[i].hosts, host)
			}
		}
	}
	return out, nil
}

// envs is the caller-independent env list behind the pulse and insights.
func (h *ProjectsHandler) envs(ctx context.Context) ([]fleetEnv, error) {
	h.fleetOnce.Do(func() { h.fleetEnvs = newFleetCache[[]fleetEnv]() })
	return h.fleetEnvs.get(ctx, func(ctx context.Context) ([]fleetEnv, error) { return listFleetEnvs(ctx, h.Kube) })
}

// fleetCRs is every environment and addon, read-only and shared by the
// needs and cost endpoints: each caller filters it to what it may see.
type fleetCRs struct {
	envs   []kube.KusoEnvironment
	addons []kube.KusoAddon
}

func listFleetCRs(ctx context.Context, kc *kube.Client) (fleetCRs, error) {
	envs, err := kc.ListKusoEnvironments(ctx, "")
	if err != nil {
		return fleetCRs{}, err
	}
	addons, err := kc.ListKusoAddons(ctx, "")
	if err != nil {
		return fleetCRs{}, err
	}
	return fleetCRs{envs: envs, addons: addons}, nil
}

func (h *ProjectsHandler) crs(ctx context.Context) (fleetCRs, error) {
	h.crsOnce.Do(func() { h.fleetCRs = newFleetCache[fleetCRs]() })
	return h.fleetCRs.get(ctx, func(ctx context.Context) (fleetCRs, error) { return listFleetCRs(ctx, h.Kube) })
}
