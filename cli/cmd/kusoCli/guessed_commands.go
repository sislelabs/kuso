package kusoCli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// registerGuessedCommands hangs hidden aliases on the command shapes
// agents guess first (`kuso projects`, `kuso builds p svc`, `kuso addon …`).
// It runs at tree-setup time rather than in init() so every original has
// registered its flags before they are shared.
func registerGuessedCommands(root *cobra.Command) {
	if guessedRegistered {
		return
	}
	guessedRegistered = true
	root.AddCommand(
		guessAlias(getProjectsCmd, "projects"),
		guessAlias(buildListCmd, "builds <project> <service>"),
		guessAliasTree(projectAddonCmd),
	)
	projectCmd.AddCommand(guessAlias(getProjectsCmd, "list"))
	serviceCmd.AddCommand(
		guessAlias(getServicesCmd, "list <project>"),
		guessAlias(getServicesCmd, "get <project> <service>"),
	)
	for _, c := range serviceCmd.Commands() {
		if c.Name() == "get" {
			c.Args = cobra.ExactArgs(2)
		}
	}
}

var guessedRegistered bool

// guessAlias is aliasOf for a hidden alias with its own Use. It also takes
// the flags src inherits (get's -o), which aliasOf leaves behind.
func guessAlias(src *cobra.Command, use string) *cobra.Command {
	shell := aliasOf(src)
	shell.Use, shell.Aliases, shell.Hidden = use, nil, true
	shell.Annotations = src.Annotations
	shell.Flags().AddFlagSet(src.InheritedFlags())
	return shell
}

func guessAliasTree(src *cobra.Command) *cobra.Command {
	if src.Runnable() && !src.HasSubCommands() {
		return guessAlias(src, src.Use)
	}
	shell := &cobra.Command{Use: src.Use, Short: src.Short, Long: src.Long, Hidden: true}
	if src.Runnable() {
		shell.Args, shell.RunE = src.Args, src.RunE
		shell.Flags().AddFlagSet(src.Flags())
	}
	shell.PersistentFlags().AddFlagSet(src.PersistentFlags())
	for _, sub := range src.Commands() {
		child := guessAliasTree(sub)
		child.Hidden = sub.Hidden
		shell.AddCommand(child)
	}
	return shell
}

// usageArgs points `kuso usage <project>` at the per-project commands:
// usage itself is cluster-wide.
func usageArgs(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	p := args[0]
	return fmt.Errorf("kuso usage is cluster-wide and takes no project; did you mean:\n\t%-28s CPU, memory and pods now\n\t%-28s monthly cost estimate\n\t%-28s every project's share", "kuso project metrics "+p, "kuso cost "+p, "kuso usage --projects")
}
