//go:build windows

package kusoCli

import (
	"os"
	"os/exec"
)

func prepareChild(*exec.Cmd, bool) {}

// Windows can't signal another process; the console already sent Ctrl-C.
func signalChild(c *exec.Cmd, _ os.Signal, _ bool) { _ = c.Process.Kill() }

func childSignalCode(*exec.Cmd) int { return 1 }
