package addons

import (
	"context"
	"slices"
	"testing"
	"time"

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
			w := proxyWatch{seen: map[types.UID]*proxyState{}, now: time.Now, answers: func(_ context.Context, ip string) bool { return slices.Contains(up, ip) }}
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

// A healthy proxy this server reaches once and then loses (a path between two
// nodes that comes and goes, a policy that lands after the pod is up) looks
// like a dead one, and so does each pod that takes its place. One addon gets
// one replacement per proxyReplaceEvery, not one every few seconds.
func TestProxyWatch_OneReplacementPerAddonAtATime(t *testing.T) {
	t.Parallel()
	proxy := func(name, addon string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: types.UID(name), Labels: map[string]string{"app.kubernetes.io/instance": addon}},
			Status:     corev1.PodStatus{PodIP: name, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
	}
	now := time.Unix(1_800_000_000, 0)
	var up []string
	w := proxyWatch{seen: map[types.UID]*proxyState{}, now: func() time.Time { return now },
		answers: func(_ context.Context, ip string) bool { return slices.Contains(up, ip) }}
	// goesDark: pod answers once, then never again while its twins do.
	goesDark := func(pod string, others ...*corev1.Pod) []string {
		pods := append([]*corev1.Pod{proxy(pod, "a"), proxy("a-twin", "a")}, others...)
		var got []string
		for round := range proxyMisses + 1 {
			up = []string{"a-twin", "b-twin"}
			if round == 0 {
				up = append(up, pod, "b1")
			}
			got = nil
			for _, p := range w.lost(context.Background(), pods) {
				got = append(got, p.Name)
			}
			now = now.Add(proxyWatchEvery)
		}
		return got
	}

	if got := goesDark("a1"); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("first loss replaced %v, want a1", got)
	}
	// Its replacement goes the same way; another addon's proxy is still taken out.
	if got := goesDark("a1-next", proxy("b1", "b"), proxy("b-twin", "b")); !slices.Equal(got, []string{"b1"}) {
		t.Errorf("right after a replacement: replaced %v, want only b1", got)
	}
	now = now.Add(proxyReplaceEvery)
	if got := goesDark("a1-later"); !slices.Equal(got, []string{"a1-later"}) {
		t.Errorf("after %s: replaced %v, want a1-later", proxyReplaceEvery, got)
	}
}
