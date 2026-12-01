package addons

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// ErrPurge: data that was to be removed is still there. Nothing else was done.
var ErrPurge = errors.New("data not removed")

// ErrPurgeIncomplete: the addon is gone, its data is not.
var ErrPurgeIncomplete = errors.New("data not fully removed")

// purgeRetainedAddonData is DeleteWith(PurgeData) for an addon whose CR is
// already gone: a plain delete kept its data PVCs and conn/root Secrets,
// and Add refuses the name until they go (BLOB-R7). With no CR to check
// ownership against, the kept Secrets' project label decides: CRName
// tolerates pre-qualified names, so "foo" + "bar-pg" and "foo-bar" + "pg"
// resolve to the same fqn.
func (s *Service) purgeRetainedAddonData(ctx context.Context, ns, project, fqn string) error {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return ErrNotFound
	}
	ctx, done, err := s.beginOp(ctx, ns, fqn, addonop.Purge, addonop.StartTTL)
	if err != nil {
		return err
	}
	defer done()
	if _, err := s.Kube.GetKusoAddon(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: addon %s was created meanwhile", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("read addon: %w", err)
	}
	pvcs, err := s.retainedPVCsForAddon(ctx, ns, fqn)
	if err != nil {
		return err
	}
	var seen, owned bool
	var conn *corev1.Secret
	for _, name := range []string{connSecretName(fqn), fqn + s3RootSuffix} {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		seen = true
		if conn == nil && name == connSecretName(fqn) {
			conn = sec
			if rec := readRecord(sec); rec != nil && rec.Spec.Project == project {
				owned = true // a tenant's conn Secret carries no project label
			}
		}
		switch sec.Labels[kube.LabelProject] {
		case project:
			owned = true
		case "":
		default:
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, fqn)
		}
	}
	if len(pvcs) == 0 && !seen {
		return fmt.Errorf("%w: addon %s/%s (no retained data either)", ErrNotFound, project, ShortName(project, fqn))
	}
	if !owned {
		return fmt.Errorf("%w: retained data of %s (%v) carries no project label, so kuso can't tell it is %s's; review it with `kuso health` and remove it with `kuso health orphans delete`", ErrConflict, fqn, pvcs, project)
	}
	if conn != nil {
		if err := s.dropRetainedDatabase(ctx, ns, project, fqn, conn); err != nil {
			return err
		}
	}
	if err := s.purgeNativeData(ctx, ns, fqn); err != nil {
		return fmt.Errorf("%w: part of the data is still there; purge it again: %w", ErrPurge, err)
	}
	return nil
}

// dropRetainedDatabase drops what a deleted instance-shared addon kept on its
// shared server. Nothing to do for another addon's conn Secret.
func (s *Service) dropRetainedDatabase(ctx context.Context, ns, project, fqn string, conn *corev1.Secret) error {
	rec := readRecord(conn)
	if rec == nil {
		if conn.Labels[instanceSharedLabel] == "true" {
			return fmt.Errorf("%w: the data of %s is database %s on a shared server, and kuso did not record which server; add the addon again and delete it with its data", ErrConflict, fqn, conn.Data["POSTGRES_DB"])
		}
		return nil
	}
	cr := &kube.KusoAddon{Spec: rec.Spec}
	cr.Name = fqn
	if err := s.DropInstanceDatabase(ctx, ns, project, cr); err != nil {
		return fmt.Errorf("%w: the database of %s on the shared server could not be dropped: %w", ErrPurge, fqn, err)
	}
	return nil
}

// PurgeRetainedDatabases removes the databases that addons of the project,
// deleted earlier with their data kept, still have on shared servers.
func (s *Service) PurgeRetainedDatabases(ctx context.Context, ns, project string) error {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	secs, err := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: instanceSharedLabel + "=true"})
	if err != nil {
		return fmt.Errorf("list kept connection secrets: %w", err)
	}
	var errs []error
	for i := range secs.Items {
		sec := &secs.Items[i]
		fqn, isConn := strings.CutSuffix(sec.Name, connSecretName(""))
		rec := readRecord(sec)
		if !isConn || rec == nil || rec.Spec.Project != project {
			continue
		}
		if err := s.dropRetainedDatabase(ctx, ns, project, fqn, sec); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := s.deleteCloneConnSecret(ctx, ns, fqn); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
