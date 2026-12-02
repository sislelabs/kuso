package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
	"kuso/server/internal/safego"
)

// Owed mounts: the record that a project's envs still lag its addons, the
// addon side of projects' propagation-pending marker. Adding or deleting an
// addon rewrites every env of the project, which can outlast the request and
// the server. The marker is written to the project before the addon changes,
// cleared once every env is level, and replayed by a leader loop until then.

const annMountsPending = kube.AnnotationAddonMountsPending

// mountsBudget bounds one pass over a project's envs. A thousand env writes
// are paced over about half a minute.
const mountsBudget = 5 * time.Minute

type pendingMounts struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts,omitempty"`
	// Unsubscribe names deleted addons (short) services may still list.
	Unsubscribe []string `json:"unsubscribe,omitempty"`
	// Added names new addons (short) that environments with addons of their
	// own may still lack a copy of.
	Added []string `json:"added,omitempty"`
	// carried: it also names what an earlier change still owes.
	carried bool
}

func readPendingMounts(p *kube.KusoProject) *pendingMounts {
	var m pendingMounts
	if raw := p.Annotations[annMountsPending]; raw == "" || json.Unmarshal([]byte(raw), &m) != nil || m.ID == "" {
		return nil
	}
	return &m
}

func (m *pendingMounts) nextTry() time.Time {
	return m.At.Add(min(30*time.Second<<min(m.Attempts, 5), 15*time.Minute))
}

// oweMounts records that project's envs are about to lag its addons. nil for
// a project that has no CR.
func (s *Service) oweMounts(ctx context.Context, project string, unsubscribe ...string) (*pendingMounts, error) {
	return s.owe(ctx, project, pendingMounts{Unsubscribe: unsubscribe})
}

func (s *Service) owe(ctx context.Context, project string, more pendingMounts) (*pendingMounts, error) {
	m := &pendingMounts{ID: uuid.NewString(), At: time.Now().UTC()}
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		m.carried = false
		m.Unsubscribe, m.Added = more.Unsubscribe, more.Added
		if cur := readPendingMounts(p); cur != nil {
			m.Unsubscribe = append(slices.Clone(m.Unsubscribe), cur.Unsubscribe...)
			m.Added = append(slices.Clone(m.Added), cur.Added...)
			m.carried = len(cur.Unsubscribe)+len(cur.Added) > 0
		}
		return m.store(p)
	})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("record owed addon mounts: %w", err)
	}
	return m, nil
}

func (m *pendingMounts) store(p *kube.KusoProject) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	p.Annotations[annMountsPending] = string(raw)
	return nil
}

// updateMounts changes the marker if it is still m.
func (s *Service) updateMounts(ctx context.Context, project string, m *pendingMounts, change func(*kube.KusoProject) error) {
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		if cur := readPendingMounts(p); cur == nil || cur.ID != m.ID {
			return kube.ErrAbortRetry
		}
		return change(p)
	})
	if err != nil && !errors.Is(err, kube.ErrAbortRetry) && !apierrors.IsNotFound(err) {
		slog.WarnContext(ctx, "addon mounts: update the marker; the repair loop will", "project", project, "err", err)
	}
}

func (s *Service) clearMounts(ctx context.Context, project string, m *pendingMounts) {
	s.updateMounts(ctx, project, m, func(p *kube.KusoProject) error {
		delete(p.Annotations, annMountsPending)
		return nil
	})
}

// settleMounts runs level, which brings the project's envs level with its
// addons, and clears m. It outlives ctx: a request that ends first gets
// ErrEnvRefresh and the work goes on.
func (s *Service) settleMounts(ctx context.Context, project string, m *pendingMounts, level func(context.Context) error) error {
	done := make(chan error, 1)
	safego.Go(nil, "addon-mounts", func() {
		err := errors.New("stopped")
		defer func() {
			done <- err
			if s.mountsSettled != nil {
				s.mountsSettled()
			}
		}()
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mountsBudget)
		defer cancel()
		if err = level(wctx); err == nil {
			if m == nil || !m.carried {
				s.clearMounts(wctx, project, m)
			}
		} else if ctx.Err() != nil {
			slog.WarnContext(wctx, "addon mounts: envs still lag the project's addons; the repair loop will retry", "project", project, "err", err)
		}
	})
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%w (kuso keeps retrying in the background): %w", ErrEnvRefresh, err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: the project's environments are still being updated; kuso finishes that in the background", ErrEnvRefresh)
	}
}

