package projects

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// envOpMatrix: a row may (o) or may not (x) start while a column is under way
// on another replica.
//
//	copying   a rename has claimed the new name
//	renamed   a rename has switched and is deleting the old side
//	envlock   the env is being created, deleted, renamed, or a volume backup
//	          or restore of it is being started
//	held      a volume backup or restore keeps the env stopped
//	deploy    a build (or its release hook) is running
//	group     the env group is being created or deleted
const envOpMatrix = `
               copying renamed envlock held deploy group
rename            x       x       x      x     x      o
delete-env        o       o       x      o     o      o
add-env           o       x       x      o     o      o
clone             x       x       o      o     o      x
delete-group      o       o       o      o     o      x
stop              o       x       o      o     o      o
start             o       x       o      o     o      o
set-var           o       x       o      o     o      o
set-image         o       x       o      o     o      o
delete-service    o       o       x      o     o      o
`

func TestEnvOpMatrix(t *testing.T) {
	old := envLockWait
	envLockWait = 0
	t.Cleanup(func() { envLockWait = old })
	ctx := context.Background()
	ops := map[string]func(s *Service) error{
		"rename":     func(s *Service) error { _, err := s.RenameService(ctx, "alpha", "web", "api"); return err },
		"delete-env": func(s *Service) error { return s.DeleteEnvironment(ctx, "alpha", "alpha-web-staging") },
		"add-env": func(s *Service) error {
			_, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "qa", Branch: "qa"})
			return err
		},
		"clone": func(s *Service) error {
			_, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "grp"})
			return err
		},
		"delete-group":   func(s *Service) error { return s.DeleteEnvGroup(ctx, "alpha", "grp") },
		"stop":           func(s *Service) error { return s.StopService(ctx, "alpha", "web") },
		"start":          func(s *Service) error { return s.StartService(ctx, "alpha", "web") },
		"set-var":        func(s *Service) error { _, err := s.SetEnvValue(ctx, "alpha", "web", "TOKEN", "v"); return err },
		"set-image":      func(s *Service) error { return s.SetEnvironmentImage(ctx, "alpha", "web", "production", "nginx", "2") },
		"delete-service": func(s *Service) error { return s.DeleteService(ctx, "alpha", "web") },
	}
	lock := func(t *testing.T, s *Service, names ...string) {
		for _, n := range names {
			if _, err := addonop.For(s.Kube).Lock(ctx, "kuso", n, "environment delete", time.Minute); err != nil {
				t.Fatal(err)
			}
		}
	}
	states := map[string]func(t *testing.T, s *Service){
		"copying": func(t *testing.T, s *Service) {
			if _, err := s.Kube.CreateKusoService(ctx, "kuso", &kube.KusoService{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-api", Labels: map[string]string{labelProject: "alpha", labelService: "api"},
					Annotations: map[string]string{annRenamedFrom: "web", annRenameClaim: time.Now().UTC().Format(time.RFC3339)}},
				Spec: kube.KusoServiceSpec{Project: "alpha", Runtime: "image"},
			}); err != nil {
				t.Fatal(err)
			}
		},
		"renamed": func(t *testing.T, s *Service) {
			svc, err := s.GetService(ctx, "alpha", "web")
			if err == nil {
				err = s.Kube.MarkServiceRenamed(ctx, "kuso", svc, "site")
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"envlock": func(t *testing.T, s *Service) {
			lock(t, s, "alpha-web-production", "alpha-web-staging", "alpha-web-qa")
		},
		"held": func(t *testing.T, s *Service) {
			if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
				e.Annotations = map[string]string{kube.AnnVolumeHold: "{}"}
				e.Spec.Stopped = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		},
		"deploy": func(t *testing.T, s *Service) {
			if _, err := s.Kube.CreateKusoBuild(ctx, "kuso", &kube.KusoBuild{
				ObjectMeta: metav1.ObjectMeta{Name: "b", Labels: map[string]string{labelProject: "alpha"}, Annotations: map[string]string{builds.AnnBuildPhase: "running"}},
				Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web"},
			}); err != nil {
				t.Fatal(err)
			}
		},
		"group": func(t *testing.T, s *Service) { lock(t, s, envGroupLock("alpha", "grp")) },
	}
	lines := strings.Split(strings.Trim(envOpMatrix, "\n"), "\n")
	cols := strings.Fields(lines[0])
	if len(lines)-1 != len(ops) || len(cols) != len(states) {
		t.Fatal("the matrix doesn't cover every operation and state")
	}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		for i, col := range cols {
			t.Run(f[0]+" while "+col, func(t *testing.T) {
				s := fakeServiceWithSecrets(t, nil,
					seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
					seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Port: 80, Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}}),
					seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
					seedEnv("alpha", "web", "staging", "stage", "alpha-web-staging"),
				)
				states[col](t, s)
				err := ops[f[0]](s)
				if (err == nil) != (f[i+1] == "o") {
					t.Fatalf("err = %v, want %s", err, f[i+1])
				}
				if col != "held" {
					return
				}
				if e, gerr := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); gerr == nil && !e.Spec.Stopped {
					t.Error("the held env was started")
				}
			})
		}
	}
}
