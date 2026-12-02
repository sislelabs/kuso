package rehearsal

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"kuso/server/internal/releaserun"
)

// The sampler sidecar's script, run under bash against a psql stub: it
// queries the copy's DATABASE_URL with the unit separator, keeps sampling
// through psql failures, and exits 0 on SIGTERM so the finished Job isn't
// marked failed. Its output is what summarizeLocks reads.
func TestLockSamplerScript_SamplesUntilTerminated(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	stub := `#!/bin/bash
echo x >> "` + calls + `"
[ "$1" = "postgres://copy/app" ] && [ "$3" = "-F" ] && [ "$5" = "-c" ] || exit 3
if [ "$(wc -l < "` + calls + `")" -eq 2 ]; then echo "psql: connection refused" >&2; exit 2; fi
s=$4
now=$(date +%s)
printf 'T%s%s%s%s%s%s%s%s%s%s\n' "$s" "$now" "$s" "" "$s" "" "$s" "" "$s" ""
printf 'L%s%s%s42%sAccessExclusiveLock%spublic.orders%strue\n' "$s" "$now" "$s" "$s" "$s" "$s"
printf 'X%s%s%s42%s7%s%s\n' "$s" "$now" "$s" "$s" "$s" "$s"
`
	if err := os.WriteFile(filepath.Join(dir, "psql"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", releaserun.LockSamplerScript())
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DATABASE_URL=postgres://copy/app")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(calls)
		if strings.Count(string(b), "x") >= 3 {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("sampler made %d psql calls in 10s", strings.Count(string(b), "x"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sampler exited with %v on SIGTERM; the sidecar would fail the Job", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("sampler ignored SIGTERM past the pod's grace period")
	}
	s := summarizeLocks([]string{out.String()})
	if s.Samples < 2 || s.LongestTxS != 7 || len(s.Locks) != 1 || s.Locks[0].Table != "public.orders" {
		t.Fatalf("summary %+v of output %q", s, out.String())
	}
}
