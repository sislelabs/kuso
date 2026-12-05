package kusoCli

import (
	"fmt"

	"github.com/spf13/cobra"
)

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Say whose credentials kuso sends (the Identity line of 'kuso version')",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		fmt.Fprintln(cmd.OutOrStdout(), identityLine())
		return nil
	},
}

func init() {
	rootCmd.AddCommand(whoamiCmd)
}
