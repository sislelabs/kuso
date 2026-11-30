//go:build !windows

package kusoCli

import (
	"fmt"
	"syscall"
)

// execMCP replaces this process, so signals and stdio belong to kuso-mcp.
func execMCP(bin string, args, env []string) error {
	return fmt.Errorf("run %s: %w", bin, syscall.Exec(bin, append([]string{bin}, args...), env))
}
