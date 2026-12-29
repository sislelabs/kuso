package addons

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// The scratch database is made on the primary, as the superuser, and one that
// would fill the volume is refused.
func TestPrepareHADrill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"))
	s.Kube.Clientset = kubefake.NewSimpleClientset()
	for _, p := range []struct{ name, role string }{{"alpha-db-1", "replica"}, {"alpha-db-2", "primary"}} {
		if _, err := s.Kube.Clientset.CoreV1().Pods("kuso").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: p.name,
			Labels: map[string]string{"cnpg.io/cluster": "alpha-db", "cnpg.io/instanceRole": p.role}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	answer := "READY\n"
	s.execFn = func(_ context.Context, _, pod, _ string, argv []string) (string, string, error) {
		if got := strings.Join(argv[3:], "|"); pod != "alpha-db-2" || got != "sh|kuso_drill_1|app|100|kuso_drill_0" {
			t.Errorf("exec in %s: %s", pod, got)
		}
		return answer, "", nil
	}
	drill := func() error {
		return s.PrepareHADrill(ctx, "kuso", "alpha-db", "kuso_drill_1", "app", 100, []string{"kuso_drill_0"})
	}
	if err := drill(); err != nil {
		t.Fatal(err)
	}
	answer = "NO_ROOM\n"
	if err := drill(); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("no room: %v", err)
	}
}
