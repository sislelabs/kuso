package kusoCli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

//	kuso environment allow-ips <project> <service> --ip CIDR [--ip CIDR] [--env X]
//	kuso environment allow-ips <project> <service> --clear [--env X]
//	kuso project previews access|protect|unprotect <project>

var (
	allowIPsEnv    string
	allowIPsRanges []string
	allowIPsProxy  bool
	allowIPsClear  bool
	allowIPsYes    bool
	allowIPsOutput string

	previewsAccessOutput         string
	previewsProtectUsername      string
	previewsProtectPasswordStdin bool
	previewsProtectOutput        string
	previewsUnprotectYes         bool
)

var environmentAllowIPsCmd = &cobra.Command{
	Use:   "allow-ips <project> <service>",
	Short: "Let only some addresses reach one environment",
	Long: `Answer 403 on every public host of one environment unless the client's address
is in the list. --ip replaces the whole list. Other environments are not
affected, pods don't restart, and the Authorization header is left alone, so
APIs and webhooks from listed addresses keep working. Combined with a password
(kuso environment protect) both are required.

Refused where the ingress doesn't see real client addresses; the error says
what to change. With --behind-proxy the client is the last X-Forwarded-For
entry, for an environment reached through a proxy Traefik trusts (Cloudflare):
then clients that skip the proxy are refused.`,
	Example: `  kuso environment allow-ips shop web --env staging --ip 203.0.113.7 --ip 198.51.100.0/24
  kuso environment allow-ips shop web --env staging --clear`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(allowIPsOutput); err != nil {
			return err
		}
		if allowIPsClear == (len(allowIPsRanges) > 0) {
			return fmt.Errorf("pass --ip (repeatable) or --clear")
		}
		if allowIPsClear {
			if err := confirmDestructive(allowIPsYes,
				fmt.Sprintf("Let every address reach %s/%s env %s?", args[0], args[1], allowIPsEnv)); err != nil {
				return err
			}
			resp, err := api.ClearEnvIPAllowList(args[0], args[1], allowIPsEnv)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("clear IP allowlist: %w", err)
			}
			fmt.Printf("%s/%s env %s has no IP allowlist\n", args[0], args[1], allowIPsEnv)
			return nil
		}
		if allowIPsEnv == "production" {
			if err := confirmDestructive(allowIPsYes,
				fmt.Sprintf("Limit %s/%s production to %s? Everyone else gets a 403.", args[0], args[1], strings.Join(allowIPsRanges, ", "))); err != nil {
				return err
			}
		}
		resp, err := api.SetEnvIPAllowList(args[0], args[1], allowIPsEnv, kusoApi.EnvIPAllowListRequest{Ranges: allowIPsRanges, BehindProxy: allowIPsProxy})
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("set IP allowlist: %w", err)
		}
		var out kusoApi.EnvIPAllowList
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if allowIPsOutput == "json" {
			return jsonOut(out)
		}
		fmt.Printf("%s/%s env %s will answer %s only, once the ingress has the rule.\n'kuso environment access %s %s --env %s' shows when it is in place.\n",
			args[0], args[1], allowIPsEnv, strings.Join(out.Ranges, ", "), args[0], args[1], allowIPsEnv)
		return nil
	},
}

// allowListLine is the IP allowlist row of 'environment access'.
func allowListLine(l kusoApi.EnvIPAllowList) string {
	if !l.Enabled {
		return "off"
	}
	s := strings.Join(l.Ranges, ", ")
	if l.BehindProxy {
		s += " (through a proxy)"
	}
	if !l.Applied {
		s += " (NOT in place yet: the ingress doesn't carry the rule; if this lasts, the operator is older than the server)"
	}
	reason := l.DirectReason
	if l.BehindProxy {
		reason = l.ProxyReason
	}
	if reason != "" {
		s += "\n             warning: " + reason
	}
	return s
}

var projectPreviewsCmd = &cobra.Command{
	Use:   "previews",
	Short: "A project's PR previews and branch environments: list them, put a password in front",
}

var projectPreviewsAccessCmd = &cobra.Command{
	Use:   "access <project>",
	Short: "Show whether previews ask for a password",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkAccessOutput(previewsAccessOutput); err != nil {
			return err
		}
		resp, err := api.GetPreviewPassword(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get preview password: %w", err)
		}
		var p kusoApi.PreviewPassword
		if err := json.Unmarshal(resp.Body(), &p); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if previewsAccessOutput == "json" {
			return jsonOut(p)
		}
		fmt.Print(previewPasswordLine(p))
		return nil
	},
}

