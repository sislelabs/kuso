package addons

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// ISO-R6-1: an env drops the same production conns whether it would mount
// them or read one key through a variable, for every kind of addon.
func TestWithholdProductionConnsAndRefsAgree(t *testing.T) {
	t.Parallel()
	var all []kube.KusoAddon
	for _, kind := range []string{"postgres", "redis", "valkey", "mysql", "mongodb", "s3", "clickhouse", "redpanda", "nats", "rabbitmq", "mailpit", "external", "s3-external"} {
		a := kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-" + kind}, Spec: kube.KusoAddonSpec{Project: "p", Kind: kind}}
		if base, ok := strings.CutSuffix(kind, "-external"); ok || kind == "external" {
			a.Spec.Kind = map[bool]string{true: base, false: "postgres"}[ok]
			a.Spec.External = &kube.KusoAddonExternal{SecretName: "theirs"}
		}
		all = append(all, a)
	}
	clone := kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-postgres-uat", Labels: map[string]string{kube.LabelEnv: "uat"}},
		Spec: kube.KusoAddonSpec{Project: "p", Kind: "postgres"}}
	for _, owns := range []bool{false, true} {
		for _, withClone := range []bool{false, true} {
			addons := all
			if withClone {
				addons = append(slices.Clone(all), clone)
			}
			var conns []string
			var vars []kube.KusoEnvVar
			for _, a := range all {
				conns = append(conns, a.Name+"-conn")
				vars = append(vars, kube.KusoEnvVar{Name: a.Name, ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": a.Name + "-conn", "key": "URL"}}})
			}
			_, mounts := WithholdProductionConns(conns, nil, addons, "uat", false, owns)
			_, refs := WithholdProductionConnRefs(vars, nil, nil, addons, "uat", false, owns)
			for i := range refs {
				refs[i] = strings.SplitN(refs[i], "->", 2)[1]
			}
			if !slices.Equal(mounts, refs) {
				t.Errorf("owns=%v clone=%v: mount withholds %v, refs withhold %v", owns, withClone, mounts, refs)
			}
			if owns && !slices.Contains(refs, "p-s3-external-conn") {
				t.Errorf("owns: an env of its own keeps a ref to production's external bucket: %v", refs)
			}
		}
	}
}
