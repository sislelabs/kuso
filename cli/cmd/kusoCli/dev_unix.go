//go:build !windows

package kusoCli

import (
	"os"
	"os/exec"
	"syscall"
)

// prepareChild gives a non-interactive command its own process group, so a
// signal reaches what it spawned (npm's node). An interactive one stays in
// the terminal's foreground group, which Ctrl-C reaches by itself.
func prepareChild(c *exec.Cmd, interactive bool) {
	if !interactive {
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
}

func signalChild(c *exec.Cmd, s os.Signal, interactive bool) {
	sig, ok := s.(syscall.Signal)
	if !ok {
		return
	}
	pid := c.Process.Pid
	if !interactive {
		pid = -pid
	}
	_ = syscall.Kill(pid, sig)
}

// childSignalCode is the shell's exit code for a command a signal ended.
func childSignalCode(c *exec.Cmd) int {
	if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return 1
}
