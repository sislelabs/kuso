package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// A load with no RDB in the work dir used to start an empty private server
// and empty the destination to match it.
func TestRedisLoadScript_MissingBackupTouchesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	testsh.Stub(t, filepath.Join(bin, "redis-server"), "#!/bin/sh\necho server >> "+calls+"\n")
	testsh.Stub(t, filepath.Join(bin, "redis-cli"), "#!/bin/sh\necho \"cli $*\" >> "+calls+"\ncase \"$*\" in *ping) echo PONG;; *) exit 1;; esac\n")

	cmd := testsh.Command(t, strings.ReplaceAll(RedisLoadScript, RedisWorkDir, dir))
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "REDIS_PASSWORD=pw", "REDIS_HOST=db"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "the database was NOT touched") {
		t.Errorf("err = %v, output:\n%s", err, out)
	}
	if got, _ := os.ReadFile(calls); len(got) > 0 {
		t.Errorf("the loader went on without a backup file:\n%s", got)
	}
}
