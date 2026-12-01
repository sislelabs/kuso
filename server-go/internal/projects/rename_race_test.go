package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

func strictRename(t *testing.T) (*Service, *k8sfake.Clientset) {
	t.Helper()
	oldWait := envLockWait
	envLockWait = 0
	t.Cleanup(func() { envLockWait = oldWait })
	s, cs := renameFixture(t, kube.KusoServiceSpec{Project: "alpha", Port: 3000})
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	kubetest.Strict(dyn)
	kubetest.Strict(cs)
	// Gives what was seeded a resourceVersion.
	ctx := context.Background()
	env, err := dyn.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "alpha-web-production", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(kube.GVREnvironments).Namespace("kuso").Update(ctx, env, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return s, cs
}

// once runs do the first time the write is seen.
func once(s *Service, verb, resource, name string, do func()) {
	var done atomic.Bool
	s.Kube.Dynamic = kubetest.Hook(s.Kube.Dynamic, func(v, r, n string) error {
		if v == verb && r == resource && (name == "" || n == name) && done.CompareAndSwap(false, true) {
			do()
		}
		return nil
	})
}

var keySeq atomic.Int64

// putKey goes to the tracker, so it also works inside a reactor.
func putKey(t *testing.T, cs *k8sfake.Clientset, secret, key, val string) {
	t.Helper()
	gvr := corev1.SchemeGroupVersion.WithResource("secrets")
	rv := fmt.Sprintf("put-%d", keySeq.Add(1))
	obj, err := cs.Tracker().Get(gvr, "kuso", secret)
	if apierrors.IsNotFound(err) {
		err = cs.Tracker().Create(gvr, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secret, Namespace: "kuso", UID: types.UID(rv), ResourceVersion: rv},
			Data: map[string][]byte{key: []byte(val)}}, "kuso")
	} else if err == nil {
		sec := obj.(*corev1.Secret).DeepCopy()
		sec.Data[key], sec.ResourceVersion = []byte(val), rv
		err = cs.Tracker().Update(gvr, sec, "kuso")
	}
	if err != nil {
		t.Errorf("write %s/%s: %v", secret, key, err)
	}
}

func secretNames(t *testing.T, cs *k8sfake.Clientset) map[string]map[string]string {
	t.Helper()
	list, err := cs.CoreV1().Secrets("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	for _, s := range list.Items {
		out[s.Name] = map[string]string{}
		for k, v := range s.Data {
			out[s.Name][k] = string(v)
		}
	}
	return out
}

// A variable stored at any point of a rename, by a writer that holds none of
// its locks, ends up on the new name.
func TestRenameService_KeepsVariablesWrittenMeanwhile(t *testing.T) {
	for _, at := range []struct{ name, verb, resource, object string }{
		{"as the new service is made", "create", "kusoservices", ""},
		{"as the new env is made", "create", "kusoenvironments", ""},
		{"as the old env is deleted", "delete", "kusoenvironments", "alpha-web-production"},
		{"as the old service is deleted", "delete", "kusoservices", "alpha-web"},
		{"as the old secret is deleted", "delete", "secrets", "alpha-web-secrets"},
	} {
		t.Run(at.name, func(t *testing.T) {
			s, cs := strictRename(t)
			write := func() {
				putKey(t, cs, "alpha-web-secrets", "NEWKEY", "v")
				putKey(t, cs, "alpha-web-production-secrets", "ENVKEY", "v")
			}
			if at.resource == "secrets" {
				var done atomic.Bool
				cs.PrependReactor(at.verb, at.resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
					if a.(k8stesting.DeleteAction).GetName() == at.object && done.CompareAndSwap(false, true) {
						write()
					}
					return false, nil, nil
				})
			} else {
				once(s, at.verb, at.resource, at.object, write)
			}
			if _, err := s.RenameService(context.Background(), "alpha", "web", "api"); err != nil {
				t.Fatal(err)
			}
			got := secretNames(t, cs)
			if got["alpha-api-secrets"]["NEWKEY"] != "v" || got["alpha-api-secrets"]["TOKEN"] != "s3cret" {
				t.Errorf("service variables on the new name: %v", got["alpha-api-secrets"])
			}
			if got["alpha-api-production-secrets"]["ENVKEY"] != "v" || got["alpha-api-production-secrets"]["API_KEY"] != "k" {
				t.Errorf("env variables on the new name: %v", got["alpha-api-production-secrets"])
			}
			for name := range got {
				if strings.HasPrefix(name, "alpha-web-") {
					t.Errorf("%s left behind", name)
				}
			}
		})
	}
}

