package builds

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// One env's hook fails and another env can't be updated: the build ends
// with the first failure, and its message names the second env too.
func TestPromote_NamesTheEnvAFailedHookHides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-abc", Namespace: "kuso", CreationTimestamp: metav1.Now()},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Branch: "main", Ref: "abc",
			Image: &kube.KusoImage{Repository: "registry/alpha/api", Tag: "abc"}},
	}
	s := fakeService(t, seedBuild(b), seedService("alpha", "api"),
		seedEnvWithRelease("alpha", "api", []string{"migrate"}), seedEnv("alpha", "api", "qa", "main"))
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		u, ok := a.(k8stesting.UpdateAction).GetObject().(*unstructured.Unstructured)
		if ok && u.GetName() == "alpha-api-qa" {
			return true, nil, errors.New("apiserver timeout")
		}
		return false, nil, nil
	})
	p := &Poller{Svc: s, Interval: time.Hour, ReleaseRunner: &fakeReleaseRunner{outcome: releaserun.OutcomeFailed, logTail: "boom"}}
	if _, err := p.promoteImageCount(ctx, "kuso", b); err != nil {
		t.Fatal(err)
	}
	got, err := s.Kube.GetKusoBuild(ctx, "kuso", b.Name)
	if err != nil {
		t.Fatal(err)
	}
	if m := got.Annotations[annMessage]; buildPhase(got) != "release-failed" || !strings.Contains(m, "boom") || !strings.Contains(m, "alpha-api-qa") {
		t.Errorf("phase %s, message %q", buildPhase(got), m)
	}
}
