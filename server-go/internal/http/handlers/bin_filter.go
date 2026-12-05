package handlers

import (
	"slices"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// notInBin drops what the recycle bin holds from a list the API shows.
func notInBin[T any, P interface {
	*T
	GetAnnotations() map[string]string
}](in []T) []T {
	return slices.DeleteFunc(in, func(v T) bool { return kube.InBin(P(&v).GetAnnotations()) })
}

// describeNotInBin also drops the environments of a service in the bin:
// the bin marks the service's CR, not its environments.
func describeNotInBin(d *projects.DescribeResponse) {
	if d == nil {
		return
	}
	binned := map[string]bool{}
	for i := range d.Services {
		if kube.InBin(d.Services[i].Annotations) {
			binned[d.Services[i].Name] = true
		}
	}
	d.Services = notInBin(d.Services)
	d.Environments = slices.DeleteFunc(notInBin(d.Environments), func(e kube.KusoEnvironment) bool { return binned[e.Spec.Service] })
}
