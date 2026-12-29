package kube

import (
	"maps"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const envChartName = "kusoenvironment"

// labelEnvKind is the env chart's pod label carrying spec.kind.
const labelEnvKind = LabelPrefix + "env-kind"

// attributed is p with the service its env belongs to now. Pods of an env
// that was moved to another service keep the labels it had (they are pinned
// by spec.workloadLabels, or moving it would restart them), so the env CR,
// not the pod, says whose they are. p itself when nothing is pinned.
func (c *Cache) attributed(p *corev1.Pod) *corev1.Pod {
	l := p.Labels
	if l["app.kubernetes.io/name"] != envChartName {
		return p
	}
	entry, has := c.informers[GVREnvironments]
	if !has || !entry.synced() {
		return p
	}
	obj, err := entry.lister.ByNamespace(p.Namespace).Get(l["app.kubernetes.io/instance"])
	if err != nil {
		return p
	}
	env, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return p
	}
	if _, pinned, _ := unstructured.NestedFieldNoCopy(env.Object, "spec", "workloadLabels"); !pinned {
		return p
	}
	service, _, _ := unstructured.NestedString(env.Object, "spec", "service")
	kind, _, _ := unstructured.NestedString(env.Object, "spec", "kind")
	if service == "" || service == l[LabelService] {
		return p
	}
	out := *p
	out.Labels = maps.Clone(l)
	out.Labels[LabelService] = service
	if kind != "" {
		out.Labels[labelEnvKind] = kind
	}
	return &out
}

func (c *Cache) attributedAll(pods []*corev1.Pod) []*corev1.Pod {
	for i := range pods {
		pods[i] = c.attributed(pods[i])
	}
	return pods
}
