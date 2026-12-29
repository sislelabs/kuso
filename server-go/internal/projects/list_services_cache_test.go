package projects

import (
	"kuso/server/internal/kube"
)

func names(svcs []kube.KusoService) []string {
	out := make([]string, len(svcs))
	for i := range svcs {
		out[i] = svcs[i].Name
	}
	return out
}
