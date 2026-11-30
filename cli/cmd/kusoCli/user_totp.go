// `kuso user totp`: two-factor login for your own account, and the admin
// reset for someone who lost theirs.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	totpOutput string
	totpYes    bool
)

var userTOTPCmd = &cobra.Command{
	Use:   "totp",
	Short: "Two-factor login (authenticator app codes)",
	Long: `Two-factor login for accounts that sign in with a password. It is asked
for after the password, in the dashboard and by 'kuso login'. API tokens and
GitHub or OAuth2 sign-ins are not affected.`,
}

func totpCall(resp *resty.Response, err error, what string, out any) error {
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(resp.Body(), out); err != nil {
		return fmt.Errorf("%s: decode response: %w", what, err)
	}
	return nil
}

func promptHidden(label string) (string, error) {
	if !stdinIsTTYFn() {
		return "", fmt.Errorf("no terminal to prompt on; run this interactively")
	}
	fmt.Fprint(os.Stderr, label)
	b, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func promptCode(label string) (string, error) {
	if !stdinIsTTYFn() {
		return "", fmt.Errorf("no terminal to prompt on; run this interactively")
	}
	code := strings.TrimSpace(promptLine(label, "", ""))
	if code == "" {
		return "", fmt.Errorf("no code given")
	}
	return code, nil
}

func printRecoveryCodes(codes []string) {
	fmt.Println("Recovery codes. Each works once in place of a code; they are not shown again:")
	for _, c := range codes {
		fmt.Println("  " + c)
	}
}

var userTOTPStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show whether your account has two-factor login",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var st struct {
			Enabled       bool `json:"enabled"`
			RecoveryCodes int  `json:"recoveryCodes"`
			HasPassword   bool `json:"hasPassword"`
		}
		resp, err := api.TOTPStatus()
		if err := totpCall(resp, err, "two-factor status", &st); err != nil {
			return err
		}
		if totpOutput == "json" {
			return jsonOut(st)
		}
		switch {
		case st.Enabled:
			fmt.Printf("two-factor login is on, %d recovery codes left\n", st.RecoveryCodes)
		case !st.HasPassword:
			fmt.Println("two-factor login is off (this account has no password; it signs in through its provider)")
		default:
			fmt.Println("two-factor login is off")
		}
		return nil
	},
}

var userTOTPEnableCmd = &cobra.Command{
	Use:     "enable",
	Aliases: []string{"enroll"},
	Short:   "Turn on two-factor login for your account",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		pass, err := promptHidden("Current password: ")
		if err != nil {
			return err
		}
		var en struct {
			Secret string `json:"secret"`
			URI    string `json:"uri"`
		}
		resp, err := api.TOTPEnroll(pass)
		if err := totpCall(resp, err, "enable two-factor", &en); err != nil {
			return err
		}
		fmt.Printf("Add this key to your authenticator app:\n  %s\nor open:\n  %s\n", en.Secret, en.URI)
		code, err := promptCode("Code from the app")
		if err != nil {
			return err
		}
		var out struct {
			RecoveryCodes []string `json:"recoveryCodes"`
		}
		resp, err = api.TOTPConfirm(code)
		if err := totpCall(resp, err, "confirm two-factor", &out); err != nil {
			return err
		}
		fmt.Println("Two-factor login is on.")
		printRecoveryCodes(out.RecoveryCodes)
		return nil
	},
}

var userTOTPRecoveryCmd = &cobra.Command{
	Use:   "recovery-codes",
	Short: "Replace your recovery codes",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		code, err := promptCode("Code from the app, or a recovery code")
		if err != nil {
			return err
		}
		var out struct {
			RecoveryCodes []string `json:"recoveryCodes"`
		}
		resp, err := api.TOTPRecoveryCodes(code)
		if err := totpCall(resp, err, "replace recovery codes", &out); err != nil {
			return err
		}
		printRecoveryCodes(out.RecoveryCodes)
		return nil
	},
}

var userTOTPDisableCmd = &cobra.Command{
	Use:   "disable",
	Short: "Turn off two-factor login for your account",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		pass, err := promptHidden("Current password: ")
		if err != nil {
			return err
		}
		code, err := promptCode("Code from the app, or a recovery code")
		if err != nil {
			return err
		}
		resp, err := api.TOTPDisable(pass, code)
		if err := totpCall(resp, err, "disable two-factor", nil); err != nil {
			return err
		}
		fmt.Println("Two-factor login is off.")
		return nil
	},
}

var userTOTPResetCmd = &cobra.Command{
	Use:   "reset <username|id>",
	Short: "Remove another user's two-factor login (admin)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		id, err := resolveUserRef(args[0])
		if err != nil {
			return err
		}
		if err := confirmDestructive(totpYes,
			fmt.Sprintf("Remove two-factor login for %s? Their password alone will sign them in.", args[0])); err != nil {
			return err
		}
		resp, err := api.ResetUserTOTP(id)
		if err := totpCall(resp, err, "reset two-factor", nil); err != nil {
			return err
		}
		fmt.Printf("two-factor login removed for %s\n", args[0])
		return nil
	},
}

func init() {
	userCmd.AddCommand(userTOTPCmd)
	userTOTPCmd.AddCommand(userTOTPStatusCmd, userTOTPEnableCmd, userTOTPRecoveryCmd, userTOTPDisableCmd, userTOTPResetCmd)
	userTOTPStatusCmd.Flags().StringVarP(&totpOutput, "output", "o", "table", "output format: table|json")
	userTOTPResetCmd.Flags().BoolVarP(&totpYes, "yes", "y", false, "skip the confirmation prompt")
}
