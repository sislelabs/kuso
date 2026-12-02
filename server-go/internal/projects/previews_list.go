package projects

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// BranchEnvsRequest is previews.branchEnvs as a request sets it; see
// kube.KusoBranchEnvsSpec.
type BranchEnvsRequest struct {
	Pattern string `json:"pattern"`
	TTL     string `json:"ttl,omitempty"`
	Max     int    `json:"max,omitempty"`
}

// validateBranchEnvs checks previews.branchEnvs. A blank pattern turns the
// feature off (nil).
func validateBranchEnvs(in *BranchEnvsRequest) (*kube.KusoBranchEnvsSpec, error) {
	if in == nil || strings.TrimSpace(in.Pattern) == "" {
		return nil, nil
	}
	out := &kube.KusoBranchEnvsSpec{Pattern: strings.TrimSpace(in.Pattern), TTL: strings.TrimSpace(in.TTL), Max: in.Max}
	if len(out.Pattern) > 100 || strings.IndexFunc(out.Pattern, unicode.IsSpace) >= 0 {
		return nil, fmt.Errorf("%w: previews.branchEnvs.pattern must be one branch pattern such as agent/* (no spaces, at most 100 characters)", ErrInvalid)
	}
	if out.TTL != "" {
		d, err := time.ParseDuration(out.TTL)
		if err != nil || d < time.Hour || d > 90*24*time.Hour {
			return nil, fmt.Errorf("%w: previews.branchEnvs.ttl %q must be a duration between 1h and 2160h, such as 72h", ErrInvalid, out.TTL)
		}
	}
	if out.Max < 0 || out.Max > 100 {
		return nil, fmt.Errorf("%w: previews.branchEnvs.max must be between 0 (the default of %d) and 100", ErrInvalid, kube.DefaultBranchEnvMax)
	}
	return out, nil
}

func validateReclaimDays(days *int) (*int, error) {
	if days == nil {
		return nil, nil
	}
	if *days < 0 || *days > 365 {
		return nil, fmt.Errorf("%w: previews.reclaimAfterDays must be between 0 (keep idle previews) and 365", ErrInvalid)
	}
	v := *days
	return &v, nil
}

// ListPreviews lists the project's PR previews and branch envs, one entry
// per preview with each service's address, and when the TTL or the idle
// reclaim removes it.
func (s *Service) ListPreviews(ctx context.Context, project string) ([]apiv1.Preview, error) {
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.listEnvsForProject(ctx, project)
	if err != nil {
		return nil, err
	}
	days := proj.Spec.Previews.ReclaimDays()
	byName := map[string]*apiv1.Preview{}
	lastPush := map[string]time.Time{}
	warned := map[string]time.Time{}
	for i := range envs {
		e := &envs[i]
		name := e.Labels[kube.LabelEnv]
		if !addons.IsPreviewEnv(e) || !strings.HasPrefix(name, "preview-") || e.DeletionTimestamp != nil {
			continue
		}
		p := byName[name]
		if p == nil {
			p = &apiv1.Preview{Name: name, Kind: "pull-request", Branch: e.Spec.Branch}
			if kube.IsBranchEnv(e) {
				p.Kind = "branch"
			} else if e.Spec.PullRequest != nil {
				p.PullRequest = e.Spec.PullRequest.Number
			}
			byName[name] = p
		}
		svc := strings.TrimPrefix(e.Spec.Service, project+"-")
		ps := apiv1.PreviewService{Service: svc, Env: e.Name}
		if e.Spec.Host != "" {
			ps.URL = "https://" + e.Spec.Host
		}
		p.Services = append(p.Services, ps)
		if e.Spec.TTL != nil && e.Spec.TTL.ExpiresAt > p.ExpiresAt {
			p.ExpiresAt = e.Spec.TTL.ExpiresAt
		}
		if t, err := time.Parse(time.RFC3339, e.Annotations[kube.AnnLastPushAt]); err == nil && t.After(lastPush[name]) {
			lastPush[name] = t
		}
		if t, err := time.Parse(time.RFC3339, e.Annotations[kube.AnnReclaimWarnedAt]); err == nil && t.After(warned[name]) {
			warned[name] = t
		}
	}
	out := make([]apiv1.Preview, 0, len(byName))
	for name, p := range byName {
		if t := lastPush[name]; !t.IsZero() {
			p.LastPushAt = t.Format(time.RFC3339)
			if days > 0 {
				w := warned[name]
				if w.Before(t) {
					w = time.Time{}
				}
				_, at := reclaimTimes(t, w, days)
				p.ReclaimAt = at.Format(time.RFC3339)
			}
		}
		sort.Slice(p.Services, func(i, j int) bool { return p.Services[i].Service < p.Services[j].Service })
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
