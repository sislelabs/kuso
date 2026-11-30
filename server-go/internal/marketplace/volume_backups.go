package marketplace

import (
	"fmt"
	"strings"

	"kuso/server/internal/spec"
)

// DefaultVolumeBackups turns on nightly backups for every volume the template
// doesn't decide about, when the instance has somewhere to put them. The
// notes say which way it went.
func DefaultVolumeBackups(f *spec.File, configured bool) []Note {
	var notes []Note
	for si := range f.Services {
		s := &f.Services[si]
		var on, off []string
		for vi := range s.Volumes {
			v := &s.Volumes[vi]
			if v.Backup == nil && configured {
				v.Backup = &spec.VolumeBackupSpec{Enabled: true}
			}
			if v.Backup != nil && v.Backup.Enabled {
				on = append(on, v.Name)
			} else if v.Backup == nil {
				off = append(off, v.Name)
			}
		}
		if len(on) > 0 {
			notes = append(notes, Note{Kind: "info", Detail: fmt.Sprintf("volume %s of %s is backed up nightly", strings.Join(on, ", "), s.Name)})
		}
		if len(off) > 0 {
			notes = append(notes, Note{Kind: "info", Detail: fmt.Sprintf("volume %s of %s has NO backup: this instance has no backup storage", strings.Join(off, ", "), s.Name)})
		}
	}
	return notes
}
