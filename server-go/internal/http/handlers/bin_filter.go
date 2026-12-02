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

func describeNotInBin(d *projects.DescribeResponse) {
	if d != nil {
		d.Services = notInBin(d.Services)
		d.Environments = notInBin(d.Environments)
	}
}
