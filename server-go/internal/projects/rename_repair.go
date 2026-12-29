package projects

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

const renameRepairInterval = time.Minute

// RunRenameRepair takes up renames whose server died or lost the apiserver
// before it could finish or undo them, until ctx ends: one past the switch
// is finished, one before it is undone. Leader-only.
func (s *Service) RunRenameRepair(ctx context.Context) {
	t := time.NewTicker(renameRepairInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.repairRenames(ctx)
		}
	}
}

func (s *Service) renameClaimHeld(ctx context.Context, svc *kube.KusoService) bool {
	at, err := time.Parse(time.RFC3339, svc.Annotations[annRenameClaim])
	return err == nil && time.Since(at) < renameClaimTTL && !addonop.ProcessGone(ctx, s.Kube.Clientset, svc.Annotations[annRenameClaimBy])
}

func (s *Service) repairRenames(ctx context.Context) {
	projs, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		slog.WarnContext(ctx, "rename repair: list projects", "err", err)
		return
	}
	for i := range projs {
		p := &projs[i]
		if kube.ProjectDeleting(p) {
			continue
		}
		ns, err := s.namespaceFor(ctx, p.Name)
		if err != nil {
			continue
		}
		svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: p.Name})
		if err != nil {
			slog.WarnContext(ctx, "rename repair: list services", "project", p.Name, "err", err)
			continue
		}
		for j := range svcs {
			if err := s.repairHistory(ctx, ns, p.Name, &svcs[j]); err != nil {
				slog.WarnContext(ctx, "rename repair: history", "project", p.Name, "service", svcs[j].Name, "err", err)
			}
			if svcs[j].Annotations[annRenamedFrom] == "" || svcs[j].DeletionTimestamp != nil || s.renameClaimHeld(ctx, &svcs[j]) {
				continue
			}
			if err := s.repairRename(ctx, ns, p.Name, &svcs[j]); err != nil {
				slog.WarnContext(ctx, "rename repair", "project", p.Name, "service", svcs[j].Name, "err", err)
			}
		}
		if err := s.repairStrandedCopies(ctx, ns, p.Name, svcs); err != nil {
			slog.WarnContext(ctx, "rename repair: environment copies", "project", p.Name, "err", err)
		}
	}
}

func (s *Service) repairRename(ctx context.Context, ns, project string, target *kube.KusoService) error {
	ctx, cancel := context.WithTimeout(ctx, renameBudget)
	defer cancel()
	from, to := target.Annotations[annRenamedFrom], shortServiceName(project, target.Name)
	old, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, from))
	switch {
	case apierrors.IsNotFound(err):
		// Finished except for the markers, and maybe the history.
		if err := s.moveHistory(ctx, project, from, target, time.Now()); err != nil {
			return err
		}
		seen := target.ResourceVersion
		_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, target.Name, func(c *kube.KusoService) error {
			if c.ResourceVersion != seen {
				return fmt.Errorf("%w: %s changed", ErrConflict, c.Name)
			}
			return dropRenameMarkers(c)
		})
		return err
	case err != nil:
		return err
	case old.CreationTimestamp.After(target.CreationTimestamp.Time):
		// The copy is made while the original is there, so this is another
		// service that took the name: the rename was finished long ago.
		_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, target.Name, dropRenameMarkers)
		return err
	case old.Annotations[kube.AnnotationRenamedTo] == to:
		res, err := s.RenameService(ctx, project, from, to)
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "rename repair: finished a rename another server started", "project", project, "from", from, "to", to, "updated", res.References.Updated, "stillOldAddress", res.References.Remaining)
		return nil
	}
	if err := s.undoRename(ctx, ns, project, from, to); err != nil {
		return err
	}
	slog.InfoContext(ctx, "rename repair: undid a rename that stopped before the switch", "project", project, "from", from, "to", to)
	return nil
}

// undoRename removes the copy a rename that never switched left under to.
func (s *Service) undoRename(ctx context.Context, ns, project, from, to string) error {
	names := []string{from, to}
	slices.Sort(names)
	for _, n := range names {
		defer s.lockService(project, n).Unlock()
	}
	r := &rename{s: s, ns: ns, project: project, oldN: from, newN: to, otherSecrets: map[string]string{}}
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		if short := shortServiceName(project, svcs[i].Name); short != from && short != to {
			r.otherSecrets[kube.ServiceSecretName(project, short)] = short
		}
	}
	st, err := r.read(ctx)
	if err != nil {
		return err
	}
	if st.svc.Annotations[kube.AnnotationRenamedTo] == to {
		return fmt.Errorf("%w: %s was switched meanwhile", ErrConflict, from)
	}
	// Taking the claim over keeps a rename asked for meanwhile off it.
	if err := r.claim(ctx, st); err != nil {
		return err
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelService: to})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	for i := range envs {
		if slices.ContainsFunc(envs[i].OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == r.target.UID }) {
			r.madeEnvs = append(r.madeEnvs, envs[i].ObjectMeta)
		}
	}
	if s.Kube.Clientset != nil {
		for _, name := range r.renamedSecrets(st) {
			sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read secret %s: %w", name, err)
			}
			// Nothing but the copy uses this name: a service made there later
			// would mount it. One another service has made since is its own.
			if r.otherSecrets[name] != "" || (sec.Labels[labelService] != "" && sec.Labels[labelService] != to) {
				continue
			}
			if owner := sec.Labels[labelProject]; owner == "" || owner == project {
				r.madeSecrets = append(r.madeSecrets, sec.ObjectMeta)
			}
		}
	}
	if !r.undo(ctx) {
		return fmt.Errorf("%w: part of the copy under %s is left; next pass tries again", ErrConflict, to)
	}
	return nil
}
