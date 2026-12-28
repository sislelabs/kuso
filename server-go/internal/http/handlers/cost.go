package handlers

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/cost"
	"kuso/server/internal/db"
	"kuso/server/internal/forecast"
	"kuso/server/internal/kube"
	"kuso/server/internal/podsizes"
	"kuso/server/internal/spec"
)

// costNote is shown under every cost figure.
const costNote = "Estimate per month from the CPU, memory and disk each service and addon reserves. A sleeping or stopped service costs less; the servers themselves cost what they cost."

type costEnv struct {
	Env string `json:"env"`
	cost.Estimate
}

type costService struct {
	Service string    `json:"service"`
	Envs    []costEnv `json:"envs"`
	cost.Estimate
}

type costAddon struct {
	Addon string `json:"addon"`
	cost.Estimate
}

// projectCostResponse is GET /api/projects/{project}/cost.
type projectCostResponse struct {
	Project  string        `json:"project"`
	Rates    cost.Rates    `json:"rates"`
	Priced   bool          `json:"priced"`
	Total    cost.Estimate `json:"total"`
	Services []costService `json:"services"`
	Addons   []costAddon   `json:"addons"`
	Note     string        `json:"note"`
}

// fleetCostResponse is GET /api/cost: one figure per project the caller
// can see.
type fleetCostResponse struct {
	Rates    cost.Rates         `json:"rates"`
	Priced   bool               `json:"priced"`
	Projects []fleetCostProject `json:"projects"`
	Note     string             `json:"note"`
}

type fleetCostProject struct {
	Project string `json:"project"`
	cost.Estimate
}

func (h *ProjectsHandler) rates() cost.Rates {
	if h.Cfg == nil {
		return cost.Rates{Currency: "USD"}
	}
	return cost.FromSettings(h.Cfg.Settings())
}

// projectUsage adds up what each env and addon of the listed projects
// reserves, leaving out what a caller limited to environments doesn't see.
// Addons that run nothing of their own count zero.
func (h *ProjectsHandler) projectUsage(ctx context.Context, keep func(project string) bool) (map[string]map[string]map[string]cost.Usage, map[string]map[string]cost.Usage, error) {
	snap, err := h.crs(ctx)
	if err != nil {
		return nil, nil, err
	}
	claims, _ := auth.ClaimsFromContext(ctx)
	envs := snap.envs
	svcs := map[string]map[string]map[string]cost.Usage{} // project → service → env
	for i := range envs {
		e := &envs[i]
		p := e.Spec.Project
		if !keep(p) || !claims.SeesEnvironment(p, e.Labels[kube.LabelEnv]) {
			continue
		}
		svc := strings.TrimPrefix(e.Spec.Service, p+"-")
		name := e.Labels[kube.LabelEnv]
		if name == "" {
			name = strings.TrimPrefix(e.Name, e.Spec.Service+"-")
		}
		if svcs[p] == nil {
			svcs[p] = map[string]map[string]cost.Usage{}
		}
		if svcs[p][svc] == nil {
			svcs[p][svc] = map[string]cost.Usage{}
		}
		svcs[p][svc][name] = svcs[p][svc][name].Add(cost.Env(&e.Spec))
	}
	list := snap.addons
	adds := map[string]map[string]cost.Usage{}
	for i := range list {
		a := &list[i]
		p := a.Labels[kube.LabelProject]
		if p == "" || !keep(p) || !claims.SeesEnvironment(p, a.Labels[kube.LabelEnv]) {
			continue
		}
		if adds[p] == nil {
			adds[p] = map[string]cost.Usage{}
		}
		adds[p][shortAddon(p, a.Name)] = cost.Addon(&a.Spec)
	}
	return svcs, adds, nil
}

