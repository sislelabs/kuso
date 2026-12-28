package trash

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// Sweep moves what was created while its project, service or env group was
// being deleted into the same bin item: the create passed the check that
// refuses changes to deleted things just before the delete marked them, and
// what it made would go on running in a project nobody can see.
func (s *Service) Sweep(ctx context.Context) {
	items, err := s.DB.ListTrash(ctx, "")
	if err != nil {
		s.logger().Warn("trash: list items to sweep", "err", err)
		return
	}
	for i := range items {
		if err := s.sweepItem(ctx, &items[i]); err != nil {
			s.logger().Warn("trash: stop what was created during a delete; retrying next round",
				"kind", items[i].Kind, "project", items[i].Project, "name", items[i].Name, "err", err)
		}
	}
}

func (s *Service) sweepItem(ctx context.Context, it *db.TrashItem) error {
	if it.Claimed {
		return nil
	}
	if strays, err := (&mover{s: s, it: it}).strays(ctx); err != nil || len(strays) == 0 {
		return err
	}
	ctx, unlock, err := s.claim(ctx, it)
	if err != nil {
		return err
	}
	defer unlock()
	defer func() { _ = s.DB.ReleaseTrashItem(context.WithoutCancel(ctx), it.ID) }()
	m := &mover{s: s, it: it, changes: it.Changes}
	strays, err := m.strays(ctx)
	if err != nil {
		return err
	}
	for _, st := range strays {
		if err := st.stop(ctx); err != nil {
			return fmt.Errorf("%s: %w", st.name, err)
		}
		s.logger().Info("trash: moved an object created during the delete into the bin with its parent",
			"object", st.name, "kind", it.Kind, "project", it.Project, "name", it.Name)
	}
	return nil
}

type stray struct {
	name string
	stop func(ctx context.Context) error
}

// strays lists what runs under the item's object though that is in the bin.
// None when the object isn't there under this item.
func (m *mover) strays(ctx context.Context) ([]stray, error) {
	it, k := m.it, m.s.Kube
	sel := map[string]string{kube.LabelProject: it.Project}
	var source *kube.KusoService // of a service item
	switch it.Kind {
	case KindProject:
		p, err := k.GetKusoProject(ctx, m.s.Namespace, it.Project)
		if err != nil || p.Annotations[kube.AnnInBin] != it.ID {
			return nil, notMissing(err)
		}
	case KindService:
		svc, err := k.GetKusoService(ctx, it.Namespace, kube.ServiceFQN(it.Project, it.Name))
		if err != nil || svc.Annotations[kube.AnnInBin] != it.ID {
			return nil, notMissing(err)
		}
		source = svc
	case KindEnvGroup:
	default:
		return nil, nil
	}

	var out []stray
	svcs, err := k.ListKusoServicesLive(ctx, it.Namespace, sel)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	copied := func(svc *kube.KusoService) bool { return source != nil && kube.IsEnvGroupCopyOf(svc, source) }
	envs, err := k.ListKusoEnvironmentsLive(ctx, it.Namespace, sel)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	inGroup := func(labels map[string]string) bool {
		return it.Kind == KindEnvGroup && labels[kube.LabelEnv] == it.Name
	}
	if it.Kind == KindEnvGroup {
		binned := false
		for i := range envs {
			binned = binned || inGroup(envs[i].Labels) && envs[i].Annotations[kube.AnnInBin] == it.ID
		}
		if !binned {
			return nil, nil
		}
	}

	ours := map[string]bool{}
	for i := range svcs {
		v := &svcs[i]
		switch {
		case v.Spec.Project != it.Project:
		case v.Annotations[kube.AnnInBin] == it.ID:
			ours[v.Name] = true
		case !kube.InBin(v.Annotations) && (it.Kind == KindProject || copied(v) || inGroup(v.Labels)):
			out = append(out, stray{v.Name, func(ctx context.Context) error { return m.service(ctx, v.Name) }})
		}
	}
	for i := range envs {
		e := &envs[i]
		if e.Spec.Project == it.Project && !kube.InBin(e.Annotations) && !e.Spec.Stopped && (ours[e.Spec.Service] || inGroup(e.Labels)) {
			out = append(out, stray{e.Name, func(ctx context.Context) error {
				return m.stop(ctx, kube.GVREnvironments, KindEnvironment, e.Name, "stopped")
			}})
		}
	}
	crons, err := k.ListKusoCronsLive(ctx, it.Namespace, sel)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	for i := range crons {
		c := &crons[i]
		if c.Spec.Project == it.Project && !kube.InBin(c.Annotations) && (it.Kind == KindProject && c.Spec.Service == "" || ours[c.Spec.Service]) {
			out = append(out, stray{c.Name, func(ctx context.Context) error {
				return m.stop(ctx, kube.GVRCrons, kindCron, c.Name, "suspend")
			}})
		}
	}
	if it.Kind == KindService {
		return out, nil
	}
	list, err := k.ListKusoAddonsLive(ctx, it.Namespace, sel)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	for i := range list {
		a := &list[i]
		if !kube.InBin(a.Annotations) && (it.Kind == KindProject || inGroup(a.Labels)) {
			out = append(out, stray{a.Name, func(ctx context.Context) error {
				return m.stop(ctx, kube.GVRAddons, KindAddon, a.Name, "stopped")
			}})
		}
	}
	return out, nil
}

func notMissing(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
