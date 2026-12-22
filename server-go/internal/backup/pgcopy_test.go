package backup

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// An upgrade must count the postgres database as data exactly when a backup
// does, or it leaves behind what the backup would have kept.
func TestUpgradeScript_MaintenanceDatabaseLikeBackup(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "templates", "backup-cronjob.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), hasUserRelationsSQL) {
		t.Error("backup-cronjob.yaml tests the postgres database another way")
	}
	if !strings.Contains(UpgradeScript(), shellQuote(hasUserRelationsSQL)) {
		t.Error("the upgrade does not look at the postgres database")
	}
}

// code-1: the backup image's busybox awk casts %d to a 32-bit C int, so a
// byte or row count past 2 GiB printed as -2147483648 on amd64. The host's
// awk doesn't, so look for the pattern itself.
func TestScripts_NoAwkInt32(t *testing.T) {
	re := regexp.MustCompile(`printf "[^"]*%[di]`)
	for _, dir := range []string{"../../../operator/helm-charts", "../../../build", "."} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, l := range strings.Split(string(raw), "\n") {
				// "{{ printf": the template's own.
				if re.MatchString(l) && !strings.Contains(l, "{{") {
					t.Errorf("%s: %s: print the operands and add them in the shell", path, l)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
