package kusoCli

import (
	"fmt"
	"os"
	"strings"
)

// readSecretArg resolves a credential given as value ("-" reads stdin) or as
// a file path. A literal still works, with a warning: it stays in the shell
// history and shows in the process list.
func readSecretArg(what, value, file string) (string, error) {
	switch {
	case value != "" && file != "":
		return "", fmt.Errorf("give %s once: on stdin, or from a file", what)
	case value == "" && file == "":
		return "", nil
	case value != "" && value != "-":
		fmt.Fprintf(os.Stderr, "warning: %s on the command line stays in the shell history and other users of this machine can see it; pass - and pipe it in, or use the -file flag\n", what)
		return value, nil
	case value == "-":
		file = "-"
	}
	v, err := readValueFrom(file)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", what, err)
	}
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("%s is empty", what)
	}
	return v, nil
}

// secretArg is readSecretArg for a required positional argument.
func secretArg(what string, args []string, file string) (string, error) {
	value := ""
	if len(args) > 0 {
		value = args[0]
	}
	v, err := readSecretArg(what, value, file)
	if err == nil && v == "" {
		err = fmt.Errorf("%s is required: pass - to read it from stdin, or a file", what)
	}
	return v, err
}
