package projects

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A host check against the envs EnvsOverlapping returns says what one against
// the whole cluster says.
func TestEnvsOverlappingKeepsEveryConflict(t *testing.T) {
	t.Parallel()
	labels := []string{"a", "b", "web", "*"}
	zones := []string{"example.com", "EXAMPLE.com", "api.example.com", "other.org"}
	r := rand.New(rand.NewPCG(1, 2))
	host := func() string { return labels[r.IntN(len(labels))] + "." + zones[r.IntN(len(zones))] }
	exact := func() string {
		for {
			if h := host(); h[0] != '*' {
				return h
			}
		}
	}
	for range 60 {
		var objs []seed
		var all []kube.KusoEnvironment
		for i := range 6 {
			e := kube.KusoEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("e%d", i), Namespace: "kuso"},
				Spec:       kube.KusoEnvironmentSpec{Project: []string{"p", "q"}[r.IntN(2)], Host: exact()},
			}
			if r.IntN(2) == 0 {
				e.Spec.AdditionalHosts = []string{exact(), exact()}
			}
			if r.IntN(2) == 0 {
				e.Spec.WildcardDomains = []kube.KusoWildcardDomain{{Host: "*." + zones[r.IntN(len(zones))]}}
			}
			all = append(all, e)
			objs = append(objs, typedSeed(kube.GVREnvironments, "KusoEnvironment", e.Name, &e))
		}
		s := fakeService(t, objs...)
		for range 20 {
			claim := hostClaim{host: host()}
			got, err := EnvsOverlapping(context.Background(), s.Kube, claim.host)
			if err != nil {
				t.Fatal(err)
			}
			for _, project := range []string{"p", "q", ""} {
				want, have := hostConflict(all, claim, project, "e0"), hostConflict(got, claim, project, "e0")
				if (want == nil) != (have == nil) {
					t.Fatalf("claim %s by %q: whole cluster says %v, overlapping says %v", claim.host, project, want, have)
				}
			}
		}
	}
}
