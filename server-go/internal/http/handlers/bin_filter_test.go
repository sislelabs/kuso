package handlers

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// A service in the bin keeps unmarked environments; status read through
// the environments (MCP status) showed it as merely stopped.
func TestDescribeNotInBinDropsBinnedServicesEnvironments(t *testing.T) {
	t.Parallel()
	binned := metav1.ObjectMeta{Name: "shop-old", Annotations: map[string]string{kube.AnnInBin: "item-1"}}
	d := &projects.DescribeResponse{
		Services: []kube.KusoService{{ObjectMeta: binned}, {ObjectMeta: metav1.ObjectMeta{Name: "shop-web"}}},
		Environments: []kube.KusoEnvironment{
			{ObjectMeta: metav1.ObjectMeta{Name: "shop-old-production"}, Spec: kube.KusoEnvironmentSpec{Service: "shop-old"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production"}, Spec: kube.KusoEnvironmentSpec{Service: "shop-web"}},
		},
	}
	describeNotInBin(d)
	if len(d.Services) != 1 || d.Services[0].Name != "shop-web" {
		t.Fatalf("services = %+v", d.Services)
	}
	if len(d.Environments) != 1 || d.Environments[0].Name != "shop-web-production" {
		t.Fatalf("environments = %v, want only shop-web-production", d.Environments)
	}
}