const mountsRepairInterval = 30 * time.Second

// RunMountsRepair replays owed mounts until ctx ends. Leader-only.
func (s *Service) RunMountsRepair(ctx context.Context) {
	t := time.NewTicker(mountsRepairInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.repairMounts(ctx, time.Now())
		}
	}
}

func (s *Service) repairMounts(ctx context.Context, now time.Time) {
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		slog.WarnContext(ctx, "addon mounts repair: list projects", "err", err)
		return
	}
	for i := range projects {
		p := &projects[i]
		m := readPendingMounts(p)
		if m == nil || kube.ProjectDeleting(p) || now.Before(m.nextTry()) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, mountsBudget)
		err := s.levelMounts(rctx, p.Name, m)
		cancel()
		if err != nil {
			slog.WarnContext(ctx, "addon mounts repair: envs still lag the project's addons", "project", p.Name, "attempts", m.Attempts, "err", err)
			s.updateMounts(ctx, p.Name, m, func(p *kube.KusoProject) error {
				next := *m
				next.At, next.Attempts = time.Now().UTC(), m.Attempts+1
				return next.store(p)
			})
			continue
		}
		s.clearMounts(ctx, p.Name, m)
		slog.InfoContext(ctx, "addon mounts repair: envs brought level", "project", p.Name)
	}
}

// levelMounts unsubscribes what still lists a deleted addon, unless it exists
// again, takes the steps of Add for a new one, and refreshes every env of the
// project.
func (s *Service) levelMounts(ctx context.Context, project string, m *pendingMounts) error {
	var errs []error
	ns := s.nsFor(ctx, project)
	for _, short := range m.Unsubscribe {
		a, err := s.Kube.GetKusoAddon(ctx, ns, addonCRName(project, short))
		switch {
		case err == nil && a.DeletionTimestamp == nil:
			continue
		case err != nil && !apierrors.IsNotFound(err):
			errs = append(errs, err)
			continue
		}
		errs = append(errs, s.unsubscribeFromAddon(ctx, ns, project, short))
	}
	for _, short := range m.Added {
		a, err := s.Kube.GetKusoAddon(ctx, ns, addonCRName(project, short))
		if apierrors.IsNotFound(err) {
			continue
		}
		if err == nil && a.AutoMounts() && a.DeletionTimestamp == nil {
			if a, err = s.holdIfRaced(ctx, ns, project, a); err == nil {
				err = s.cloneForOwnEnvs(ctx, ns, project, a)
			}
		}
		if err != nil {
			// Not mounted before it is known where it belongs.
			return errors.Join(append(errs, err)...)
		}
	}
	return errors.Join(append(errs, s.RefreshEnvSecrets(ctx, project))...)
}

// sameAddons reports whether two reads of a project's addons wire its envs
// alike. Status and resourceVersion change under a running operator.
func sameAddons(a, b []kube.KusoAddon) bool {
	byName := func(l []kube.KusoAddon) []kube.KusoAddon {
		return slices.SortedFunc(slices.Values(l), func(x, y kube.KusoAddon) int { return strings.Compare(x.Name, y.Name) })
	}
	return slices.EqualFunc(byName(a), byName(b), func(x, y kube.KusoAddon) bool {
		return x.Name == y.Name && (x.DeletionTimestamp == nil) == (y.DeletionTimestamp == nil) &&
			reflect.DeepEqual(x.Labels, y.Labels) && reflect.DeepEqual(x.Annotations, y.Annotations) && reflect.DeepEqual(x.Spec, y.Spec)
	})
}
