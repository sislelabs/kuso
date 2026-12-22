package kusoCli

// `kuso login` — authenticate to a kuso server and persist the bearer
// token to ~/.kuso/credentials.yaml.
//
// Two paths:
//
//   Non-interactive (CI):
//     kuso login --api https://kuso.example.com --username admin --password '<pw>'
//     kuso login --api https://kuso.example.com --token <jwt>
//
//   Interactive:
//     kuso login          (picks an existing instance or creates one, then prompts)

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"kuso/pkg/kusoApi"
)

var (
	loginAPIURL   string
	loginInstance string // override instance name; defaults to API host
	loginUsername string
	loginPassword string
	// loginPasswordStdin reads the password from stdin, off argv.
	loginPasswordStdin bool
	loginToken         string
	loginCode          string
)

var loginCmd = &cobra.Command{
	Use:   "login [instance-url]",
	Args:  cobra.MaximumNArgs(1),
	Short: "Login to a kuso instance",
	Long: `Authenticate against a kuso server. The resulting token is stored
in ~/.kuso/credentials.yaml and reused by subsequent commands.

A login lasts as long as the instance's session setting says (30 days by
default). Once it is past half that, the next command swaps it for a fresh
one, so you only log in again after leaving the CLI unused that long. An API
token given with --token is never swapped.

The instance URL can be given as the positional argument or with --api.
Use --api (or the positional URL) to login non-interactively (creates the instance entry on
the fly). Use --token to install a pre-issued API token without
trading credentials.`,
	Example: `  kuso login
  kuso login https://kuso.example.com
  kuso login --api https://kuso.example.com -u admin -p '<password>'
  kuso login --api https://kuso.example.com -u admin -p '<password>' --code 123456
  printf %s "$PASSWORD" | kuso login --api https://kuso.example.com -u admin --password-stdin
  kuso login --api https://kuso.example.com --token <jwt>
  printf %s "$TOKEN" | kuso login --api https://kuso.example.com --token -`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			if loginAPIURL != "" && loginAPIURL != args[0] {
				return fmt.Errorf("pass the instance URL once: either as the argument or with --api")
			}
			if !strings.HasPrefix(args[0], "https://") && !strings.HasPrefix(args[0], "http://") {
				return fmt.Errorf("%q is not an instance URL; use e.g. kuso login https://kuso.example.com", args[0])
			}
			loginAPIURL = args[0]
		}
		if loginAPIURL != "" {
			upsertInstanceFromFlags()
		} else {
			if err := pickOrCreateInstance(); err != nil {
				return err
			}
		}

		if currentInstance.ApiUrl == "" {
			return fmt.Errorf("no API URL configured for the current instance")
		}

		if loginToken == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return fmt.Errorf("read token from stdin: %w", err)
			}
			if loginToken = strings.TrimSpace(string(b)); loginToken == "" {
				return fmt.Errorf("--token - got an empty token on stdin")
			}
		}
		if loginToken != "" {
			return persistToken(loginToken)
		}
		// Interactive: offer token-paste up-front so OAuth-only orgs
		// (where /api/auth/login won't accept a password at all) have
		// a path that doesn't require leaking a password into shell
		// history. Users mint a token from /settings/tokens and paste
		// it here. Empty answer falls through to username/password.
		if loginUsername == "" && loginPassword == "" && !loginPasswordStdin {
			pasted := promptLine("Paste an API token (leave blank for username+password)", "", "")
			if strings.TrimSpace(pasted) != "" {
				return persistToken(strings.TrimSpace(pasted))
			}
		}
		return runUsernamePasswordLogin()
	},
}

