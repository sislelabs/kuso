package kube

import (
	"os/exec"
	"strings"
	"sync"
	"testing"

	"kuso/server/internal/testsh"
)

var helmRuns sync.Map // args -> func() ([]byte, error)

// helmRun runs helm once per distinct command line. Skips t without helm.
func helmRun(t testing.TB, args ...string) ([]byte, error) {
	t.Helper()
	testsh.SkipUnderRace(t)
	bin, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH; skipping chart render test")
	}
	run, _ := helmRuns.LoadOrStore(strings.Join(args, "\x00"), sync.OnceValues(func() ([]byte, error) {
		return exec.Command(bin, args...).CombinedOutput()
	}))
	return run.(func() ([]byte, error))()
}
