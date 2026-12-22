package spec

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// Plan is PlanFor plus the checks Apply's writes go through, run without
// writing, so a dry run refuses what the apply would.
func (r *Reconciler) Plan(ctx context.Context, k *kube.Client, namespace string, f *File) (*Plan, error) {
	plan, err := PlanFor(ctx, k, namespace, f)
	if err != nil {
		return nil, err
	}
	r.check(ctx, plan, f)
	return plan, nil
}

func (r *Reconciler) check(ctx context.Context, plan *Plan, f *File) {
	known := map[string]bool{}
	for _, e := range plan.Errors {
		known[e.Resource] = true
	}
	add := func(resource, op string, err error) {
		if err != nil && !known[resource] {
			plan.Errors = append(plan.Errors, StepError{Resource: resource, Op: op, Message: err.Error()})
		}
	}

	for _, req := range projectUpdateReqs(f) {
		add("project:"+f.Project, "update", projects.CheckProjectUpdate(req))
	}

	for _, a := range f.Addons {
		switch {
		case slices.Contains(plan.AddonsToCreate, a.Name):
			var backup *addons.UpdateAddonRequest
			if a.Backup != nil {
				backup = new(addonBackupUpdateReq(a))
			}
			add("addon:"+a.Name, "create", r.Addons.CheckAdd(ctx, f.Project, addonCreateReq(a), backup))
		case slices.Contains(plan.AddonsToUpdate, a.Name):
			_, err := r.Addons.PreviewUpdate(ctx, f.Project, a.Name, plan.addonPatch[a.Name])
			add("addon:"+a.Name, "update", err)
		}
	}

	for _, s := range f.Services {
		resource := "service:" + s.Name
		create := slices.Contains(plan.ServicesToCreate, s.Name)
		envVars := mapToEnvVars(s.Env)
		if create || plan.svcEnvChanged[s.Name] {
			if err := projects.CheckEnvVars(envVars); err != nil {
				add(resource, "env", err)
				plan.badRefs[s.Name] = append(plan.badRefs[s.Name], err.Error())
			}
		}
		if create {
			// The variables are checked above and by the ref checker: a ref may
			// name an addon this same apply creates.
			req := serviceCreateReq(s)
			req.EnvVars = nil
			add(resource, "create", r.Projects.CheckService(ctx, f.Project, req))
		} else if req := plan.svcPatch[s.Name]; !patchIsEmpty(req) {
			add(resource, "update", r.Projects.CheckPatch(ctx, f.Project, s.Name, req))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(f.Environments)) {
		services := f.Environments[name].Services
		for _, svc := range slices.Sorted(maps.Keys(services)) {
			add("environment:"+name, "update", projects.CheckEnvVars(mapToEnvVars(services[svc].Env)))
		}
	}

	for _, c := range f.Crons {
		switch {
		case slices.Contains(plan.CronsToCreate, c.Name):
			add("cron:"+c.Name, "create", r.Crons.CheckAddProject(ctx, f.Project, cronCreateReq(c)))
		case slices.Contains(plan.CronsToUpdate, c.Name):
			add("cron:"+c.Name, "update", r.Crons.CheckUpdateProject(ctx, f.Project, c.Name, cronUpdateReq(c)))
		}
	}
	svcCrons := desiredServiceCrons(f)
	for _, key := range plan.CronsToCreate {
		if svc, _, ok := strings.Cut(key, "/"); ok {
			add("cron:"+key, "create", r.Crons.CheckAdd(ctx, f.Project, svc, serviceCronCreateReq(svcCrons[key])))
		}
	}
	sort.SliceStable(plan.Errors, func(i, j int) bool { return plan.Errors[i].Resource < plan.Errors[j].Resource })
}
