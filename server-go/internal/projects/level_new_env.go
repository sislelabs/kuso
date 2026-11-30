package projects

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"

	"kuso/server/internal/kube"
)

// levelNewEnv brings a just-created env up to its service. The env was built
// from a service read earlier, sometimes before seconds of provisioning, and
// a save or addon change in between only reached the envs that existed then.
// from is that read, conns the project's addon conns at that time (nil skips
// the addon check). A failure is owed to the repair loop, not returned: the
// env exists.
func (s *Service) levelNewEnv(ctx context.Context, ns, project, service string, env *kube.KusoEnvironment, from kube.KusoServiceSpec, conns []string) {
	mu := s.lockService(project, service)
	defer mu.Unlock()
	live, err := s.Kube.GetKusoService(ctx, ns, env.Spec.Service)
	if err != nil {
		slog.WarnContext(ctx, "new env: re-read its service", "env", env.Name, "err", err)
		return
	}
	if !reflect.DeepEqual(live.Spec, from) {
		slog.InfoContext(ctx, "new env: its service changed meanwhile, applying", "env", env.Name)
		owed := &pendingPropagation{ID: uuid.NewString(), At: time.Now().UTC(), Envs: []string{env.Name}}
		owed.Fields = allChangedFields()
		if _, err := s.writeEnvs(ctx, ns, project, service, live, owed.changed(), changedFields{}, owed); err != nil {
			slog.WarnContext(ctx, "new env: apply its service's newer spec", "env", env.Name, "err", err)
			s.owePropagation(ctx, ns, live.Name, owed.changed(), readPropagation(live), owed.Envs)
		}
	}
	if conns == nil || s.RefreshEnvAddons == nil {
		return
	}
	now, err := s.addonConnsLive(ctx, ns, project)
	if err != nil {
		slog.WarnContext(ctx, "new env: re-list addons", "env", env.Name, "err", err)
		return
	}
	if !slices.Equal(now, conns) {
		if err := s.RefreshEnvAddons(ctx, project, env.Labels[labelEnv]); err != nil {
			slog.WarnContext(ctx, "new env: apply addons added or removed meanwhile", "env", env.Name, "err", err)
		}
	}
}

// addonConnsLive is the project's own addon conns from the apiserver, sorted.
func (s *Service) addonConnsLive(ctx context.Context, ns, project string) ([]string, error) {
	all, err := s.Kube.ListKusoAddonsLive(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, err
	}
	conns := []string{}
	for i := range all {
		if all[i].Labels[labelEnv] == "" && all[i].DeletionTimestamp == nil {
			conns = append(conns, all[i].Name+"-conn")
		}
	}
	slices.Sort(conns)
	return conns, nil
}

func allChangedFields() []string {
	var out []string
	t := reflect.TypeFor[changedFields]()
	for i := range t.NumField() {
		if t.Field(i).Type.Kind() == reflect.Bool {
			out = append(out, t.Field(i).Name)
		}
	}
	return out
}
