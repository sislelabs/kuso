package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

// ServiceCopy is a service's copy in an environment, and the addons that
// nothing uses once the copy is gone.
type ServiceCopy struct {
	Environment string   `json:"name"`
	Service     string   `json:"service"`
	Addons      []string `json:"databases"`
}

// HasCopiesError refuses to delete a service whose copies in other
// environments would go with it.
type HasCopiesError struct {
	Project, Service string
	Copies           []ServiceCopy
}

func (e *HasCopiesError) Error() string {
	envs := make([]string, len(e.Copies))
	var addons []string
	for i, c := range e.Copies {
		envs[i] = c.Environment
		addons = append(addons, c.Addons...)
	}
	word := "environment"
	if len(envs) > 1 {
		word += "s"
	}
	also := ""
	if len(addons) > 0 {
		also = fmt.Sprintf(", and the addons only that environment uses, with their data (%s)", strings.Join(addons, ", "))
		if len(envs) > 1 {
			also = strings.Replace(also, "that environment uses", "those environments use", 1)
		}
	}
	return fmt.Sprintf("deleting %s also deletes it from the %s %s%s; to do that: kuso service delete %s %s --with-environments (withEnvironments=true in the API)",
		e.Service, strings.Join(envs, ", "), word, also, e.Project, e.Service)
}

// TakesAddons reports whether addons, with their data, go too.
func (e *HasCopiesError) TakesAddons() bool {
	return slices.ContainsFunc(e.Copies, func(c ServiceCopy) bool { return len(c.Addons) > 0 })
}

func (e *HasCopiesError) Is(target error) bool { return target == ErrConflict }

// CheckNoCopies returns a *HasCopiesError when deleting service would take
// its copies in other environments along. toBin leaves out the copies the
// recycle bin holds already: that delete doesn't touch them.
func (s *Service) CheckNoCopies(ctx context.Context, project, service string, toBin bool) error {
	copies, err := s.EnvGroupCopies(ctx, project, service)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	refusal := &HasCopiesError{Project: project, Service: kube.ServiceShort(project, service)}
	for i := range copies {
		if toBin && kube.InBin(copies[i].Annotations) {
			continue
		}
		c := ServiceCopy{Environment: copies[i].Labels[kube.LabelEnv], Service: kube.ServiceShort(project, copies[i].Name), Addons: []string{}}
		left, err := s.EnvScopeAddons(ctx, project, copies[i].Name+"-production")
		if err != nil && !kube.IsNotFoundOrNotOwned(err) {
			return fmt.Errorf("list the addons of %s: %w", c.Environment, err)
		}
		for j := range left {
			c.Addons = append(c.Addons, kube.ServiceShort(project, left[j].Name))
		}
		refusal.Copies = append(refusal.Copies, c)
	}
	if len(refusal.Copies) == 0 {
		return nil
	}
	slices.SortFunc(refusal.Copies, func(a, b ServiceCopy) int { return strings.Compare(a.Environment, b.Environment) })
	return refusal
}
