package handlers

import (
	"maps"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// An imported project must not carry work for this cluster to take up.
func TestStripServerMetaDropsWorkUnderWay(t *testing.T) {
	t.Parallel()
	m := metav1.ObjectMeta{Annotations: map[string]string{
		kube.AnnotationAddonMountsPending:           "{}",
		kube.AnnotationEnvGroupOpPrefix + "staging": "{}",
		"kuso.sislelabs.com/kept":                   "x",
	}}
	stripServerMeta(&m)
	if !maps.Equal(m.Annotations, map[string]string{"kuso.sislelabs.com/kept": "x"}) {
		t.Errorf("annotations = %v", m.Annotations)
	}
}
