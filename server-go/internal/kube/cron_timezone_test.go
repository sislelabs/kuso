package kube

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The apiserver looks a zone up in the host's tzdata, which minimal server
// images don't have; it then refuses the CronJob and with it the whole helm
// release. Only UTC is known without it.
func TestCronJobsNameNoZoneButUTC(t *testing.T) {
	zone := regexp.MustCompile(`(?m)^\s*timeZone:\s*(.+?)\s*$`)
	found := 0
	for _, root := range []string{"../../../deploy", "../../../operator/helm-charts"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range zone.FindAllStringSubmatch(string(raw), -1) {
				found++
				if m[1] != "UTC" {
					t.Errorf("%s: timeZone %s", path, m[1])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Error("no timeZone found: the paths are wrong")
	}
}
