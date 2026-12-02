package projects

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

// ProductionAddons reports, by CR name, the project's addons production
// uses: a production (or unlabelled) environment, or a cron of no
// environment in particular, mounts one of the addon's Secrets or has a
// value naming its host.
func (s *Service) ProductionAddons(ctx context.Context, project string) (map[string]bool, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	addons, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}

	out := map[string]bool{}
	var values []string
	read := s.secretReader(ctx, ns, project)
	visit := func(env *kube.KusoEnvironment) error {
		if !isProductionEnv(env) {
			return nil
		}
		addEnvAddonCRs(out, env)
		vals, _, err := podEnvValues(project, env, read)
		if err != nil {
			return err
		}
		for _, v := range vals {
			values = append(values, v.Value)
		}
		return nil
	}
	for i := range envs {
		if envs[i].Spec.Project != "" && envs[i].Spec.Project != project {
			continue
		}
		if err := visit(&envs[i]); err != nil {
			return nil, err
		}
	}
	for i := range crons {
		if crons[i].Spec.Project != project {
			continue
		}
		if err := visit(cronAsEnv(&crons[i])); err != nil {
			return nil, err
		}
	}

	for i := range addons {
		name := addons[i].Name
		if out[name] {
			continue
		}
		host := addonHostRE(name)
		out[name] = slices.ContainsFunc(values, func(v string) bool {
			return strings.Contains(v, name) && host.MatchString(v)
		})
	}
	return out, nil
}

// cronAsEnv is the environment a cron runs with, for what it mounts.
func cronAsEnv(c *kube.KusoCron) *kube.KusoEnvironment {
	e := &kube.KusoEnvironment{}
	e.Labels = map[string]string{labelEnv: c.Spec.EnvScope}
	e.Spec.Project = c.Spec.Project
	e.Spec.EnvFromSecrets = c.Spec.EnvFromSecrets
	for _, v := range c.Spec.Env {
		e.Spec.EnvVars = append(e.Spec.EnvVars, kube.KusoEnvVar{Name: v.Name, Value: v.Value, ValueFrom: v.ValueFrom})
	}
	return e
}

// addonHostRE matches a host of the addon: its Service, one its chart
// derives from it, or one of its pods.
func addonHostRE(cr string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9-])` + regexp.QuoteMeta(cr) + `(-(rw|ro|r|pooler|sentinel|primary|cluster|headless|[0-9]+))?([^A-Za-z0-9-]|$)`)
}
