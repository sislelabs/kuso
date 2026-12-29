package projects

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func backupService(t *testing.T, labels map[string]string, vols []kube.KusoVolume) *Service {
	t.Helper()
	labels[labelProject], labels[labelService] = "alpha", "web"
	return fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"}, BaseDomain: "alpha.example.com"}),
		typedSeed(kube.GVRServices, "KusoService", serviceCRName("alpha", "web"), &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: serviceCRName("alpha", "web"), Namespace: "kuso", Labels: labels},
			Spec:       kube.KusoServiceSpec{Project: "alpha", Port: 3000, Volumes: vols},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
}

// A schedule reaches the production env only, and survives a client that
// sends the volume list back without knowing about backups.
func TestVolumeBackup_ProductionOnlyAndKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := backupService(t, map[string]string{}, []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}})
	staging, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging", ShareAddons: true})
	if err != nil {
		t.Fatal(err)
	}
	seven := 7
	on := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1, Backup: &VolumeBackupPatch{Enabled: true, RetentionDays: &seven}}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &on}); err != nil {
		t.Fatal(err)
	}
	backupOf := func(env string) *kube.KusoVolumeBackup {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if err != nil || len(e.Spec.Volumes) != 1 {
			t.Fatalf("%s: %v %+v", env, err, e)
		}
		return e.Spec.Volumes[0].Backup
	}
	b := backupOf("alpha-web-production")
	if b == nil || !b.Enabled || b.Schedule != DefaultVolumeBackupSchedule || *b.RetentionDays != 7 {
		t.Fatalf("production backup = %+v", b)
	}
	if b := backupOf(staging.Name); b != nil {
		t.Errorf("staging inherited a schedule: %+v", b)
	}
	echo := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &echo}); err != nil {
		t.Fatal(err)
	}
	if b := backupOf("alpha-web-production"); b == nil || !b.Enabled {
		t.Errorf("an omitted backup block must keep the setting: %+v", b)
	}
	off := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1, Backup: &VolumeBackupPatch{}}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &off}); err != nil {
		t.Fatal(err)
	}
	if b := backupOf("alpha-web-production"); b == nil || b.Enabled {
		t.Errorf("enabled=false must turn it off: %+v", b)
	}
}

// New envs and env-group clones start without a schedule.
func TestVolumeBackup_NotInherited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := backupService(t, map[string]string{}, []kube.KusoVolume{{Name: "data", MountPath: "/data", Backup: &kube.KusoVolumeBackup{Enabled: true, Schedule: "0 1 * * *"}}})
	e, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "qa", Branch: "qa", ShareAddons: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Spec.Volumes) != 1 || e.Spec.Volumes[0].Backup != nil {
		t.Errorf("custom env volumes = %+v", e.Spec.Volumes)
	}
	src := kube.KusoServiceSpec{Volumes: []kube.KusoVolume{{Name: "data", Backup: &kube.KusoVolumeBackup{Enabled: true}}}}
	if c := cloneServiceSpec(src, "alpha", "staging"); c.Volumes[0].Backup != nil {
		t.Errorf("clone service kept the schedule: %+v", c.Volumes[0])
	}
	if src.Volumes[0].Backup == nil {
		t.Error("cloning changed the source")
	}
}

func TestVolumeBackup_Rejects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	neg := -1
	for name, b := range map[string]VolumePatch{
		"bad cron":        {Name: "data", MountPath: "/d", Backup: &VolumeBackupPatch{Enabled: true, Schedule: "nightly"}},
		"six fields":      {Name: "data", MountPath: "/d", Backup: &VolumeBackupPatch{Enabled: true, Schedule: "0 0 1 * * *"}},
		"retention":       {Name: "data", MountPath: "/d", Backup: &VolumeBackupPatch{Enabled: true, RetentionDays: &neg}},
		"ReadWriteOnePod": {Name: "data", MountPath: "/d", AccessMode: "ReadWriteOncePod", Backup: &VolumeBackupPatch{Enabled: true}},
	} {
		vols := []VolumePatch{b}
		if _, err := backupService(t, map[string]string{}, nil).PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &vols}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	vols := []VolumePatch{{Name: "data", MountPath: "/d", Backup: &VolumeBackupPatch{Enabled: true}}}
	if _, err := backupService(t, map[string]string{labelEnv: "staging"}, nil).PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &vols}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a schedule on an environment clone would never run: %v", err)
	}
}

// While kuso holds a service stopped for a volume job, its state says so
// rather than claiming someone stopped it.
func TestEnvState_VolumeHold(t *testing.T) {
	t.Parallel()
	if st, detail := deriveEnvState(envStateInput{Stopped: true, VolumeHold: true}); st != stateStopped || detail == "" || detail == "stopped via kuso stop; will not wake on traffic" {
		t.Errorf("%s %q", st, detail)
	}
}