func previewPasswordLine(p kusoApi.PreviewPassword) string {
	if !p.Enabled {
		return fmt.Sprintf("password: off (%d live previews are public)\n", p.Total)
	}
	s := "password: on"
	if p.Username != "" {
		s += " (user " + p.Username + ")"
	} else if p.Source == "secret" {
		s += " (Secret " + p.Secret + ")"
	}
	return s + fmt.Sprintf(", in front of %d of %d live previews\n", p.Previews, p.Total)
}

var projectPreviewsProtectCmd = &cobra.Command{
	Use:   "protect <project>",
	Short: "Put a password in front of every PR preview",
	Long: `Require a username and password (HTTP basic auth) on every PR preview of the
project, the live ones included. kuso makes and stores the htpasswd Secret.

Without --password-stdin a password is generated and printed once; only its
hash is stored. Running it again replaces the password. Like 'kuso environment
protect' it uses the Authorization header, so an API that expects its own stops
working on previews.`,
	Example: `  kuso project previews protect shop
  pass show shop/previews | kuso project previews protect shop --username team --password-stdin`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkAccessOutput(previewsProtectOutput); err != nil {
			return err
		}
		req := kusoApi.EnvPasswordRequest{Username: previewsProtectUsername}
		if previewsProtectPasswordStdin {
			pw, err := resolveSecretValue("-", true, "")
			if err != nil {
				return err
			}
			if pw == "" {
				return fmt.Errorf("--password-stdin: stdin was empty")
			}
			req.Password = pw
		}
		resp, err := api.SetPreviewPassword(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("protect previews: %w", err)
		}
		var out kusoApi.EnvPasswordResult
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if previewsProtectOutput == "json" {
			return jsonOut(out)
		}
		fmt.Printf("previews of %s now ask for a password\n  username  %s\n", args[0], out.Username)
		if out.Generated {
			fmt.Printf("  password  %s\n  shown once; kuso stores only its hash\n", out.Password)
		}
		return nil
	},
}

var projectPreviewsUnprotectCmd = &cobra.Command{
	Use:     "unprotect <project>",
	Short:   "Make the project's previews public",
	Example: `  kuso project previews unprotect shop`,
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := confirmDestructive(previewsUnprotectYes,
			fmt.Sprintf("Remove the password from previews of %s? They become public.", args[0])); err != nil {
			return err
		}
		resp, err := api.ClearPreviewPassword(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("unprotect previews: %w", err)
		}
		fmt.Printf("previews of %s are public\n", args[0])
		return nil
	},
}

func init() {
	environmentCmd.AddCommand(environmentAllowIPsCmd)
	f := environmentAllowIPsCmd.Flags()
	f.StringVar(&allowIPsEnv, "env", "production", "environment (production, staging, ...)")
	f.StringArrayVar(&allowIPsRanges, "ip", nil, "address or CIDR range that may connect (repeatable; replaces the list)")
	f.BoolVar(&allowIPsProxy, "behind-proxy", false, "clients come through a proxy Traefik trusts")
	f.BoolVar(&allowIPsClear, "clear", false, "remove the list")
	f.BoolVarP(&allowIPsYes, "yes", "y", false, "skip the confirmation prompt")
	f.StringVarP(&allowIPsOutput, "output", "o", "table", "output format: table|json")

	projectCmd.AddCommand(projectPreviewsCmd)
	projectPreviewsCmd.AddCommand(projectPreviewsAccessCmd, projectPreviewsProtectCmd, projectPreviewsUnprotectCmd)
	projectPreviewsAccessCmd.Flags().StringVarP(&previewsAccessOutput, "output", "o", "table", "output format: table|json")
	projectPreviewsProtectCmd.Flags().StringVar(&previewsProtectUsername, "username", "", "username (default visitor)")
	projectPreviewsProtectCmd.Flags().BoolVar(&previewsProtectPasswordStdin, "password-stdin", false, "read the password from stdin instead of generating one (8 characters or more)")
	projectPreviewsProtectCmd.Flags().StringVarP(&previewsProtectOutput, "output", "o", "table", "output format: table|json")
	projectPreviewsUnprotectCmd.Flags().BoolVarP(&previewsUnprotectYes, "yes", "y", false, "skip the confirmation prompt")
}