func init() {
	rootCmd.AddCommand(loginCmd)
	loginCmd.Flags().StringVar(&loginAPIURL, "api", "", "Kuso API URL (e.g. https://kuso.example.com); triggers non-interactive mode")
	loginCmd.Flags().StringVar(&loginInstance, "instance", "", "Instance name in ~/.kuso/kuso.yaml (defaults to the API hostname)")
	loginCmd.Flags().StringVarP(&loginUsername, "username", "u", "", "Username (non-interactive)")
	loginCmd.Flags().StringVarP(&loginPassword, "password", "p", "", "Password (non-interactive; prefer --password-stdin, argv is visible to other processes)")
	loginCmd.Flags().BoolVar(&loginPasswordStdin, "password-stdin", false, "Read the password from the first line of stdin")
	loginCmd.Flags().StringVar(&loginCode, "code", "", "Two-factor or recovery code, for accounts with two-factor login")
	loginCmd.Flags().StringVar(&loginToken, "token", "", "Pre-issued JWT or API token; '-' reads it from stdin. Skips username/password")
}

// upsertInstanceFromFlags adds (or updates) the instance for the
// --api / --instance flags. Used by the non-interactive path so a CI
// job can run `kuso login --api ... --token ...` on a fresh machine
// without an interactive setup step. persistToken saves it, so a failed
// login leaves the current instance as it was.
func upsertInstanceFromFlags() {
	name := loginInstance
	if name == "" {
		name = hostFromURL(loginAPIURL)
	}
	if name == "" {
		name = "default"
	}

	if instanceList == nil {
		instanceList = map[string]Instance{}
	}
	instanceList[name] = Instance{
		Name:       name,
		ApiUrl:     loginAPIURL,
		IacBaseDir: ".kuso",
		ConfigPath: defaultConfigPath(),
	}
	if !contains(instanceNameList, name) {
		instanceNameList = append(instanceNameList, name)
	}
	currentInstanceName = name
	currentInstance = instanceList[name]
	api.SetApiUrl(loginAPIURL, "")
}

// pickOrCreateInstance is the interactive selector. If the user has
// no instances yet we drop straight into the create wizard; otherwise
// they pick one (or create a new one).
func pickOrCreateInstance() error {
	if len(instanceNameList) == 0 {
		return createRemote()
	}
	options := append([]string{}, instanceNameList...)
	options = append(options, "<create new>")
	pick := selectFromList("Pick an instance", options, currentInstanceName)
	if pick == "<create new>" {
		return createRemote()
	}
	return selectRemote(pick)
}

