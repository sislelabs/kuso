package addons

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// CON-6: another replica claimed the port and hasn't written its addon yet,
// so no scan can see it taken.
func TestEnablePublicTCP_SkipsAPortAnotherReplicaClaimed(t *testing.T) {
	t.Setenv("KUSO_TCP_PROXY_PORTS", "30000-30001")
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		at   time.Time
		want int32
	}{
		{"in progress", time.Now(), 30001},
		{"abandoned", time.Now().Add(-time.Hour), 30000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeServiceWithSecrets(t, seedProj("alpha"), seedAddonSpec("alpha", "a", kube.KusoAddonSpec{Kind: "postgres"}))
			if _, err := s.Kube.Clientset.CoreV1().ConfigMaps("kuso").Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: publicTCPClaimPrefix + "30000", Namespace: "kuso"},
				Data:       map[string]string{"addon": "kuso/beta-b", "at": tc.at.UTC().Format(time.RFC3339)},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			got, err := s.EnablePublicTCP(ctx, "alpha", "a", PublicTCPOptions{})
			if err != nil || got.Port != tc.want {
				t.Fatalf("port %+v err %v, want %d", got, err, tc.want)
			}
		})
	}
}
