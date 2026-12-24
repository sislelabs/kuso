package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso instance-secret` — instance-wide env vars. Admin-only. Auto-
// mounted into every service in every project via envFromSecrets.

var instanceSecretCmd = &cobra.Command{
	Use:     "instance-secret",
	Aliases: []string{"instance-secrets", "isec"},
	Short:   "Manage instance-wide shared secrets (admin only)",
}

var instanceSecretListCmd = &cobra.Command{
	Use:     "list",
	Args:    cobra.NoArgs,
	Aliases: []string{"ls"},
	Short:   "List instance secret keys (values are write-only)",
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListInstanceSecrets()
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(body.Keys)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"KEY"})
			for _, k := range body.Keys {
				t.Append([]string{k})
			}
			t.Render()
			return nil
		}
	},
}

var instanceSecretSetCmd = &cobra.Command{
	Use:   "set <KEY=VALUE|KEY=-|KEY>",
	Short: "Upsert an instance secret",
	Long: `Upsert an instance secret. KEY=- reads the value from stdin and
KEY --from-file <path> reads it from a file, which keeps it out of shell
history and the process list.`,
	Args: cobra.ExactArgs(1),
	Example: `  kuso instance-secret set SENTRY_DSN=https://abc@sentry.io/123
  pbpaste | kuso instance-secret set DATADOG_API_KEY=-`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		key, value, err := splitSecretKV(args[0], instanceSecretSetFromFile)
		if err != nil {
			return err
		}
		req := kusoApi.SetInstanceSecretRequest{Key: key, Value: value}
		resp, err := api.SetInstanceSecret(req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("instance secret %s set\n", req.Key)
		return nil
	},
}

var instanceSecretUnsetYes bool

var instanceSecretUnsetCmd = &cobra.Command{
	Use:     "unset <KEY>",
	Aliases: []string{"rm", "delete"},
	Short:   "Remove an instance secret",
	Long: "Remove an instance secret.\n\n" +
		"Every service subscribed to the key (across ALL projects) loses it,\n" +
		"and the value is NOT recoverable from kuso once removed — re-add it\n" +
		"from your own records.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListInstanceSecrets()
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if !slices.Contains(body.Keys, args[0]) {
			return fmt.Errorf("no instance secret %s", args[0])
		}
		if err := confirmDestructive(instanceSecretUnsetYes,
			fmt.Sprintf("Remove instance secret %s? Every subscribed service (across all projects) loses it and the value is not recoverable.",
				args[0])); err != nil {
			return err
		}
		resp, err = api.UnsetInstanceSecret(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("instance secret %s removed\n", args[0])
		return nil
	},
}

func init() {
	rootCmd.AddCommand(instanceSecretCmd)
	instanceSecretCmd.AddCommand(instanceSecretListCmd)
	instanceSecretListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	instanceSecretCmd.AddCommand(instanceSecretSetCmd)
	instanceSecretSetCmd.Flags().StringVar(&instanceSecretSetFromFile, "from-file", "", "read the value from this `path`")
	instanceSecretUnsetCmd.Flags().BoolVarP(&instanceSecretUnsetYes, "yes", "y", false, "skip the confirmation prompt")
	instanceSecretCmd.AddCommand(instanceSecretUnsetCmd)
}
