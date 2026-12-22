package spec

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// DependencyUpdatesSpec sets how kuso handles dependency update PRs, on the
// project or on one service. Present, it is written whole; a left out key is
// inherited.
type DependencyUpdatesSpec struct {
	Enabled   *bool  `yaml:"enabled,omitempty"`
	Automerge string `yaml:"automerge,omitempty"`
}

func (d *DependencyUpdatesSpec) patch() *projects.DependencyUpdatesPatch {
	if d == nil {
		return nil
	}
	return &projects.DependencyUpdatesPatch{Clear: true, Enabled: d.Enabled, Automerge: new(d.Automerge)}
}

func (d *DependencyUpdatesSpec) kube() *kube.KusoDependencyUpdates {
	if d == nil || *d == (DependencyUpdatesSpec{}) {
		return nil
	}
	return &kube.KusoDependencyUpdates{Enabled: d.Enabled, Automerge: d.Automerge}
}

func exportDependencyUpdates(d *kube.KusoDependencyUpdates) *DependencyUpdatesSpec {
	if d == nil {
		return nil
	}
	return &DependencyUpdatesSpec{Enabled: d.Enabled, Automerge: d.Automerge}
}

// ProjectQuotaSpec mirrors kube.KusoProjectQuota.
type ProjectQuotaSpec struct {
	Enabled                 *bool  `yaml:"enabled,omitempty"`
	CPU                     string `yaml:"cpu,omitempty"`
	Memory                  string `yaml:"memory,omitempty"`
	Pods                    string `yaml:"pods,omitempty"`
	PVCs                    string `yaml:"pvcs,omitempty"`
	Services                string `yaml:"services,omitempty"`
	DefaultPodCPURequest    string `yaml:"defaultPodCPURequest,omitempty"`
	DefaultPodMemoryRequest string `yaml:"defaultPodMemoryRequest,omitempty"`
	DefaultPodCPULimit      string `yaml:"defaultPodCPULimit,omitempty"`
	DefaultPodMemoryLimit   string `yaml:"defaultPodMemoryLimit,omitempty"`
}

// exportProject fills the project settings a file carries.
func (f *File) exportProject(s kube.KusoProjectSpec) {
	f.Description = s.Description
	f.BaseDomain = s.BaseDomain
	f.DependencyUpdates = exportDependencyUpdates(s.DependencyUpdates)
	if s.AlwaysOn {
		f.AlwaysOn = new(true)
	}
	if s.IncidentMonitoring {
		f.IncidentMonitoring = new(true)
	}
	if s.Placement != nil {
		f.Placement = exportPlacement(s.Placement)
	}
	if s.Quota != nil {
		f.Quota = new(ProjectQuotaSpec(*s.Quota))
	}
	if s.Uptime != nil && s.Uptime.Disabled {
		f.Uptime = &ProjectUptimeSpec{Disabled: true}
	}
	f.RequestLimits = requestLimitsSpec(s.RequestLimits)
	if pv := s.Previews; pv != nil && (pv.SkipDrafts || pv.RequireLabel != "" || pv.BranchEnvsOn() || pv.ReclaimAfterDays != nil) {
		f.Previews = &ProjectPreviewsSpec{SkipDrafts: pv.SkipDrafts, RequireLabel: pv.RequireLabel, ReclaimAfterDays: pv.ReclaimAfterDays}
		if pv.BranchEnvsOn() {
			f.Previews.BranchEnvs = &BranchEnvsSpec{Pattern: pv.BranchEnvs.Pattern, TTL: pv.BranchEnvs.TTL, Max: pv.BranchEnvs.Max}
		}
	}
}

// projectSetting is one project setting a file carries, next to its live
// value.
type projectSetting struct {
	FieldChange
	// admin: only an instance admin may change it.
	admin bool
	req   projects.UpdateProjectRequest
}

func (s projectSetting) changed() bool { return s.From != s.To }

