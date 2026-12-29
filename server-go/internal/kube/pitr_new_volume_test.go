package kube

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A PITR-restored addon whose volume is lost gets an empty one. Its restore
// is over and its network access gone, so the init containers must let
// Postgres start empty instead of trying the restore again. Until it is
// over, an empty volume is what the restore fills.
func TestPITRRestore_NewVolumeAfterFinishedRestore(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	scripts := t.TempDir()
	for name, body := range pitrScripts(t) {
		if err := os.WriteFile(filepath.Join(scripts, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set := []string{"version=16", "restoreFrom.id=r", "restoreFrom.image=i", "restoreFrom.keySecret=k", "restoreFrom.s3Secret=s"}
	if _, ok := renderedConfigMap(t, helmTemplateAddon(t, "postgres", set...), "test-addon-restore")["finished"]; ok {
		t.Fatal("a running restore is marked finished")
	}
	mark, ok := renderedConfigMap(t, helmTemplateAddon(t, "postgres", append(set, "restoreFrom.finished=true")...), "test-addon-restore")["finished"]
	if !ok {
		t.Fatal("a finished restore is not marked")
	}
	finished := filepath.Join(scripts, "finished")
	run := func(script, data string) (string, error) {
		cmd := exec.Command("bash", filepath.Join(scripts, script))
		cmd.Env = append(os.Environ(), "LIB="+filepath.Join(scripts, "pitr-lib.sh"), "DATA="+data, "PGDATA="+data+"/pgdata", "WORK="+t.TempDir()+"/w",
			"TERMLOG="+filepath.Join(t.TempDir(), "term"), "FINISHED="+finished, "RESTORE_ID=r1", "S3_DIR="+t.TempDir(), "KEY_FILE=/nonexistent", "PG_MAJOR=16", "PITR_PREFIX=p", "GEN=g")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, s := range []string{"pitr-fetch.sh", "pitr-recover.sh"} {
		if out, err := run(s, t.TempDir()); err == nil {
			t.Errorf("%s skipped a restore that is not finished:\n%s", s, out)
		}
	}
	if err := os.WriteFile(finished, []byte(mark), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	for range 2 {
		for _, s := range []string{"pitr-fetch.sh", "pitr-recover.sh"} {
			if out, err := run(s, empty); err != nil {
				t.Errorf("%s on a new volume: %v\n%s", s, err, out)
			}
		}
		// Second round: what initdb leaves behind.
		if err := os.MkdirAll(filepath.Join(empty, "pgdata"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(empty, "pgdata", "PG_VERSION"), []byte("16"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A volume this restore did start on is still its own.
	half := t.TempDir()
	if err := os.MkdirAll(filepath.Join(half, ".kuso-restore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(half, ".kuso-restore", "in-progress"), []byte("r1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run("pitr-recover.sh", half); err == nil || !strings.Contains(out, "nothing was fetched") {
		t.Errorf("a half-restored volume was taken for a new one:\n%s", out)
	}
}
