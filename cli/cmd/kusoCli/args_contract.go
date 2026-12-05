package kusoCli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// enforceArgContracts makes every pure group command (subcommands, no
// Run of its own) reject stray positionals. Cobra's default for a
// non-root group is to print help and exit 0 on `kuso get bogusxyz`,
// which scripts read as success. A bare `kuso get` still prints help.
func enforceArgContracts(root *cobra.Command) {
	registerGuessedCommands(root)
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c != root && c.HasSubCommands() && !c.Runnable() {
			c.Args = unknownSubcommand
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations[groupOnly] = "1"
			c.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
		} else if c.Runnable() && c.Args != nil && c.Annotations[argsUsageWrapped] == "" {
			c.Args = withUsageLine(c.Args)
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations[argsUsageWrapped] = "1"
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
	resolveEnvCopies(root)
	resolveAddonEnvs(root)
	aliasWaitTimeouts(root)
	enforceOutputContracts(root)
	// Last: it wraps the PreRunE the steps above set.
	guardFlagValues(root)
}

// aliasWaitTimeouts lets --timeout and --wait-timeout stand for each other
// wherever a command has one of them for how long it waits.
func aliasWaitTimeouts(c *cobra.Command) {
	for from, to := range map[string]string{"timeout": "wait-timeout", "wait-timeout": "timeout"} {
		f := c.Flags().Lookup(from)
		if f == nil || f.Hidden || f.Value.Type() != "duration" || c.Flags().Lookup(to) != nil {
			continue
		}
		c.Flags().VarPF(f.Value, to, "", f.Usage).Hidden = true
	}
	for _, sub := range c.Commands() {
		aliasWaitTimeouts(sub)
	}
}

func unknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	msg := fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath())
	if s := cmd.SuggestionsFor(args[0]); len(s) > 0 {
		msg += "\n\nDid you mean this?\n\t" + strings.Join(s, "\n\t")
	}
	return asUsage(fmt.Errorf("%s\nRun '%s --help' for usage", msg, cmd.CommandPath()))
}

// guessedVerbs are words agents put where a command with subcommands
// takes a project (`kuso run status p r`).
var guessedVerbs = map[string]bool{"status": true, "show": true, "get": true, "logs": true, "log": true, "wait": true, "describe": true, "info": true, "view": true, "ls": true, "help": true}

// refuseSubcommandWord refuses a project argument that is a guessed or
// mistyped subcommand of cmd, so it isn't taken as a project name.
func refuseSubcommandWord(cmd *cobra.Command, word string) error {
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	if !guessedVerbs[word] && (len(word) < 4 || len(cmd.SuggestionsFor(word)) == 0) {
		return nil
	}
	var subs []string
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			subs = append(subs, c.Name())
		}
	}
	return asUsage(fmt.Errorf("unknown command %q for %q (its subcommands: %s)\nUsage: %s",
		word, cmd.CommandPath(), strings.Join(subs, ", "), cmd.UseLine()))
}

const (
	argsUsageWrapped = "kuso.args-usage-wrapped"
	// groupOnly marks a command that only holds subcommands.
	groupOnly = "kuso.group-only"
)

// nonEmptyArgs refuses an empty positional: it reaches the API as an empty
// path segment and comes back as a bare "No API route" 404.
func nonEmptyArgs(cmd *cobra.Command, args []string) error {
	names := strings.Fields(strings.TrimPrefix(cmd.Use, cmd.Name()))
	for i, a := range args {
		if strings.TrimSpace(a) != "" {
			continue
		}
		name := fmt.Sprintf("argument %d", i+1)
		if i < len(names) {
			name = names[i]
		}
		return fmt.Errorf("%s is empty", name)
	}
	return nil
}

// withUsageLine appends the command's usage line to an arg-count error.
// Root has SilenceUsage set, so without this a wrong arg count prints only
// cobra's bare "accepts 2 arg(s), received 1".
func withUsageLine(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validate(cmd, args); err != nil {
			return asUsage(fmt.Errorf("%w\nUsage: %s", err, cmd.UseLine()))
		}
		return nil
	}
}
