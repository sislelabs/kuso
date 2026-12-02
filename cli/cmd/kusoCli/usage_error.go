package kusoCli

import (
	"errors"
	"strings"
)

// usageError is a mistake on the command line: -o json gives it code
// "usage" and the process exits 2, so it reads differently from a refusal.
type usageError struct{ err error }

func (e *usageError) Error() string     { return e.err.Error() }
func (e *usageError) Unwrap() error     { return e.err }
func (e *usageError) ErrorCode() string { return "usage" }

func asUsage(err error) error {
	if err == nil {
		return nil
	}
	return &usageError{err: err}
}

// cobraUsage are the starts of the argument errors cobra makes itself,
// before any command runs.
var cobraUsage = []string{
	"unknown command ",
	"unknown flag",
	"unknown shorthand flag",
	"required flag(s) ",
	"if any flags in the group ",
	"at least one of the flags in the group ",
	"invalid argument ",
	"flag needs an argument",
	"accepts ",
	"requires at least ",
}

// classifyUsage marks cobra's own argument errors as usage errors.
func classifyUsage(err error) error {
	if err == nil || errors.As(err, new(*usageError)) {
		return err
	}
	for _, p := range cobraUsage {
		if strings.HasPrefix(err.Error(), p) {
			return asUsage(err)
		}
	}
	return err
}