// ProjectCost is GET /api/projects/{project}/cost.
func (h *ProjectsHandler) ProjectCost(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "no cluster connection")
		return
	}
	svcs, adds, err := h.projectUsage(ctx, func(p string) bool { return p == project })
	if err != nil {
		h.fail(w, "cost", err)
		return
	}
	rt := h.rates()
	out := projectCostResponse{Project: project, Rates: rt, Priced: rt.Priced(), Services: []costService{}, Addons: []costAddon{}, Note: costNote}
	var total cost.Usage
	for svc, envs := range svcs[project] {
		cs := costService{Service: svc, Envs: []costEnv{}}
		var sum cost.Usage
		for env, u := range envs {
			sum = sum.Add(u)
			cs.Envs = append(cs.Envs, costEnv{Env: env, Estimate: rt.Estimate(u)})
		}
		sort.Slice(cs.Envs, func(i, j int) bool {
			return envOrder(cs.Envs[i].Env) < envOrder(cs.Envs[j].Env) || (envOrder(cs.Envs[i].Env) == envOrder(cs.Envs[j].Env) && cs.Envs[i].Env < cs.Envs[j].Env)
		})
		cs.Estimate = rt.Estimate(sum)
		total = total.Add(sum)
		out.Services = append(out.Services, cs)
	}
	sort.Slice(out.Services, func(i, j int) bool { return out.Services[i].Service < out.Services[j].Service })
	for name, u := range adds[project] {
		out.Addons = append(out.Addons, costAddon{Addon: name, Estimate: rt.Estimate(u)})
		total = total.Add(u)
	}
	sort.Slice(out.Addons, func(i, j int) bool { return out.Addons[i].Addon < out.Addons[j].Addon })
	out.Total = rt.Estimate(total)
	writeJSON(w, http.StatusOK, out)
}

func envOrder(env string) int {
	switch {
	case env == "production":
		return 0
	case strings.HasPrefix(env, "preview-") || strings.HasPrefix(env, "pr-"):
		return 2
	}
	return 1
}

// FleetCost is GET /api/cost: the monthly figure of every project the
// caller can see, for the project cards.
func (h *ProjectsHandler) FleetCost(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	all, err := h.Svc.List(ctx)
	if err != nil {
		h.fail(w, "cost", err)
		return
	}
	visible, ok := h.filterProjectsForCaller(ctx, w, all)
	if !ok {
		return
	}
	rt := h.rates()
	out := fleetCostResponse{Rates: rt, Priced: rt.Priced(), Projects: []fleetCostProject{}, Note: costNote}
	if h.Kube == nil || len(visible) == 0 {
		writeJSON(w, http.StatusOK, out)
		return
	}
	keep := map[string]bool{}
	for _, p := range visible {
		keep[p.Name] = true
	}
	svcs, adds, err := h.projectUsage(ctx, func(p string) bool { return keep[p] })
	if err != nil {
		h.fail(w, "cost", err)
		return
	}
	for _, p := range visible {
		var u cost.Usage
		for _, envs := range svcs[p.Name] {
			for _, e := range envs {
				u = u.Add(e)
			}
		}
		for _, a := range adds[p.Name] {
			u = u.Add(a)
		}
		out.Projects = append(out.Projects, fleetCostProject{Project: p.Name, Estimate: rt.Estimate(u)})
	}
	sort.Slice(out.Projects, func(i, j int) bool { return out.Projects[i].Project < out.Projects[j].Project })
	writeJSON(w, http.StatusOK, out)
}

// planCost prices what a plan changes in production. Best effort: nil
// when the live state can't be read.
func (h *ProjectsHandler) planCost(ctx context.Context, ns string, f *spec.File, plan *spec.Plan) *cost.Plan {
	if h.Kube == nil {
		return nil
	}
	envs, err := h.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: f.Project})
	if err != nil {
		return nil
	}
	live := map[string]*kube.KusoEnvironmentSpec{}
	for i := range envs {
		e := &envs[i]
		if kube.IsProductionEnv(e) {
			live[strings.TrimPrefix(e.Spec.Service, f.Project+"-")] = &e.Spec
		}
	}
	addonList, err := h.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: f.Project})
	if err != nil {
		return nil
	}
	liveAddons := map[string]*kube.KusoAddonSpec{}
	for i := range addonList {
		a := &addonList[i]
		if a.Labels[kube.LabelProject] == f.Project && a.Labels[kube.LabelEnv] == "" {
			liveAddons[shortAddon(f.Project, a.Name)] = &a.Spec
		}
	}
	var changes []cost.Change
	seen := map[string]bool{}
	for _, s := range f.Services {
		seen[s.Name] = true
		before := cost.Env(live[s.Name])
		changes = append(changes, cost.Change{Resource: "service:" + s.Name, Before: before, After: h.plannedEnv(ctx, live[s.Name], s)})
	}
	for name, e := range live {
		if !seen[name] {
			c := cost.Change{Resource: "service:" + name, Before: cost.Env(e)}
			if !slices.Contains(plan.ServicesToDelete, name) {
				c.After = c.Before
			}
			changes = append(changes, c)
		}
	}
	seen = map[string]bool{}
	for _, a := range f.Addons {
		seen[a.Name] = true
		cur := liveAddons[a.Name]
		after := cost.Usage{}
		if a.External == nil && a.UseInstanceAddon == "" {
			size, storage, ha, kind := a.Size, a.StorageSize, a.HA, a.Kind
			res := a.Resources.Map()
			if cur != nil {
				res = cur.Resources
				if size == "" {
					size = cur.Size
				}
				if storage == "" {
					storage = cur.StorageSize
				}
			} else if size == "" {
				size = addons.DefaultSize(kind)
			}
			after = cost.AddonShape(kind, size, ha, storage, res)
		}
		changes = append(changes, cost.Change{Resource: "addon:" + a.Name, Before: cost.Addon(cur), After: after})
	}
	for name, a := range liveAddons {
		if !seen[name] {
			c := cost.Change{Resource: "addon:" + name, Before: cost.Addon(a)}
			if !slices.Contains(plan.AddonsToDelete, name) {
				c.After = c.Before
			}
			changes = append(changes, c)
		}
	}
	return h.rates().Plan(changes)
}

