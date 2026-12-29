package marketplace

import (
	"strings"
	"testing"

	"kuso/server/internal/spec"
)

// A stateful app from the catalog is backed up by default when there is
// somewhere to put the copies, and says so when there isn't.
func TestDefaultVolumeBackups(t *testing.T) {
	t.Parallel()
	e, err := GetEntry("vaultwarden")
	if err != nil {
		t.Fatal(err)
	}
	render := func() *spec.File {
		f, _, err := RenderTemplate(e.Manifest, e.TemplateYAML, "vault", map[string]string{"host": "vault.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := render()
	notes := DefaultVolumeBackups(f, true)
	if b := f.Services[0].Volumes[0].Backup; b == nil || !b.Enabled || len(notes) != 1 {
		t.Errorf("backup = %+v notes = %+v", b, notes)
	}
	out, err := MarshalFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.Parse(out); err != nil {
		t.Errorf("rendered spec: %v", err)
	}
	f = render()
	notes = DefaultVolumeBackups(f, false)
	if f.Services[0].Volumes[0].Backup != nil || len(notes) != 1 || !strings.Contains(notes[0].Detail, "NO backup") {
		t.Errorf("without storage: %+v %+v", f.Services[0].Volumes[0].Backup, notes)
	}
	f = render()
	f.Services[0].Volumes[0].Backup = &spec.VolumeBackupSpec{}
	if DefaultVolumeBackups(f, true); f.Services[0].Volumes[0].Backup.Enabled {
		t.Error("a template that opts out must stay out")
	}
}
