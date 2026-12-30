package projects

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

// ServiceReferences lists what else in the project holds an address of
// service, or of a copy an env group made of it: a delete takes those along.
// References are stored resolved (varrefs.go), so they keep the dead address
// once the service is gone. What is in the recycle bin doesn't count.
func (s *Service) ServiceReferences(ctx context.Context, project, service string) ([]RenameRef, error) {
	service = kube.ServiceShort(project, service)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	sel := map[string]string{labelProject: project}
	svcs, err := s.Kube.ListKusoServicesLive(ctx, ns, sel)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	at := slices.IndexFunc(svcs, func(v kube.KusoService) bool { return v.Name == serviceCRName(project, service) })
	if at < 0 {
		return nil, nil
	}
	// Short names of what goes, and of what no longer reads anything.
	going, quiet := map[string]bool{service: true}, map[string]bool{service: true}
	for i := range svcs {
		short := shortServiceName(project, svcs[i].Name)
		if kube.IsEnvGroupCopyOf(&svcs[i], &svcs[at]) {
			going[short], quiet[short] = true, true
		} else if kube.InBin(svcs[i].Annotations) {
			quiet[short] = true
		}
	}
	// The addresses of each, found the way a rename finds them.
	var hosts []renameHosts
	for short := range going {
		r := &rename{s: s, ns: ns, project: project, oldN: short, newN: short, baseDomain: proj.Spec.BaseDomain}
		h, err := r.movedHosts(ctx)
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	reading := func(vars []kube.KusoEnvVar) []string {
		var names []string
		for _, h := range hosts {
			_, hit := h.vars(vars)
			names = append(names, hit...)
		}
		slices.Sort(names)
		return slices.Compact(names)
	}
	out := []RenameRef{}
	add := func(kind, name string, vars []string) {
		if len(vars) > 0 {
			out = append(out, RenameRef{Kind: kind, Name: name, Vars: vars})
		}
	}
	inherited := map[string][]string{}
	for i := range svcs {
		short := shortServiceName(project, svcs[i].Name)
		if quiet[short] {
			continue
		}
		inherited[short] = reading(svcs[i].Spec.EnvVars)
		add("service", short, inherited[short])
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, sel)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	for i := range envs {
		e := &envs[i]
		owner := e.Labels[labelService]
		if quiet[owner] || kube.InBin(e.Annotations) {
			continue
		}
		// One that only has its service's variable isn't named again.
		vars := slices.DeleteFunc(reading(e.Spec.EnvVars), func(v string) bool { return slices.Contains(inherited[owner], v) })
		add("environment", strings.TrimPrefix(e.Name, project+"-"), vars)
	}
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		c := &crons[i]
		if kube.InBin(c.Annotations) || quiet[shortServiceName(project, c.Spec.Service)] {
			continue
		}
		if slices.ContainsFunc(hosts, func(h renameHosts) bool { _, hit := h.value(c.Spec.URL); return hit }) {
			add("cron", strings.TrimPrefix(c.Name, project+"-"), []string{"url"})
		}
	}
	return out, nil
}

// ReferencesNote says in one line who still points at a deleted service; ""
// when nobody does.
func ReferencesNote(refs []RenameRef) string {
	if len(refs) == 0 {
		return ""
	}
	parts := make([]string, len(refs))
	for i, r := range refs {
		parts[i] = fmt.Sprintf("%s %s (%s)", r.Kind, r.Name, strings.Join(r.Vars, ", "))
	}
	return "Still using its address: " + strings.Join(parts, ", ") + ". Those values are not changed."
}
