package projects

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// reclaimNotice is how long before an idle preview is removed its
// warning goes out.
const reclaimNotice = 24 * time.Hour

// idleGroup is one preview (all its services' envs): a PR's or a branch's.
type idleGroup struct {
	project, scope string
	envs           []*kube.KusoEnvironment
	lastPush       time.Time
	warnedAt       time.Time // zero = not warned since lastPush
}

// what names the preview for people.
func (g *idleGroup) what() string {
	if b := g.envs[0].Spec.Branch; kube.IsBranchEnv(g.envs[0]) && b != "" {
		return "branch " + b
	}
	if pr := g.envs[0].Spec.PullRequest; pr != nil && pr.Number > 0 {
		return "PR #" + strconv.Itoa(pr.Number)
	}
	return g.scope
}

func (g *idleGroup) names() []string {
	out := make([]string, 0, len(g.envs))
	for _, e := range g.envs {
		out = append(out, e.Name)
	}
	slices.Sort(out)
	return out
}

// reclaimTimes returns when an idle preview is warned and removed. The
// removal is never sooner than a full notice after the warning.
func reclaimTimes(lastPush, warnedAt time.Time, days int) (warnAt, removeAt time.Time) {
	idle := time.Duration(days) * 24 * time.Hour
	notice := min(reclaimNotice, idle/2)
	warnAt = lastPush.Add(idle - notice)
	removeAt = lastPush.Add(idle)
	if !warnedAt.IsZero() && warnedAt.Add(notice).After(removeAt) {
		removeAt = warnedAt.Add(notice)
	}
	return warnAt, removeAt
}

// SweepIdlePreviews removes previews and branch envs nothing was pushed to
// for their project's previews.reclaimAfterDays (default 7, 0 = off). A
// warning notification goes out a day before; the removal is the full env
// delete (DeleteEnvironment: clones, volumes, Secrets). The next push
// recreates the preview. An env that predates the last-push stamp starts
// its clock now, so an upgrade never removes anything right away.
// Returns how many previews were warned and removed.
func (s *Service) SweepIdlePreviews(ctx context.Context, now time.Time, onErr func(name string, err error)) (warned, reclaimed int) {
	fail := func(name string, err error) {
		if onErr != nil {
			onErr(name, err)
		}
	}
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		fail("projects", err)
		return 0, 0
	}
	now = now.UTC()
	for i := range projects {
		p := &projects[i]
		days := p.Spec.Previews.ReclaimDays()
		if days == 0 {
			continue
		}
		ns := p.Spec.Namespace
		if ns == "" {
			ns = s.Namespace
		}
		groups, err := s.idlePreviewGroups(ctx, ns, p.Name, now, fail)
		if err != nil {
			fail("project:"+p.Name, err)
			continue
		}
		for _, g := range groups {
			warnAt, removeAt := reclaimTimes(g.lastPush, g.warnedAt, days)
			info := notify.IdlePreview{Project: g.project, Env: g.scope, What: g.what(), Envs: g.names(), IdleDays: days, At: removeAt}
			switch {
			case g.warnedAt.IsZero() && !now.Before(warnAt):
				if s.Notify != nil {
					if err := s.Notify(notify.PreviewReclaimSoon(info)); err != nil {
						fail(g.scope, fmt.Errorf("reclaim warning not sent; retrying: %w", err))
						continue
					}
				}
				s.stampEnvs(ctx, ns, g.envs, func(e *kube.KusoEnvironment) {
					e.Annotations[kube.AnnReclaimWarnedAt] = now.Format(time.RFC3339)
				}, fail)
				warned++
			case !g.warnedAt.IsZero() && !now.Before(removeAt):
				removed := 0
				for _, e := range g.envs {
					// The listed resourceVersion: a push since the list
					// changed the env, so it stays and the next tick
					// reads its new last-push.
					err := s.deleteEnvironmentWith(ctx, g.project, e.Name, envDelete{resourceVersion: e.ResourceVersion})
					if apierrors.IsConflict(err) {
						break
					}
					if err != nil && !apierrors.IsNotFound(err) {
						fail(e.Name, fmt.Errorf("reclaim idle preview: %w", err))
						continue
					}
					removed++
				}
				if removed == 0 {
					continue
				}
				if s.Notify != nil {
					info.At = now
					_ = s.Notify(notify.PreviewReclaimed(info))
				}
				reclaimed++
			}
		}
	}
	return warned, reclaimed
}

// idlePreviewGroups groups project's live preview envs by preview, read
// with a live list (the result drives deletes). Envs without a last-push
// stamp get one now.
func (s *Service) idlePreviewGroups(ctx context.Context, ns, project string, now time.Time, fail func(string, error)) ([]*idleGroup, error) {
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, err
	}
	byScope := map[string]*idleGroup{}
	var order []string
	var unstamped []*kube.KusoEnvironment
	for i := range envs {
		e := &envs[i]
		scope := e.Labels[kube.LabelEnv]
		if e.Spec.Project != project || e.DeletionTimestamp != nil || !addons.IsPreviewEnv(e) || !strings.HasPrefix(scope, "preview-") {
			continue
		}
		g := byScope[scope]
		if g == nil {
			g = &idleGroup{project: project, scope: scope}
			byScope[scope] = g
			order = append(order, scope)
		}
		g.envs = append(g.envs, e)
		pushed, perr := time.Parse(time.RFC3339, e.Annotations[kube.AnnLastPushAt])
		if perr != nil {
			unstamped = append(unstamped, e)
			pushed = now
		}
		if pushed.After(g.lastPush) {
			g.lastPush = pushed
		}
	}
	s.stampEnvs(ctx, ns, unstamped, func(e *kube.KusoEnvironment) {
		e.Annotations[kube.AnnLastPushAt] = now.Format(time.RFC3339)
	}, fail)
	out := make([]*idleGroup, 0, len(order))
	for _, scope := range order {
		g := byScope[scope]
		for _, e := range g.envs {
			if w, err := time.Parse(time.RFC3339, e.Annotations[kube.AnnReclaimWarnedAt]); err == nil && !w.Before(g.lastPush) && w.After(g.warnedAt) {
				g.warnedAt = w
			}
		}
		out = append(out, g)
	}
	return out, nil
}

// stampEnvs writes annotations onto envs. Metadata only: the env's pods
// are not touched.
func (s *Service) stampEnvs(ctx context.Context, ns string, envs []*kube.KusoEnvironment, mutate func(*kube.KusoEnvironment), fail func(string, error)) {
	for _, e := range envs {
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, e.Name, func(cur *kube.KusoEnvironment) error {
			if cur.Annotations == nil {
				cur.Annotations = map[string]string{}
			}
			mutate(cur)
			return nil
		}); err != nil && !apierrors.IsNotFound(err) {
			fail(e.Name, fmt.Errorf("stamp: %w", err))
		}
	}
}
