package kusoCli

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"kuso/pkg/kusoApi"

	"github.com/spf13/cobra"
)

// Per-environment access: an ingress password and maintenance mode (the IP
// allowlist is in environment_allow_ips.go).
//
//	kuso environment access <project> <service> [--env X]
//	kuso environment protect <project> <service> [--env X] [--username u] [--password-stdin]
//	kuso environment unprotect <project> <service> [--env X]
//	kuso environment maintenance on|off <project> <service> [--env X]

var (
	envAccessEnv    string
	envAccessOutput string

	envProtectEnv           string
	envProtectUsername      string
	envProtectPasswordStdin bool
	envProtectYes           bool
	envProtectOutput        string

	envUnprotectEnv string
	envUnprotectYes bool

	envMaintenanceOnEnv        string
	envMaintenanceOnMessage    string
	envMaintenanceOnRetryAfter time.Duration
	envMaintenanceOnYes        bool
	envMaintenanceOnOutput     string
	envMaintenanceOffEnv       string
	envMaintenanceOffOutput    string
)

func checkAccessOutput(v string) error {
	if v != "json" && v != "table" && v != "" {
		return fmt.Errorf("unsupported output format %q", v)
	}
	return nil
}

var environmentAccessCmd = &cobra.Command{
	Use:   "access <project> <service>",
	Short: "Show an environment's password, IP allowlist and maintenance mode",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envAccessOutput); err != nil {
			return err
		}
		resp, err := api.GetEnvAccess(args[0], args[1], envAccessEnv)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get access: %w", err)
		}
		var a kusoApi.EnvAccess
		if err := json.Unmarshal(resp.Body(), &a); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if envAccessOutput == "json" {
			return jsonOut(a)
		}
		fmt.Print(envAccessLines(a))
		return nil
	},
}

func envAccessLines(a kusoApi.EnvAccess) string {
	pw := "off"
	if a.Password.Enabled {
		pw = "on"
		if a.Password.Username != "" {
			pw += " (user " + a.Password.Username + ")"
		} else if a.Password.Source == "project" {
			pw += " (set on the project)"
		}
	}
	m := "off"
	if a.Maintenance.Enabled {
		m = "on"
		if a.Maintenance.RetryAfterSeconds > 0 {
			m += fmt.Sprintf(" (retry after %s)", time.Duration(a.Maintenance.RetryAfterSeconds)*time.Second)
		}
		if a.Maintenance.Message != "" {
			m += ": " + a.Maintenance.Message
		}
	}
	return "password:    " + pw + "\nallowed ips: " + allowListLine(a.IPAllowList) + "\nmaintenance: " + m + "\n"
}

var environmentProtectCmd = &cobra.Command{
	Use:   "protect <project> <service>",
	Short: "Put a password in front of one environment",
	Long: `Require a username and password (HTTP basic auth) on every public host of one
environment. Other environments are not affected, and pods don't restart.

Without --password-stdin a password is generated and printed once; only its
hash is stored. Running it again replaces the password.

Requests then use the Authorization header for this password, and it is removed
before they reach the app: an API on this environment that expects its own
Authorization header (a bearer token) stops working, and so do webhooks. An IP
allowlist (kuso environment allow-ips) leaves the header alone. Traffic inside
the cluster is not affected.`,
	Example: `  kuso environment protect shop web --env staging
  pass show shop/staging | kuso environment protect shop web --env staging --username team --password-stdin`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envProtectOutput); err != nil {
			return err
		}
		req := kusoApi.EnvPasswordRequest{Username: envProtectUsername}
		if envProtectPasswordStdin {
			pw, err := resolveSecretValue("-", true, "")
			if err != nil {
				return err
			}
			if pw == "" {
				return fmt.Errorf("--password-stdin: stdin was empty")
			}
			req.Password = pw
		}
		if envProtectEnv == "production" {
			if err := confirmDestructive(envProtectYes,
				fmt.Sprintf("Put a password in front of %s/%s production? Visitors without it get a 401.", args[0], args[1])); err != nil {
				return err
			}
		}
		resp, err := api.SetEnvPassword(args[0], args[1], envProtectEnv, req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("protect environment: %w", err)
		}
		var out kusoApi.EnvPasswordResult
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if envProtectOutput == "json" {
			return jsonOut(out)
		}
		fmt.Printf("%s/%s env %s now asks for a password\n", args[0], args[1], envProtectEnv)
		fmt.Printf("  username  %s\n", out.Username)
		if out.Generated {
			fmt.Printf("  password  %s\n  shown once; kuso stores only its hash\n", out.Password)
		}
		return nil
	},
}

var environmentUnprotectCmd = &cobra.Command{
	Use:   "unprotect <project> <service>",
	Short: "Remove an environment's password",
	Long: `Remove the password from one environment. Its hosts become public as soon as the
ingress updates.`,
	Example: `  kuso environment unprotect shop web --env staging`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(envUnprotectYes,
			fmt.Sprintf("Remove the password from %s/%s env %s? Its hosts become public.", args[0], args[1], envUnprotectEnv)); err != nil {
			return err
		}
		resp, err := api.ClearEnvPassword(args[0], args[1], envUnprotectEnv)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("unprotect environment: %w", err)
		}
		fmt.Printf("%s/%s env %s is public\n", args[0], args[1], envUnprotectEnv)
		return nil
	},
}

var environmentMaintenanceCmd = &cobra.Command{
	Use:   "maintenance",
	Short: "Turn an environment's maintenance page on or off",
}

