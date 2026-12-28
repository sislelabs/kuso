package projects

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// TestServiceCreateCutShort: the server dies right after creating one of
// the objects.
func TestServiceCreateCutShort(t *testing.T) {
	ctx := context.Background()
	req := CreateServiceRequest{Name: "api", Runtime: "dockerfile", Port: 8080,
		Repo:      &CreateServiceRepo{URL: "https://gitlab.com/a/b", Provider: "gitlab", Token: "tok"},
		EnvValues: []EnvValue{{Name: "API_SECRET", Value: "s3cret"}}}
	for _, tc := range []struct {
		last string
		kept bool
	}{{"p-api", false}, {"p-api-repo-token", false}, {"p-api-secrets", false}, {"p-api-production", true}} {
		for _, finish := range []string{"retry", "leader"} {
			t.Run(tc.last+"/"+finish, func(t *testing.T) {
				t.Setenv("KUBERNETES_SERVICE_HOST", "x")
				t.Setenv("HOSTNAME", "server-1")
				s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}))
				cs := k8sfake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "server-1", Namespace: "kuso"}})
				s.Kube.Clientset = cs
				dead, armed := false, true
				die := func(a k8stesting.Action) (bool, runtime.Object, error) {
					if slices.Contains([]string{"get", "list", "watch"}, a.GetVerb()) {
						return false, nil, nil
					}
					if dead {
						return true, nil, errors.New("killed")
					}
					c, ok := a.(k8stesting.CreateAction)
					if ok && armed {
						m, err := meta.Accessor(c.GetObject())
						dead = err == nil && m.GetName() == tc.last
					}
					return false, nil, nil
				}
				s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "*", die)
				cs.PrependReactor("*", "secrets", die)
				_, _ = s.AddService(ctx, "p", req)
				if !dead {
					t.Fatalf("the create never made %s", tc.last)
				}
				dead, armed = false, false

				repair := func() {
					svcs, err := s.Kube.ListKusoServices(ctx, "")
					if err != nil {
						t.Fatal(err)
					}
					s.settleCreates(ctx, svcs)
				}
				repair()
				if _, err := s.GetService(ctx, "p", "api"); err != nil {
					t.Fatalf("a create whose server is alive was undone: %v", err)
				}
				if err := cs.CoreV1().Pods("kuso").Delete(ctx, "server-1", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOSTNAME", "server-2")

				// The operator uninstalls a deleted service before it is gone.
				s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("delete", "kusoservices", func(k8stesting.Action) (bool, runtime.Object, error) {
					go func() {
						time.Sleep(100 * time.Millisecond)
						_ = s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).Tracker().Delete(kube.GVRServices, "kuso", "p-api")
					}()
					return true, nil, nil
				})
				if tc.kept {
					// An environment that can't be read is not a missing one.
					down := true
					s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("get", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
						return down, nil, errors.New("apiserver hiccup")
					})
					repair()
					time.Sleep(200 * time.Millisecond) // past the delayed delete above
					down = false
				}
				if finish == "retry" {
					if _, err := s.AddService(ctx, "p", req); (err != nil) != tc.kept || tc.kept && !errors.Is(err, ErrConflict) {
						t.Fatalf("retry: %v, complete already: %v", err, tc.kept)
					}
				} else {
					repair()
				}
				svc, err := s.GetService(ctx, "p", "api")
				_, envErr := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-api-production")
				secrets := 0
				for _, n := range []string{"p-api-repo-token", "p-api-secrets"} {
					if _, err := cs.CoreV1().Secrets("kuso").Get(ctx, n, metav1.GetOptions{}); err == nil {
						secrets++
					}
				}
				if finish == "leader" && !tc.kept {
					if !errors.Is(err, ErrNotFound) || secrets != 0 {
						t.Errorf("left behind: service %v, %d Secrets", err, secrets)
					}
					return
				}
				if err != nil || envErr != nil || secrets != 2 || svc.Annotations[annCreating] != "" {
					t.Errorf("service %v, environment %v, %d Secrets, %+v; want a complete service", err, envErr, secrets, svc)
				}
			})
		}
	}
}