// A settings change on another replica during the copy is carried over.
func TestRenameService_CarriesSettingsChangedMeanwhile(t *testing.T) {
	s, _ := strictRename(t)
	ctx := context.Background()
	once(s, "create", "kusoenvironments", "", func() {
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(c *kube.KusoService) error { c.Spec.Port = 4000; return nil }); err != nil {
			t.Error(err)
		}
	})
	once(s, "delete", "kusoenvironments", "alpha-web-production", func() {
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
			e.Spec.Image = &kube.KusoImage{Repository: "r", Tag: "promoted"}
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	svc, err := s.RenameService(ctx, "alpha", "web", "api")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Port != 4000 {
		t.Errorf("port = %d, want the value set during the rename", svc.Spec.Port)
	}
	env := envByName(t, s, "alpha", "api")["alpha-api-production"]
	if env.Spec.Image == nil || env.Spec.Image.Tag != "promoted" {
		t.Errorf("image = %+v, want the one promoted during the rename", env.Spec.Image)
	}
}

// Once the copy is in use the old service takes no more settings.
func TestRenameService_OldSideIsClosedAfterTheSwitch(t *testing.T) {
	s, _ := strictRename(t)
	var got error
	once(s, "delete", "kusoservices", "alpha-web", func() {
		_, got = s.Kube.UpdateKusoServiceWithRetry(context.Background(), "kuso", "alpha-web", func(c *kube.KusoService) error { c.Spec.Port = 1; return nil })
	})
	if _, err := s.RenameService(context.Background(), "alpha", "web", "api"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got, kube.ErrServiceRenamed) {
		t.Errorf("edit of the old service = %v, want ErrServiceRenamed", got)
	}
}

// A second identical rename (another replica) leaves the first one's copies.
func TestRenameService_OverlappingRenamesLoseNothing(t *testing.T) {
	s, cs := strictRename(t)
	other := New(s.Kube, "kuso") // its own locks
	other.SecretsCleanupForService, other.SecretsCleanupForEnv = s.SecretsCleanupForService, s.SecretsCleanupForEnv
	var second error
	once(s, "create", "kusoenvironments", "", func() {
		_, second = other.RenameService(context.Background(), "alpha", "web", "api")
	})
	if _, err := s.RenameService(context.Background(), "alpha", "web", "api"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, ErrConflict) {
		t.Errorf("second rename = %v, want ErrConflict", second)
	}
	got := secretNames(t, cs)
	if got["alpha-api-secrets"]["TOKEN"] != "s3cret" || got["alpha-api-production-secrets"]["API_KEY"] != "k" {
		t.Errorf("variables after both: %v", got)
	}
}

// Two renames to different names: one wins, the other leaves no trace.
func TestRenameService_DifferentTargetsOneWins(t *testing.T) {
	s, cs := strictRename(t)
	other := New(s.Kube, "kuso")
	other.SecretsCleanupForService, other.SecretsCleanupForEnv = s.SecretsCleanupForService, s.SecretsCleanupForEnv
	var second error
	once(s, "create", "kusoenvironments", "", func() {
		_, second = other.RenameService(context.Background(), "alpha", "web", "site")
	})
	_, first := s.RenameService(context.Background(), "alpha", "web", "api")
	if (first == nil) == (second == nil) {
		t.Fatalf("first = %v, second = %v: want exactly one to win", first, second)
	}
	won, lost := "api", "site"
	if first != nil {
		won, lost = lost, won
	}
	got := secretNames(t, cs)
	if got["alpha-"+won+"-secrets"]["TOKEN"] != "s3cret" {
		t.Errorf("winner's variables: %v", got)
	}
	for name := range got {
		if strings.HasPrefix(name, "alpha-"+lost) {
			t.Errorf("loser left %s", name)
		}
	}
	if _, err := s.GetService(context.Background(), "alpha", lost); err == nil {
		t.Errorf("loser left service %s", lost)
	}
}

// Cut off after the switch: the old side keeps what was not copied, and
// asking again finishes it.
func TestRenameService_ResumesAfterTheSwitch(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	fail := true
	s.Kube.Dynamic = kubetest.Hook(s.Kube.Dynamic, func(verb, resource, _ string) error {
		if fail && verb == "delete" && resource == "kusoenvironments" {
			return fmt.Errorf("apiserver gone")
		}
		return nil
	})
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err == nil {
		t.Fatal("want an error")
	}
	if got := secretNames(t, cs); got["alpha-web-secrets"]["TOKEN"] != "s3cret" || got["alpha-api-secrets"]["TOKEN"] != "s3cret" {
		t.Fatalf("both sides must still hold the variables: %v", got)
	}
	// The new side is live and gets edited before the retry.
	putKey(t, cs, "alpha-api-secrets", "TOKEN", "rotated")
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-api", func(c *kube.KusoService) error { c.Spec.Port = 9; return nil }); err != nil {
		t.Fatal(err)
	}
	expireRenameClaim(t, s, "alpha-api")
	fail = false
	svc, err := s.RenameService(ctx, "alpha", "web", "api")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Port != 9 {
		t.Errorf("the retry overwrote an edit of the new service: port %d", svc.Spec.Port)
	}
	got := secretNames(t, cs)
	if got["alpha-api-secrets"]["TOKEN"] != "rotated" {
		t.Errorf("the retry overwrote a rotated value: %v", got["alpha-api-secrets"])
	}
	if _, left := got["alpha-web-secrets"]; left {
		t.Error("old secret left behind")
	}
	if _, err := s.GetService(ctx, "alpha", "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old service: %v", err)
	}
	if svc.Annotations[annRenamedFrom] != "" || svc.Annotations[annRenameClaim] != "" {
		t.Errorf("markers left: %v", svc.Annotations)
	}
}

