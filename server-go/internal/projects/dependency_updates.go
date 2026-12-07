package projects

import (
	"fmt"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/kube"
)

type DependencyUpdatesPatch = apiv1.DependencyUpdatesPatch

func validateDependencyUpdates(p *DependencyUpdatesPatch) error {
	if p == nil || p.Automerge == nil {
		return nil
	}
	switch *p.Automerge {
	case "", "minor", "all", "off":
		return nil
	}
	return fmt.Errorf("%w: automerge must be minor, all or off", ErrInvalid)
}

// applyDependencyUpdates clears first when asked, then merges the set
// fields, and returns nil when nothing is left so the CR stays free of an
// empty block.
func applyDependencyUpdates(cur *kube.KusoDependencyUpdates, p *DependencyUpdatesPatch) *kube.KusoDependencyUpdates {
	out := &kube.KusoDependencyUpdates{}
	if cur != nil && !p.Clear {
		c := *cur
		out = &c
	}
	if p.Enabled != nil {
		out.Enabled = p.Enabled
	}
	if p.Automerge != nil {
		out.Automerge = *p.Automerge
	}
	if out.Enabled == nil && out.Automerge == "" {
		return nil
	}
	return out
}
