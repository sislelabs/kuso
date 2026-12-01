package kusoCli

import (
	"strings"
	"testing"
)

func TestAddonBackupRunWait(t *testing.T) {
	fakeClock(t)
	t.Cleanup(func() { addonBackupRunWait = false })
	scriptedServer(t, []scriptedResp{
		{202, `{"job":"j1"}`},
		{200, `{"name":"j1","phase":"Running"}`},
		{200, `{"name":"j1","phase":"Succeeded"}`},
	})
	if _, err := runRoot(t, "addon-backup", "run", "p", "db", "--wait"); err != nil {
		t.Fatalf("succeeded backup: %v", err)
	}
	scriptedServer(t, []scriptedResp{
		{202, `{"job":"j2"}`},
		{200, `{"name":"j2","phase":"Failed","message":"upload denied"}`},
	})
	if _, err := runRoot(t, "addon-backup", "run", "p", "db", "--wait"); err == nil || !strings.Contains(err.Error(), "upload denied") {
		t.Fatalf("failed backup must fail the command with its reason, got %v", err)
	}
}

func TestAddonBackupRestoreWait(t *testing.T) {
	fakeClock(t)
	t.Cleanup(func() { addonBackupRestoreWait, addonBackupRestoreConfirm, addonBackupRestoreInto = false, "", "" })
	scriptedServer(t, []scriptedResp{
		{201, `{"job":"r1"}`},
		{200, `{"name":"r1","phase":"Running"}`},
		{200, `{"name":"r1","phase":"Failed","message":"ERROR: x"}`},
	})
	_, err := runRoot(t, "addon-backup", "restore", "p", "db", "p/db/k.sql.gz", "--into", "db2", "--confirm", "db2", "--wait")
	if err == nil || !strings.Contains(err.Error(), "ERROR: x") {
		t.Fatalf("got %v", err)
	}
}

func TestCronRunWait(t *testing.T) {
	fakeClock(t)
	t.Cleanup(func() { cronRunWait = false })
	scriptedServer(t, []scriptedResp{
		{202, `{"name":"c1","phase":"Running"}`},
		{200, `{"runs":[{"name":"c1","phase":"Running"}]}`},
		{200, `{"runs":[{"name":"c1","phase":"Failed","exitCode":7}]}`},
		{200, `{"lines":["boom"]}`},
	})
	_, err := runRoot(t, "cron", "run", "p", "api", "nightly", "--wait")
	if err == nil || !strings.Contains(err.Error(), "exit code 7") || exitCodeOf(err) != 7 {
		t.Fatalf("got %v, exit code %d", err, exitCodeOf(err))
	}
}
