//go:build !windows

package kusoCli

import (
	"os/exec"
	"syscall"
)

// detach puts the updater in its own session, so it outlives the command
// that started it and a Ctrl-C in that terminal doesn't reach it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
