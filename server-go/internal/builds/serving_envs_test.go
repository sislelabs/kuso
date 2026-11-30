package builds

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A promotion whose pods never became ready isn't serving; the build the
// old pods run still is.
func TestServingEnvs_FollowsReadyPods(t *testing.T) {
	t.Parallel()
	env := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{annPromotedBuild: "b2"}}}
	env.Spec.Image = &kube.KusoImage{Repository: "reg/web", Tag: "t2"}
	pod := func(tag string, ready bool) *corev1.Pod {
		st := corev1.ConditionFalse
		if ready {
			st = corev1.ConditionTrue
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"pod-template-hash": tag}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "reg/web:" + tag}}},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
		}
	}
	builds := []BuildTag{{"b3", "t1", false}, {"b2", "t2", true}, {"b1", "t1", true}}
	for name, c := range map[string]struct {
		pods []*corev1.Pod
		want string
	}{
		"failing rollout":  {[]*corev1.Pod{pod("t1", true), pod("t2", false)}, "b1"},
		"rolled out":       {[]*corev1.Pod{pod("t2", true)}, "b2"},
		"nothing ready":    {[]*corev1.Pod{pod("t2", false)}, ""},
		"asleep":           {nil, "b2"},
		"release hook pod": {[]*corev1.Pod{{Spec: corev1.PodSpec{Containers: []corev1.Container{{Image: "reg/web:t1"}}}}}, "b2"},
	} {
		x := &PromotionIndex{serving: []envServing{servingOf(env, "production", c.pods)}}
		got := x.ServingEnvs(builds)
		for _, b := range builds {
			if want := b.Name == c.want; (len(got[b.Name]) == 1) != want {
				t.Errorf("%s: serving[%s] = %v, want build %q only", name, b.Name, got[b.Name], c.want)
			}
		}
	}
}
