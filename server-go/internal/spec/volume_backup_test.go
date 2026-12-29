package spec

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/kube"
)

// A volume's backup settings survive export, parse and apply, and a kuso.yml
// without them leaves the live ones alone.
func TestVolumeBackup_YAMLRoundTrip(t *testing.T) {
	t.Parallel()
	zero := 0
	want := &VolumeBackupSpec{Enabled: true, Schedule: "30 2 * * *", RetentionDays: &zero, StopDuring: true}
	if got := exportVolumeBackup(&kube.KusoVolumeBackup{Enabled: true, Schedule: "30 2 * * *", RetentionDays: &zero, StopDuring: true}); !reflect.DeepEqual(got, want) {
		t.Fatalf("export = %+v", got)
	}
	out, err := yaml.Marshal(&File{Project: "alpha", Services: []ServiceSpec{{Name: "web", Runtime: "image", Image: &ImageSpec{Repository: "x", Tag: "1"}, Volumes: []VolumeSpec{{Name: "data", MountPath: "/data", SizeGi: 1, Backup: want}}}}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := f.Services[0].Volumes[0].Backup; !reflect.DeepEqual(got, want) {
		t.Errorf("parsed = %+v\n%s", got, out)
	}
	if p := want.patch().Normalized(); !p.Enabled || *p.RetentionDays != 0 || !p.StopDuring || p.Schedule != "30 2 * * *" {
		t.Errorf("patch = %+v", p)
	}
	if (*VolumeBackupSpec)(nil).patch() != nil {
		t.Error("an omitted block must stay omitted")
	}
	on := renderKubeVolumes([]kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1, Backup: &kube.KusoVolumeBackup{Enabled: true, Schedule: "0 1 * * *"}}})
	off := renderKubeVolumes([]kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}})
	if on == off || !strings.Contains(on, "0 1 * * *") {
		t.Errorf("a plan can't show the difference: %s / %s", on, off)
	}
}
