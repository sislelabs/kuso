package addons

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// ErrReferenced: variables still take their value from the addon.
var ErrReferenced = errors.New("still referenced")

// AnnDeleteForced, on an addon in the bin, says its delete was asked for
// although variables reference it, so its purge doesn't refuse again.
const AnnDeleteForced = kube.LabelPrefix + "delete-forced"

// CheckUnreferenced returns ErrReferenced, naming who, when a variable of a
// service, environment or cron still reads the addon's conn Secret by key
// (${{ name.KEY }}). Such a reference isn't optional: once the Secret is gone,
// the next pod doesn't start. A copy goes with its environment, so its
// references never count, and neither do those of anything in the bin.
func (s *Service) CheckUnreferenced(ctx context.Context, project, name string) error {
	ns, fqn := s.nsFor(ctx, project), addonCRName(project, name)
	cr, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return err
	case shouldDropInstanceDB(cr.Labels) || cr.Annotations[AnnDeleteForced] != "":
		return nil
	}
	users, err := s.connReferences(ctx, ns, project, connSecretName(fqn))
	if err != nil {
		return fmt.Errorf("look for references to addon %s: %w", ShortName(project, fqn), err)
	}
	if len(users) == 0 {
		return nil
	}
	return fmt.Errorf("%w: addon %s is used by %s. Change or remove those variables first, or force the delete: their next pods then fail to start",
		ErrReferenced, ShortName(project, fqn), strings.Join(users, ", "))
}

// connReferences names the services, environments and crons of project with a
// variable read from conn, each with those variables. One that only inherits
// the service's variable isn't listed again.
func (s *Service) connReferences(ctx context.Context, ns, project, conn string) ([]string, error) {
	sel := map[string]string{kube.LabelProject: project}
	svcs, err := s.Kube.ListKusoServicesLive(ctx, ns, sel)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, sel)
	if err != nil {
		return nil, err
	}
	crons, err := s.Kube.ListKusoCronsLive(ctx, ns, sel)
	if err != nil {
		return nil, err
	}
	var out []string
	inherited, binned := map[string][]string{}, map[string]bool{}
	add := func(what, service string, vars []string) {
		vars = slices.DeleteFunc(vars, func(v string) bool { return slices.Contains(inherited[service], v) })
		if len(vars) > 0 && !binned[service] {
			out = append(out, fmt.Sprintf("%s (%s)", what, strings.Join(vars, ", ")))
		}
	}
	for i := range svcs {
		v := &svcs[i]
		if kube.InBin(v.Annotations) {
			binned[v.Name] = true
			continue
		}
		vars := varsReading(v.Spec.EnvVars, conn)
		add("service "+strings.TrimPrefix(v.Name, project+"-"), v.Name, slices.Clone(vars))
		inherited[v.Name] = vars
	}
	for i := range envs {
		if e := &envs[i]; !kube.InBin(e.Annotations) {
			add("environment "+strings.TrimPrefix(e.Name, project+"-"), e.Spec.Service, varsReading(e.Spec.EnvVars, conn))
		}
	}
	for i := range crons {
		c := &crons[i]
		if kube.InBin(c.Annotations) {
			continue
		}
		var vars []string
		for _, e := range c.Spec.Env {
			if secretRefName(e.ValueFrom) == conn {
				vars = append(vars, e.Name)
			}
		}
		add("cron "+strings.TrimPrefix(c.Name, project+"-"), c.Spec.Service, vars)
	}
	return out, nil
}

func varsReading(vars []kube.KusoEnvVar, conn string) []string {
	var out []string
	for _, v := range vars {
		if secretRefName(v.ValueFrom) == conn {
			out = append(out, v.Name)
		}
	}
	return out
}

func secretRefName(valueFrom map[string]any) string {
	ref, _ := valueFrom["secretKeyRef"].(map[string]any)
	name, _ := ref["name"].(string)
	return name
}
