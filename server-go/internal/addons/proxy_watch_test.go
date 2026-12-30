package addons

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestProxyWatch(t *testing.T) {
	t.Parallel()
	proxy := func(name, addon string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: types.UID(name), Labels: map[string]string{"app.kubernetes.io/instance": addon}},
			Status:     corev1.PodStatus{PodIP: name, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
	}
	pods := []*corev1.Pod{proxy("a1", "a"), proxy("a2", "a"), proxy("b1", "b")}
	for _, tc := range []struct {
		name string
		// rounds lists the proxies that answer in each round.
		rounds [][]string
		want   []string
	}{
		{"its node died", [][]string{{"a1", "a2", "b1"}, {"a2", "b1"}, {"a2", "b1"}, {"a2", "b1"}}, []string{"a1"}},
		{"a short pause", [][]string{{"a1", "a2", "b1"}, {"a2", "b1"}, {"a2", "b1"}, {"a1", "a2", "b1"}, {"a2", "b1"}}, nil},
		{"no other proxy answers", [][]string{{"a1", "a2", "b1"}, {}, {}, {}, {}}, nil},
		{"another addon's proxy is no replacement", [][]string{{"a1", "a2", "b1"}, {"a1", "a2"}, {"a1", "a2"}, {"a1", "a2"}}, nil},
		{"never reachable from here", [][]string{{"a2"}, {"a2"}, {"a2"}, {"a2"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var up []string
			w := proxyWatch{seen: map[types.UID]*proxyState{}, answers: func(_ context.Context, ip string) bool { return slices.Contains(up, ip) }}
			var got []string
			for _, up = range tc.rounds {
				got = nil
				for _, p := range w.lost(context.Background(), pods) {
					got = append(got, p.Name)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("replaced %v, want %v", got, tc.want)
			}
		})
	}
}
