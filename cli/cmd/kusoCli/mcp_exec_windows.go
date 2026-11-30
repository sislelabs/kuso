//go:build windows

package kusoCli

import (
	"fmt"
	"os"
	"os/exec"
)

func execMCP(bin string, args, env []string) error {
	c := exec.Command(bin, args...)
	c.Env = env
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("run %s: %w", bin, err)
	}
	return nil
}