// projectSettings lists what f says about the project, one request each so
// that a refused one doesn't hold back the others.
func projectSettings(f *File, live kube.KusoProjectSpec) []projectSetting {
	var out []projectSetting
	add := func(field, from, to string, req projects.UpdateProjectRequest) *projectSetting {
		out = append(out, projectSetting{FieldChange: FieldChange{Field: field, From: from, To: to}, req: req})
		return &out[len(out)-1]
	}
	if v := strings.TrimSpace(f.BaseDomain); v != "" {
		// Every generated host moves with it, and gets a new certificate.
		add("baseDomain", orNone(live.BaseDomain), v, projects.UpdateProjectRequest{BaseDomain: &v}).Destructive = live.BaseDomain != ""
	}
	if f.Description != "" {
		add("description", orNone(live.Description), f.Description, projects.UpdateProjectRequest{Description: &f.Description})
	}
	if f.Uptime != nil {
		off := live.Uptime != nil && live.Uptime.Disabled
		add("uptime", renderUptime(kube.KusoServiceUptime{Disabled: off}), renderUptime(kube.KusoServiceUptime{Disabled: f.Uptime.Disabled}),
			projects.UpdateProjectRequest{Uptime: &projects.UpdateUptimeSpec{Disabled: new(f.Uptime.Disabled)}})
	}
	if p := f.Previews; p != nil {
		var cur kube.KusoPreviewsSpec
		if l := live.Previews; l != nil {
			cur = kube.KusoPreviewsSpec{SkipDrafts: l.SkipDrafts, RequireLabel: l.RequireLabel, BranchEnvs: l.BranchEnvs, ReclaimAfterDays: l.ReclaimAfterDays}
		}
		want := cur
		want.SkipDrafts, want.RequireLabel = p.SkipDrafts, strings.TrimSpace(p.RequireLabel)
		pv := &projects.UpdateProjectPreviewsSpec{
			SkipDrafts: new(p.SkipDrafts), RequireLabel: new(p.RequireLabel), ReclaimAfterDays: p.ReclaimAfterDays,
		}
		if b := p.BranchEnvs; b != nil {
			pv.BranchEnvs = &projects.BranchEnvsRequest{Pattern: b.Pattern, TTL: b.TTL, Max: b.Max}
			want.BranchEnvs = nil
			if pattern := strings.TrimSpace(b.Pattern); pattern != "" {
				want.BranchEnvs = &kube.KusoBranchEnvsSpec{Pattern: pattern, TTL: strings.TrimSpace(b.TTL), Max: b.Max}
			}
		}
		if p.ReclaimAfterDays != nil {
			want.ReclaimAfterDays = p.ReclaimAfterDays
		}
		add("previews", renderJSON(cur), renderJSON(want), projects.UpdateProjectRequest{Previews: pv})
	}
	if r := f.RequestLimits; r != nil {
		var cur kube.KusoRequestLimits
		if live.RequestLimits != nil {
			cur = *live.RequestLimits
		}
		add("requestLimits", renderRequestLimits(cur), renderRequestLimits(kube.KusoRequestLimits(*r)), projects.UpdateProjectRequest{RequestLimits: r.patch()})
	}
	if d := f.DependencyUpdates; d != nil {
		add("dependencyUpdates", renderJSON(live.DependencyUpdates), renderJSON(d.kube()), projects.UpdateProjectRequest{DependencyUpdates: d.patch()})
	}
	if f.AlwaysOn != nil {
		add("alwaysOn", fmt.Sprint(live.AlwaysOn), fmt.Sprint(*f.AlwaysOn), projects.UpdateProjectRequest{AlwaysOn: f.AlwaysOn})
	}
	if f.IncidentMonitoring != nil {
		add("incidentMonitoring", fmt.Sprint(live.IncidentMonitoring), fmt.Sprint(*f.IncidentMonitoring), projects.UpdateProjectRequest{IncidentMonitoring: f.IncidentMonitoring})
	}
	if p := f.Placement; p != nil {
		want := &kube.KusoPlacement{Labels: p.Labels, Nodes: p.Nodes}
		show := func(p *kube.KusoPlacement) string {
			if p == nil || len(p.Labels)+len(p.Nodes) == 0 {
				return "(any node)"
			}
			return renderPlacement(p)
		}
		add("placement", show(live.Placement), show(want), projects.UpdateProjectRequest{Placement: (*apiv1.Placement)(want)})
	}
	if q := f.Quota; q != nil {
		want := kube.KusoProjectQuota(*q)
		show := func(q *kube.KusoProjectQuota) string {
			if q == nil || *q == (kube.KusoProjectQuota{}) {
				return "(kuso defaults)"
			}
			return renderJSON(q)
		}
		add("quota", show(live.Quota), show(&want), projects.UpdateProjectRequest{Quota: (*apiv1.ProjectQuota)(&want)}).admin = true
	}
	return out
}

func (r *Reconciler) planProject(ctx context.Context, plan *Plan, f *File) error {
	live, err := r.Projects.Get(ctx, f.Project)
	if err != nil {
		return fmt.Errorf("get project: %w", err)
	}
	plan.project = []projectSetting{}
	resource := "project:" + f.Project
	var fields []FieldChange
	for _, s := range projectSettings(f, live.Spec) {
		if !s.changed() {
			continue
		}
		if err := r.Projects.CheckUpdate(ctx, f.Project, s.req); err != nil {
			plan.Errors = append(plan.Errors, StepError{Resource: resource, Op: "update", Message: err.Error()})
		}
		plan.project = append(plan.project, s)
		fields = append(fields, s.FieldChange)
		if s.admin {
			plan.AdminChanges = append(plan.AdminChanges, ExecChange{Resource: resource, Fields: []string{s.Field}})
		}
	}
	if len(fields) > 0 {
		plan.Changes = append(plan.Changes, ResourceChange{Resource: resource, Fields: fields})
	}
	return nil
}

// HoldBaseDomain takes a base domain change out of the plan and reports it as
// not applied. It returns whether there was one.
func (p *Plan) HoldBaseDomain() bool {
	n := len(p.project)
	p.project = slices.DeleteFunc(p.project, func(s projectSetting) bool { return s.Field == "baseDomain" })
	if len(p.project) == n {
		return false
	}
	for i := range p.Changes {
		c := &p.Changes[i]
		if !strings.HasPrefix(c.Resource, "project:") {
			continue
		}
		at := slices.IndexFunc(c.Fields, func(f FieldChange) bool { return f.Field == "baseDomain" })
		held := ResourceChange{Resource: c.Resource, Fields: []FieldChange{c.Fields[at]}, NotApplied: true}
		if len(c.Fields) == 1 {
			*c = held
			break
		}
		c.Fields = slices.Delete(slices.Clone(c.Fields), at, at+1)
		p.Changes = append(p.Changes, held)
		break
	}
	return true
}
