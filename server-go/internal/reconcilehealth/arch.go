package reconcilehealth

import (
	"context"
	"fmt"
	"strings"

	"kuso/server/internal/placement"
)

func (s *Scanner) mixedArch(ctx context.Context) bool {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return false
	}
	nodes, err := s.Kube.ListNodesOrLive(ctx)
	return err == nil && len(placement.ClusterArchs(nodes)) > 1
}

func archUnpinnedIssue(ns string, envs []string) Issue {
	what := envs[0] + " isn't"
	if len(envs) > 1 {
		what = fmt.Sprintf("%d environments aren't", len(envs))
	}
	return Issue{
		Resource: envs[0], Namespace: ns, Type: "environment", Kind: KindArchUnpinned, Severity: SeverityWarning,
		Summary: what + " tied to the CPU type its image was built for; on a cluster with both amd64 and arm64 nodes its next pod may start on one that can't run it",
		Detail:  "Deployed before kuso recorded an image's architecture: " + strings.Join(envs, ", "),
		Fix:     "Deploy or restart each one: kuso service restart <project> <service> --env <environment>. Both record the architecture.",
	}
}