// Cut off before the switch: the old service still works, and the rename
// can be asked for again once its claim has run out.
func TestRenameService_ResumesBeforeTheSwitch(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	dead := true
	s.Kube.Dynamic = kubetest.Hook(s.Kube.Dynamic, func(verb, resource, _ string) error {
		if dead && !(verb == "create" && resource == "kusoservices") {
			return fmt.Errorf("server died")
		}
		return nil
	})
	died := fmt.Errorf("server died")
	cs.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		// It died holding its locks, which have run out since.
		if c, ok := a.(k8stesting.CreateAction); ok && strings.HasSuffix(c.GetObject().(*corev1.Secret).Name, addonop.LockSuffix) {
			return false, nil, nil
		}
		if d, ok := a.(k8stesting.DeleteAction); ok && strings.HasSuffix(d.GetName(), addonop.LockSuffix) {
			return false, nil, nil
		}
		return dead && a.GetVerb() != "get" && a.GetVerb() != "list", nil, died
	})
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err == nil {
		t.Fatal("want an error")
	}
	dead = false
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(c *kube.KusoService) error { c.Spec.Port = 4000; return nil }); err != nil {
		t.Fatalf("the old service must stay editable: %v", err)
	}
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a claim that is still fresh must hold: %v", err)
	}
	expireRenameClaim(t, s, "alpha-api")
	svc, err := s.RenameService(ctx, "alpha", "web", "api")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Port != 4000 {
		t.Errorf("port = %d, want the edit made between", svc.Spec.Port)
	}
	if got := secretNames(t, cs); got["alpha-api-secrets"]["TOKEN"] != "s3cret" {
		t.Errorf("variables: %v", got)
	}
}

func expireRenameClaim(t *testing.T, s *Service, name string) {
	t.Helper()
	if _, err := s.Kube.UpdateKusoServiceWithRetry(context.Background(), "kuso", name, func(c *kube.KusoService) error {
		c.Annotations[annRenameClaim] = time.Now().Add(-renameClaimTTL).UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// "api" + env "staging" and service "api-staging" share a Secret name.
func TestRenameService_RefusesASiblingServicesSecret(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	if _, err := s.Kube.CreateKusoService(ctx, "kuso", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-production", Labels: map[string]string{labelProject: "alpha", labelService: "api-production"}},
		Spec:       kube.KusoServiceSpec{Project: "alpha"},
	}); err != nil {
		t.Fatal(err)
	}
	putKey(t, cs, "alpha-api-production-secrets", "SIBLING", "keep")
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if got := secretNames(t, cs)["alpha-api-production-secrets"]; got["SIBLING"] != "keep" || len(got) != 1 {
		t.Errorf("sibling's variables: %v", got)
	}
}

// Two creates of one name: the loser leaves the winner's repo token alone.
func TestAddService_DuplicateKeepsTheWinnersToken(t *testing.T) {
	s, cs := strictRename(t)
	other := New(s.Kube, "kuso")
	req := func(token string) CreateServiceRequest {
		return CreateServiceRequest{Name: "app", Runtime: "dockerfile", Port: 8080,
			Repo: &CreateServiceRepo{URL: "https://gitlab.com/g/app.git", Token: token}}
	}
	var winner error
	once(s, "create", "kusoservices", "alpha-app", func() {
		_, winner = other.AddService(context.Background(), "alpha", req("glpat-winner"))
	})
	if _, err := s.AddService(context.Background(), "alpha", req("glpat-loser")); !errors.Is(err, ErrConflict) {
		t.Fatalf("loser = %v, want ErrConflict", err)
	}
	if winner != nil {
		t.Fatal(winner)
	}
	if got := secretNames(t, cs)[repoTokenSecretName("alpha", "app")][kube.RepoTokenSecretKey]; got != "glpat-winner" {
		t.Errorf("token = %q, want the winner's", got)
	}
}