// plannedEnv is the production env's usage once s is applied. Size only
// applies when the service is created; scale and volumes always do.
func (h *ProjectsHandler) plannedEnv(ctx context.Context, cur *kube.KusoEnvironmentSpec, s spec.ServiceSpec) cost.Usage {
	next := kube.KusoEnvironmentSpec{}
	if cur != nil {
		next = *cur
	} else if h.DB != nil {
		var res map[string]any
		if s.Size != "" {
			res, _, _ = podsizes.ResourcesFor(ctx, h.DB, s.Size)
		} else {
			res, _ = podsizes.DefaultResources(ctx, h.DB)
		}
		next.Resources = res
	}
	if s.Resources != nil {
		next.Resources = s.Resources.Map()
	}
	if s.Scale != nil && s.Scale.Min != nil {
		n := *s.Scale.Min
		next.ReplicaCount, next.Autoscaling = &n, nil
	}
	if s.Volumes != nil || cur == nil {
		next.Volumes = nil
		for _, v := range s.Volumes {
			next.Volumes = append(next.Volumes, kube.KusoVolume{Name: v.Name, SizeGi: v.SizeGi})
		}
	}
	return cost.Env(&next)
}

// capacityResponse is GET /api/capacity: when disks and memory run out at
// the current rate of growth.
type capacityResponse struct {
	Volumes []capacityVolume `json:"volumes"`
	// Nodes is only filled for instance admins.
	Nodes []forecast.Node `json:"nodes"`
	Note  string          `json:"note"`
}

type capacityVolume struct {
	forecast.Volume
	// Addon is the short addon name; "" for kuso's own database.
	Text string `json:"text"`
}

// Capacity is GET /api/capacity[?project=]: forecasts of the database
// disks of the projects the caller can see, and (admins) every server's
// disk and memory.
func (h *ProjectsHandler) Capacity(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v, ok := h.needsViewer(ctx, w)
	if !ok {
		return
	}
	if p := r.URL.Query().Get("project"); p != "" {
		if !v.Admin && !v.Projects[p] {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		v.Admin, v.Projects = false, map[string]bool{p: true}
	}
	out := capacityResponse{Volumes: []capacityVolume{}, Nodes: []forecast.Node{},
		Note: "A straight line through the last 7 days of readings. Days are left out when growth is flat or the data is too short."}
	if h.DB == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	now := time.Now()
	vols, err := h.DB.ListVolumeUsageSince(ctx, now.Add(-forecast.Window))
	if err != nil {
		h.fail(w, "capacity", err)
		return
	}
	for _, f := range forecast.Volumes(vols, now) {
		if f.Addon == "" && !v.Admin || f.Addon != "" && !v.Admin && !v.Projects[f.Project] {
			continue
		}
		if f.Addon != "" {
			f.Addon = shortAddon(f.Project, f.Addon)
		}
		out.Volumes = append(out.Volumes, capacityVolume{Volume: f, Text: f.Text()})
	}
	if v.Admin && r.URL.Query().Get("project") == "" {
		metrics, err := h.DB.ListNodeMetricsSince(ctx, now.Add(-forecast.Window))
		if err != nil {
			h.fail(w, "capacity", err)
			return
		}
		out.Nodes = forecast.Nodes(metrics, now)
	}
	writeJSON(w, http.StatusOK, out)
}
