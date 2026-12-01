package backup

import (
	"os"
	"path/filepath"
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
