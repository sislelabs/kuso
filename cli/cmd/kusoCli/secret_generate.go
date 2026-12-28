package kusoCli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	secretGenLength    int
	secretGenFormat    string
	secretGenIfMissing bool
	secretGenForce     bool
)

var secretGenerateCmd = &cobra.Command{
	Use:   "generate <project> <service> KEY",
	Short: "Make a random secret on the server and store it; the value is never shown",
	Long: `Make a random value on the server and store it as a secret, for keys
like JWT_SECRET or SESSION_KEY that only need to be unguessable. The value
never leaves the server: not in this output, the logs, or an agent's
transcript. Only a fingerprint is printed, to tell two values apart.

Running it again makes a new value, and the pods roll out to pick it up;
--if-missing leaves a key that already exists alone, so it is
safe to repeat.

--length is in characters (default 32, at least 16); uuid ignores it.`,
	Example: `  kuso secret generate shop api JWT_SECRET
  kuso secret generate shop api SESSION_KEY --format base64 --length 48
  kuso secret generate shop api APP_KEY --if-missing --env staging`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		switch secretGenFormat {
		case "hex", "base64", "alnum", "uuid":
		default:
			return fmt.Errorf("--format must be hex, base64, alnum or uuid, got %q", secretGenFormat)
		}
		resp, err := api.GenerateSecret(args[0], args[1], kusoApi.GenerateSecretRequest{
			Key: args[2], Env: secretEnvFlag, Format: secretGenFormat, Length: secretGenLength,
			IfMissing: secretGenIfMissing, Force: secretGenForce,
		})
		if err == nil && resp.StatusCode() == 409 {
			if s := parseShadowed(resp.Body()); s != nil {
				return fmt.Errorf("%s is already a project-shared secret on %s; this would override it for %s. Pass --force if that's intended", s.Key, args[0], args[1])
			}
		}
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var out struct {
			Key         string `json:"key"`
			Format      string `json:"format"`
			Length      int    `json:"length"`
			Generated   bool   `json:"generated"`
			Fingerprint string `json:"fingerprint"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(out)
		}
		reach := reachOfSecret(args[0], args[1], args[2])
		if !out.Generated {
			fmt.Printf("secret %s already set on %s/%s [%s]; left as it is\n", args[2], args[0], displayService(args[1]), reach)
			return nil
		}
		fmt.Printf("secret %s generated on %s/%s [%s]: %d %s characters, %s\n", args[2], args[0], displayService(args[1]), reach, out.Length, out.Format, out.Fingerprint)
		fmt.Println("The value is stored only on the server; the service's pods are rolling out to pick it up.")
		reach.noteSeparate(cmd.ErrOrStderr())
		return nil
	},
}

func init() {
	secretCmd.AddCommand(secretGenerateCmd)
	secretGenerateCmd.Flags().IntVar(&secretGenLength, "length", 32, "length of the value in characters")
	secretGenerateCmd.Flags().StringVar(&secretGenFormat, "format", "hex", "hex, base64, alnum or uuid")
	secretGenerateCmd.Flags().BoolVar(&secretGenIfMissing, "if-missing", false, "leave the key alone when it is already set")
	secretGenerateCmd.Flags().BoolVar(&secretGenForce, "force", false, "set it even when a project-shared secret has the same key")
	_ = secretGenerateCmd.RegisterFlagCompletionFunc("format", cobra.FixedCompletions([]string{"hex", "base64", "alnum", "uuid"}, cobra.ShellCompDirectiveNoFileComp))
}
