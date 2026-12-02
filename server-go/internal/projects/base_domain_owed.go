package projects

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"kuso/server/internal/kube"
)

// annBaseDomainOwed, on a project: the earlier base domains ("" is the
// cluster default) whose hosts some env still carries because a change
// failed to reach it, as a JSON list.
const annBaseDomainOwed = "kuso.sislelabs.com/base-domain-owed"

func owedBaseDomains(p *kube.KusoProject) []string {
	var out []string
	if raw := p.Annotations[annBaseDomainOwed]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// levelBaseDomain moves the hosts of every env still on one of from to the
// project's base domain to, and records on the project what is still owed.
func (s *Service) levelBaseDomain(ctx context.Context, project string, from []string, to string) error {
	var left []string
	var errs []error
	tried := []string{}
	for _, f := range from {
		if f == to || slices.Contains(tried, f) {
			continue
		}
		tried = append(tried, f)
		if err := s.propagateBaseDomain(ctx, project, f, to); err != nil {
			left = append(left, f)
			errs = append(errs, err)
		}
	}
	_, err := s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, project, func(p *kube.KusoProject) error {
		cur := owedBaseDomains(p)
		next := slices.DeleteFunc(slices.Clone(cur), func(f string) bool { return f == p.Spec.BaseDomain || slices.Contains(tried, f) })
		for _, f := range left {
			if f != p.Spec.BaseDomain && !slices.Contains(next, f) {
				next = append(next, f)
			}
		}
		if slices.Equal(cur, next) {
			return kube.ErrAbortRetry
		}
		if len(next) == 0 {
			delete(p.Annotations, annBaseDomainOwed)
			return nil
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[annBaseDomainOwed] = string(raw)
		return nil
	})
	if err != nil && !errors.Is(err, kube.ErrAbortRetry) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// repairBaseDomains retries what levelBaseDomain left owed.
func (s *Service) repairBaseDomains(ctx context.Context) {
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		slog.WarnContext(ctx, "base domain repair: list projects", "err", err)
		return
	}
	for i := range projects {
		p := &projects[i]
		from := owedBaseDomains(p)
		if len(from) == 0 || kube.ProjectDeleting(p) {
			continue
		}
		if err := s.levelBaseDomain(ctx, p.Name, from, p.Spec.BaseDomain); err != nil {
			slog.WarnContext(ctx, "base domain repair: envs still carry an old host", "project", p.Name, "from", from, "err", err)
		}
	}
}
