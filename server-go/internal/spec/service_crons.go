package spec

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
)

// ServiceCronSpec is a scheduled command on the service's own image. Plans
// name it "<service>/<cron>".
type ServiceCronSpec struct {
	Name     string   `yaml:"name"`
	Schedule string   `yaml:"schedule"`
	Command  []string `yaml:"command"`
	Suspend  bool     `yaml:"suspend,omitempty"`
	// PinImage freezes the image instead of following the service's builds.
	PinImage bool `yaml:"pinImage,omitempty"`
	// Left out = keep (new crons: Forbid, and a limit from the schedule).
	ConcurrencyPolicy     string `yaml:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds int    `yaml:"activeDeadlineSeconds,omitempty"`
	// Left out = keep (new crons: 300).
	StartingDeadlineSeconds int `yaml:"startingDeadlineSeconds,omitempty"`
}

func parseServiceCrons(s ServiceSpec) error {
	if s.Crons == nil {
		return nil
	}
	seen := map[string]bool{}
	for i, c := range *s.Crons {
		at := fmt.Sprintf("service %s: cron %s", s.Name, c.Name)
		switch {
		case c.Name == "" || strings.Contains(c.Name, "/"):
			return fmt.Errorf("%w: service %s: every cron needs a name (without /)", ErrInvalid, s.Name)
		case seen[c.Name]:
			return fmt.Errorf("%w: %s is listed twice", ErrInvalid, at)
		case len(c.Command) == 0:
			return fmt.Errorf("%w: %s needs a command", ErrInvalid, at)
		case !slices.Contains([]string{"", "Allow", "Forbid", "Replace"}, c.ConcurrencyPolicy):
			return fmt.Errorf("%w: %s: concurrencyPolicy must be Allow, Forbid or Replace", ErrInvalid, at)
		case c.ActiveDeadlineSeconds < 0:
			return fmt.Errorf("%w: %s: activeDeadlineSeconds can't be negative", ErrInvalid, at)
		case c.StartingDeadlineSeconds < 0:
			return fmt.Errorf("%w: %s: startingDeadlineSeconds can't be negative", ErrInvalid, at)
		}
		schedule, err := crons.NormalizeSchedule(c.Schedule)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrInvalid, at, err)
		}
		(*s.Crons)[i].Schedule = schedule
		seen[c.Name] = true
	}
	return nil
}

func serviceCronKey(service, name string) string { return service + "/" + name }

// serviceCronShort is a service cron's own name.
func serviceCronShort(c *kube.KusoCron) string {
	if n := c.Labels["kuso.sislelabs.com/cron"]; n != "" {
		return n
	}
	return strings.TrimPrefix(c.Name, c.Spec.Service+"-")
}

func isServiceCron(c *kube.KusoCron) bool { return c.Spec.Kind == "" || c.Spec.Kind == "service" }

func exportServiceCron(c *kube.KusoCron) ServiceCronSpec {
	out := ServiceCronSpec{
		Name: serviceCronShort(c), Schedule: c.Spec.Schedule, Command: c.Spec.Command,
		Suspend: c.Spec.Suspend, PinImage: c.Spec.PinImage, ActiveDeadlineSeconds: c.Spec.ActiveDeadlineSeconds,
		StartingDeadlineSeconds: c.Spec.StartingDeadlineSeconds,
	}
	if c.Spec.ConcurrencyPolicy != "Forbid" {
		out.ConcurrencyPolicy = c.Spec.ConcurrencyPolicy
	}
	return out
}

func diffServiceCron(live, want ServiceCronSpec) []FieldChange {
	var out []FieldChange
	cmp := func(field, from, to string) {
		if from != to {
			out = append(out, FieldChange{Field: field, From: orNone(from), To: orNone(to)})
		}
	}
	cmp("schedule", live.Schedule, want.Schedule)
	if !slices.Equal(live.Command, want.Command) {
		cmp("command", renderCommand(live.Command), newValue(renderCommand(live.Command), renderCommand(want.Command)))
	}
	cmp("suspend", fmt.Sprint(live.Suspend), fmt.Sprint(want.Suspend))
	cmp("pinImage", fmt.Sprint(live.PinImage), fmt.Sprint(want.PinImage))
	if want.ConcurrencyPolicy != "" {
		livePolicy := live.ConcurrencyPolicy
		if livePolicy == "" {
			livePolicy = "Forbid"
		}
		cmp("concurrencyPolicy", livePolicy, want.ConcurrencyPolicy)
	}
	if want.ActiveDeadlineSeconds != 0 {
		cmp("activeDeadlineSeconds", fmt.Sprint(live.ActiveDeadlineSeconds), fmt.Sprint(want.ActiveDeadlineSeconds))
	}
	if want.StartingDeadlineSeconds != 0 {
		cmp("startingDeadlineSeconds", fmt.Sprint(live.StartingDeadlineSeconds), fmt.Sprint(want.StartingDeadlineSeconds))
	}
	return out
}

// planServiceCrons diffs the crons of services that list them. A service
// that doesn't keeps its crons.
func planServiceCrons(f *File, live []kube.KusoCron, plan *Plan) {
	listed := map[string]map[string]ServiceCronSpec{}
	for _, s := range f.Services {
		if s.Crons == nil {
			continue
		}
		m := map[string]ServiceCronSpec{}
		for _, c := range *s.Crons {
			m[c.Name] = c
		}
		listed[s.Name] = m
	}
	found := map[string]bool{}
	for i := range live {
		c := &live[i]
		if c.Spec.Project != f.Project || !isServiceCron(c) {
			continue
		}
		svc := shortName(f.Project, c.Spec.Service)
		want, ok := listed[svc]
		if !ok {
			continue
		}
		name := serviceCronShort(c)
		key := serviceCronKey(svc, name)
		found[key] = true
		w, keep := want[name]
		if !keep {
			plan.CronsToDelete = append(plan.CronsToDelete, key)
			continue
		}
		cur := exportServiceCron(c)
		w.Command = keepCronCommand(w.Command, cur.Command)
		fields := diffServiceCron(cur, w)
		if len(fields) == 0 {
			plan.CronsUnchanged = append(plan.CronsUnchanged, key)
			continue
		}
		plan.CronsToUpdate = append(plan.CronsToUpdate, key)
		plan.Changes = append(plan.Changes, ResourceChange{Resource: "cron:" + key, Fields: fields})
		if !slices.Equal(cur.Command, w.Command) {
			plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + svc, Fields: []string{"crons." + name + ".command"}})
		}
	}
	for svc, want := range listed {
		for name := range want {
			if key := serviceCronKey(svc, name); !found[key] {
				plan.CronsToCreate = append(plan.CronsToCreate, key)
				plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + svc, Fields: []string{"crons." + name}})
			}
		}
	}
}

// desiredServiceCrons is the file's service crons by plan key.
func desiredServiceCrons(f *File) map[string]ServiceCronSpec {
	out := map[string]ServiceCronSpec{}
	for _, s := range f.Services {
		if s.Crons == nil {
			continue
		}
		for _, c := range *s.Crons {
			out[serviceCronKey(s.Name, c.Name)] = c
		}
	}
	return out
}

func serviceCronCreateReq(c ServiceCronSpec) crons.CreateCronRequest {
	return crons.CreateCronRequest{
		Name: c.Name, Schedule: c.Schedule, Command: c.Command, Suspend: c.Suspend, PinImage: c.PinImage,
		ConcurrencyPolicy: c.ConcurrencyPolicy, ActiveDeadlineSeconds: c.ActiveDeadlineSeconds,
		StartingDeadlineSeconds: c.StartingDeadlineSeconds,
	}
}

func serviceCronUpdateReq(c ServiceCronSpec) crons.UpdateCronRequest {
	req := crons.UpdateCronRequest{Schedule: &c.Schedule, Command: c.Command, Suspend: &c.Suspend, PinImage: &c.PinImage}
	if c.ConcurrencyPolicy != "" {
		req.ConcurrencyPolicy = &c.ConcurrencyPolicy
	}
	if c.ActiveDeadlineSeconds != 0 {
		req.ActiveDeadlineSeconds = &c.ActiveDeadlineSeconds
	}
	if c.StartingDeadlineSeconds != 0 {
		req.StartingDeadlineSeconds = &c.StartingDeadlineSeconds
	}
	return req
}

// exportServiceCrons lists the crons of one service.
func exportServiceCrons(project, service string, live []kube.KusoCron) *[]ServiceCronSpec {
	var out []ServiceCronSpec
	for i := range live {
		c := &live[i]
		if c.Spec.Project == project && isServiceCron(c) && shortName(project, c.Spec.Service) == service {
			out = append(out, exportServiceCron(c))
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return &out
}
