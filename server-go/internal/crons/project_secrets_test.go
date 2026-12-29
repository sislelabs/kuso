package crons

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestSyncFromService_RefusesProjectCrons(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"http", "command"} {
		own := &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "a-other", Namespace: "kuso"},
			Spec:       kube.KusoCronSpec{Project: "a", Kind: kind, Schedule: "0 0 * * *", Command: []string{"env"}},
		}
		s := overlapFixture(t, own)
		if _, err := s.SyncFromService(context.Background(), "a", "b", "a-other"); !errors.Is(err, ErrInvalid) {
			t.Errorf("kind %s: sync = %v, want ErrInvalid", kind, err)
		}
		got, err := s.Get(context.Background(), "a", "b", "a-other")
		if err != nil || len(got.Spec.EnvFromSecrets) != 0 {
			t.Errorf("kind %s: cron = %+v, %v", kind, got, err)
		}
	}
}

func TestHealProjectCronSecrets(t *testing.T) {
	t.Parallel()
	synced := &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "a-report", Namespace: "kuso"},
		Spec: kube.KusoCronSpec{
			Project: "a", Kind: "command", Schedule: "5 0 * * *", Command: []string{"./report"},
			Image:             &kube.KusoImage{Repository: "registry.local/a-b", Tag: "sha1"},
			EnvFromSecrets:    []string{"a-b-secrets"},
			Env:               []kube.KusoRunEnv{{Name: "K", Value: "v"}},
			SecurityContext:   &kube.KusoSecurityContext{},
			PlatformAPIEgress: true,
			PrivateEgress:     true,
		},
	}
	service := &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "a-b-nightly", Namespace: "kuso"},
		Spec: kube.KusoCronSpec{
			Project: "a", Service: "a-b", Schedule: "0 0 * * *", Command: []string{"./n"}, EnvFromSecrets: []string{"a-b-secrets"},
		},
	}
	s := overlapFixture(t, synced, service)
	if _, err := s.Kube.CreateKusoProject(context.Background(), "kuso", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "a"}}); err != nil {
		t.Fatal(err)
	}
	var revs int
	s.RecordRevision = func(context.Context, string, string, string, string, []byte) { revs++ }
	for range 2 {
		s.HealProjectCronSecrets(context.Background(), slog.Default())
	}
	if revs != 1 {
		t.Errorf("heal recorded %d revisions, want 1", revs)
	}
	got, err := s.Kube.GetKusoCron(context.Background(), "kuso", "a-report")
	if err != nil {
		t.Fatal(err)
	}
	if sp := got.Spec; sp.EnvFromSecrets != nil || sp.Env != nil || sp.SecurityContext != nil || sp.PlatformAPIEgress {
		t.Errorf("healed cron still carries the service's env: %+v", sp)
	}
	if sp := got.Spec; sp.Image == nil || sp.Image.Tag != "sha1" || sp.Schedule != "5 0 * * *" || len(sp.Command) != 1 || !sp.PrivateEgress {
		t.Errorf("heal changed more than the secrets: %+v", sp)
	}
	svc, err := s.Kube.GetKusoCron(context.Background(), "kuso", "a-b-nightly")
	if err != nil || len(svc.Spec.EnvFromSecrets) != 1 {
		t.Errorf("service cron = %+v, %v; must keep its secrets", svc, err)
	}
}