var environmentMaintenanceOnCmd = &cobra.Command{
	Use:   "on <project> <service>",
	Short: "Answer visitors with a 503 maintenance page; pods keep running",
	Long: `Answer every public request to one environment with a 503 maintenance page.
Pods keep running and traffic inside the cluster is not affected. Uptime checks
pause. Requests don't wake a sleeping environment.

WebSockets opened before stay open. Running it again updates the message.`,
	Example: `  kuso environment maintenance on shop web --env production --message "Back at 14:00 UTC" --retry-after 30m`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envMaintenanceOnOutput); err != nil {
			return err
		}
		if err := confirmDestructive(envMaintenanceOnYes,
			fmt.Sprintf("Put %s/%s env %s in maintenance? Visitors will get a 503 until you turn it off.", args[0], args[1], envMaintenanceOnEnv)); err != nil {
			return err
		}
		return setEnvMaintenance(args[0], args[1], envMaintenanceOnEnv, envMaintenanceOnOutput, kusoApi.EnvMaintenance{
			Enabled:           true,
			Message:           envMaintenanceOnMessage,
			RetryAfterSeconds: int(envMaintenanceOnRetryAfter / time.Second),
		})
	},
}

var environmentMaintenanceOffCmd = &cobra.Command{
	Use:     "off <project> <service>",
	Short:   "Serve the app again",
	Example: `  kuso environment maintenance off shop web --env production`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envMaintenanceOffOutput); err != nil {
			return err
		}
		return setEnvMaintenance(args[0], args[1], envMaintenanceOffEnv, envMaintenanceOffOutput, kusoApi.EnvMaintenance{})
	},
}

func setEnvMaintenance(project, service, env, output string, req kusoApi.EnvMaintenance) error {
	resp, err := api.SetEnvMaintenance(project, service, env, req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("set maintenance: %w", err)
	}
	var out kusoApi.EnvMaintenance
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if output == "json" {
		return jsonOut(out)
	}
	if out.Enabled {
		fmt.Printf("%s/%s env %s is in maintenance: visitors get a 503. Run 'kuso environment maintenance off %s %s --env %s' to serve it again.\n",
			project, service, env, project, service, env)
		return nil
	}
	fmt.Printf("%s/%s env %s serves traffic again\n", project, service, env)
	return nil
}

// envAccessLabel is the ACCESS cell: "password", "maintenance", both, or "".
func envAccessLabel(spec map[string]any) string {
	var parts []string
	if asString(spec["basicAuthSecret"]) != "" {
		parts = append(parts, "password")
	}
	if len(mapAt(spec, "ipAllowList")) > 0 {
		parts = append(parts, "ip allowlist")
	}
	if envInMaintenance(spec) {
		parts = append(parts, "maintenance")
	}
	return strings.Join(parts, ", ")
}

func envInMaintenance(spec map[string]any) bool {
	on, _ := mapAt(spec, "maintenance")["enabled"].(bool)
	return on
}

func init() {
	environmentCmd.AddCommand(environmentAccessCmd, environmentProtectCmd, environmentUnprotectCmd, environmentMaintenanceCmd)
	environmentMaintenanceCmd.AddCommand(environmentMaintenanceOnCmd, environmentMaintenanceOffCmd)

	const envHelp = "environment (production, staging, ...)"
	environmentAccessCmd.Flags().StringVar(&envAccessEnv, "env", "production", envHelp)
	environmentAccessCmd.Flags().StringVarP(&envAccessOutput, "output", "o", "table", "output format: table|json")

	environmentProtectCmd.Flags().StringVar(&envProtectEnv, "env", "production", envHelp)
	environmentProtectCmd.Flags().StringVar(&envProtectUsername, "username", "", "username (default visitor)")
	environmentProtectCmd.Flags().BoolVar(&envProtectPasswordStdin, "password-stdin", false, "read the password from stdin instead of generating one (8 characters or more)")
	environmentProtectCmd.Flags().BoolVarP(&envProtectYes, "yes", "y", false, "skip the confirmation prompt")
	environmentProtectCmd.Flags().StringVarP(&envProtectOutput, "output", "o", "table", "output format: table|json")

	environmentUnprotectCmd.Flags().StringVar(&envUnprotectEnv, "env", "production", envHelp)
	environmentUnprotectCmd.Flags().BoolVarP(&envUnprotectYes, "yes", "y", false, "skip the confirmation prompt")

	environmentMaintenanceOnCmd.Flags().StringVar(&envMaintenanceOnEnv, "env", "production", envHelp)
	environmentMaintenanceOnCmd.Flags().StringVar(&envMaintenanceOnMessage, "message", "", "text shown on the page (280 characters or fewer)")
	environmentMaintenanceOnCmd.Flags().DurationVar(&envMaintenanceOnRetryAfter, "retry-after", 0, "Retry-After sent to clients, e.g. 30m (default 5m)")
	environmentMaintenanceOnCmd.Flags().BoolVarP(&envMaintenanceOnYes, "yes", "y", false, "skip the confirmation prompt")
	environmentMaintenanceOnCmd.Flags().StringVarP(&envMaintenanceOnOutput, "output", "o", "table", "output format: table|json")

	environmentMaintenanceOffCmd.Flags().StringVar(&envMaintenanceOffEnv, "env", "production", envHelp)
	environmentMaintenanceOffCmd.Flags().StringVarP(&envMaintenanceOffOutput, "output", "o", "table", "output format: table|json")
}