// runUsernamePasswordLogin prompts for credentials (when not provided
// via flags), POSTs to /api/auth/login, and persists the returned
// access_token under the current instance.
func runUsernamePasswordLogin() error {
	user := loginUsername
	if user == "" {
		user = promptLine("Username", "", "")
	}
	pass := loginPassword
	switch {
	case loginPasswordStdin:
		if pass != "" {
			return errors.New("pass the password once: --password or --password-stdin")
		}
		var err error
		if pass, err = readNewPassword(true); err != nil {
			return err
		}
	case pass == "" && !stdinIsTTYFn():
		return errors.New("no terminal to prompt for the password on; pipe it with --password-stdin")
	case pass == "":
		fmt.Print("? Password: ")
		bytePw, err := term.ReadPassword(int(syscall.Stdin))
		fmt.Println()
		if err != nil {
			return fmt.Errorf("read password: %w", err)
		}
		pass = string(bytePw)
	}

	resp, err := api.Login(user, pass, loginCode)
	if err == nil && loginCode == "" && loginNeedsCode(resp.StatusCode(), resp.Body()) && stdinIsTTYFn() {
		code := strings.TrimSpace(promptLine("Two-factor code (or a recovery code)", "", ""))
		if code == "" {
			return errors.New("login failed: a two-factor code is required")
		}
		resp, err = api.Login(user, pass, code)
	}
	if err != nil {
		// Promote the most common day-1 error — TLS unknown-CA from a
		// fresh install on Let's Encrypt staging — into a usable hint.
		// Without this, the user sees Go's terse default and has no
		// way to know KUSO_INSECURE=1 is the escape hatch.
		msg := err.Error()
		if strings.Contains(msg, "x509") || strings.Contains(msg, "certificate") || strings.Contains(msg, "unknown authority") {
			return fmt.Errorf("login: %w\n\nhint: this looks like a TLS-trust failure (likely Let's Encrypt staging on a fresh install). Try:\n  KUSO_INSECURE=1 kuso login --api %s -u %s\nOnce you flip the instance to LE prod, drop the env var.",
				err, api.BaseURL(), user)
		}
		return fmt.Errorf("login: %w", err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 300 {
		return errors.New(loginFailedMessage(resp.StatusCode(), string(resp.Body())))
	}
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(resp.Body(), &body); err != nil {
		return fmt.Errorf("decode login response: %w", err)
	}
	if body.AccessToken == "" {
		return fmt.Errorf("server returned empty access_token")
	}
	return persistToken(body.AccessToken)
}

// persistToken validates the bearer against the instance, then writes
// it to credentials.yaml and re-points the in-process API client so
// the rest of this command run is authenticated.
//
// Validation is NOT optional: this path used to save whatever was
// pasted and print "Login successful." without a single request — an
// expired browser JWT (web tokens are short-lived), a token minted on
// a DIFFERENT instance, or a mangled paste all "logged in"
// successfully and then every real command (and kuso doctor) said the
// user isn't logged in.
func persistToken(token string) error {
	if currentInstanceName == "" {
		return fmt.Errorf("no current instance to attach token to")
	}
	api.SetApiUrl(currentInstance.ApiUrl, token)
	verified := false
	if resp, err := api.RawGet("/api/users/profile"); errors.Is(err, kusoApi.ErrNotKuso) {
		return fmt.Errorf("the token was not saved: %w", err)
	} else if err != nil {
		// Can't reach the instance at all. Save anyway (CI boxes may
		// mint before the server is routable) but be honest about it.
		fmt.Fprintf(os.Stderr, "warning: could not verify token against %s (%v) — saved unverified.\n",
			currentInstance.ApiUrl, err)
	} else if resp.StatusCode() == 401 || resp.StatusCode() == 403 {
		return fmt.Errorf("token rejected by %s (%d).\n\nThe token was NOT saved. Likely causes:\n  - it expired (web-session JWTs are short-lived — mint a long-lived API token at %s/settings/tokens)\n  - it was minted on a different instance\n  - the paste got truncated",
			currentInstance.ApiUrl, resp.StatusCode(), strings.TrimRight(currentInstance.ApiUrl, "/"))
	} else if resp.StatusCode() >= 200 && resp.StatusCode() < 300 {
		verified = true
	}
	if err := saveToken(currentInstanceName, token); err != nil {
		return fmt.Errorf("save token: %w", err)
	}
	if err := saveInstances(); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	if verified {
		fmt.Fprintln(os.Stderr, "Login successful.")
	} else {
		fmt.Fprintln(os.Stderr, "Token saved (unverified).")
	}
	return nil
}

// hostFromURL pulls the hostname out of a URL with a permissive parser
// — we want this to work on rough inputs like "kuso.example.com" too,
// not just RFC 3986 forms.
func hostFromURL(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// loginNeedsCode reports a login the server accepted the password of but
// wants a second factor for.
func loginNeedsCode(status int, body []byte) bool {
	return status == 401 && errEnvelopeCode(body) == "totp_required"
}

func errEnvelopeCode(body []byte) string {
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &env)
	return env.Code
}

// loginFailedMessage turns a failed /api/auth/login response into one
// line. 401 here means bad credentials, not an expired token, so the
// generic "run kuso login" hint would be circular.
func loginFailedMessage(status int, body string) string {
	switch errEnvelopeCode([]byte(body)) {
	case "totp_required":
		return "login failed: this account needs a two-factor code; pass --code"
	case "totp_invalid":
		return "login failed: two-factor code incorrect or already used"
	}
	if status == 401 {
		return "login failed: wrong username or password"
	}
	return "login failed: " + strings.TrimSuffix(apiErrorMessage(status, body), ": run `kuso login` to refresh the token")
}
