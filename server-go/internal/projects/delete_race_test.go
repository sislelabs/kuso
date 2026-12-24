package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// The garbage collector can win the race for a build whose service was just
// deleted; k3s then answers the delete with a 500 instead of a 404.
func TestDeleteProjectCRs_ErrorForAnObjectThatIsGone(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{true, false} {
		build := typedSeed(kube.GVRBuilds, "KusoBuild", "alpha-web-1", &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-1", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha"}},
		})
		s, dyn, _ := newCascadeFixture(t, []seed{build})
		dyn.PrependReactor("delete", "kusobuilds", func(k8stesting.Action) (bool, runtime.Object, error) {
			if gone {
				if err := dyn.Tracker().Delete(kube.GVRBuilds, "kuso", "alpha-web-1"); err != nil {
					t.Error(err)
				}
			}
			return true, nil, errors.New("unexpected end of JSON input")
		})
		err := s.deleteProjectCRs(context.Background(), kube.GVRBuilds, "kuso", "alpha")
		if gone && err != nil {
			t.Errorf("object is gone, got %v", err)
		}
		if !gone && (err == nil || !strings.Contains(err.Error(), "alpha-web-1")) {
			t.Errorf("object is still there, got %v", err)
		}
	}
}
