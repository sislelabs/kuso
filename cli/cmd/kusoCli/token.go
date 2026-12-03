package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso token` — create / list / revoke long-lived API tokens.
//
// Use case: CI / scripts that shouldn't embed your password. The token
// is a JWT signed by the kuso server with your permissions. Subsequent
// `kuso login --token <jwt>` skips username/password.
//
//   kuso token create --name 'github actions' --expires 90d
//   kuso token list [-o json]
//   kuso token revoke <id>
//
// Admin (user:write) variants: `list --all`, `create --user <id>`,
// `revoke --any`.

var tokenCmd = &cobra.Command{
	Use:     "token",
	Aliases: []string{"tokens"},
	Short:   "Create and manage long-lived API tokens",
}

var (
	tokenCreateName     string
	tokenCreateExpires  string
	tokenCreateUser     string
	tokenCreateAccess   string
	tokenCreateProject  []string
	tokenCreateEnv      []string
	tokenCreateData     bool
	tokenCreateReadProd bool
	tokenRevokeYes      bool
	tokenRevokeAny      bool
	tokenListAll        bool
)

var tokenCreateCmd = &cobra.Command{
	Use:   "create",
	Args:  cobra.NoArgs,
	Short: "Create a new API token. Prints the token ONCE — save it.",
	Long: `Create a long-lived API token for yourself, or with --user for
another user (admin), capped at one year.

--access narrows what it may do, --project where. Either way the token
never gets more than its owner currently has:
  read     status, builds, logs and metrics; no env values or secrets.
           With --data it also runs read-only SQL on its projects'
           databases and sees plain, non-secret variable values, where
           its owner is the project's admin
  deploy   read, plus build, cancel, restart, rollback
  full     everything its owner can do (default)
A token limited by --access, --project or --env can't manage tokens,
users or the instance.

The instance's /mcp endpoint only reads with a token that isn't limited
in any way: give an agent's token --project (or --access deploy) to let
it change things.

--env limits the token to environments with that name ("staging",
"preview-pr-7"), or to every one but production with "non-production".
There it may build, restart, roll back, set variables, read logs and see
the project's status. One-off runs ("kuso run") and SQL need its owner to
be a project admin: an editor's token can't do them, in any environment.
Anything that could change production, or that isn't about one
environment, is refused: service settings, domains, addons, creating or
deleting environments, the shell, and builds of a branch production
deploys.`,
	Example: `  kuso token create --name 'github-actions' --access deploy --project shop
  kuso token create --name agent --project shop --env staging
  kuso token create --name agent --access read
  kuso token create --name dashboard --access read --data --project shop
  kuso token create --name ci --expires 2027-01-01
  kuso token create --name deploy-bot --user clx0abc123`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if tokenCreateName == "" {
			return fmt.Errorf("--name is required")
		}
		exp, err := parseExpires(tokenCreateExpires)
		if err != nil {
			return err
		}
		switch tokenCreateAccess {
		case "read", "deploy", "full":
		default:
			return fmt.Errorf("--access must be read, deploy or full, got %q", tokenCreateAccess)
		}
		if tokenCreateData && tokenCreateAccess != "read" {
			return fmt.Errorf("--data needs --access read")
		}
		if tokenCreateReadProd && len(tokenCreateEnv) == 0 {
			return fmt.Errorf("--read-production needs --env: a token not limited to environments already reaches production")
		}
		req := kusoApi.CreateTokenRequest{
			Name:      tokenCreateName,
			ExpiresAt: exp.Format(time.RFC3339),
			Projects:  tokenCreateProject,

			Environments:   tokenCreateEnv,
			Data:           tokenCreateData,
			ReadProduction: tokenCreateReadProd,
		}
		if tokenCreateAccess != "full" || len(tokenCreateProject) > 0 || len(tokenCreateEnv) > 0 {
			req.Access = tokenCreateAccess
		}
		var resp *resty.Response
		if tokenCreateUser != "" {
			resp, err = api.CreateTokenForUser(tokenCreateUser, req)
		} else {
			resp, err = api.CreateToken(req)
		}
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var data struct {
			Name      string   `json:"name"`
			Token     string   `json:"token"`
			ExpiresAt string   `json:"expiresAt"`
			Access    string   `json:"access"`
			Projects  []string `json:"projects"`

			Environments   []string `json:"environments"`
			Data           bool     `json:"data"`
			ReadProduction bool     `json:"readProduction"`
		}
		// The token is shown exactly once — a swallowed decode error
		// here would print an empty token and lose it forever.
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		// A server from before scopes (or environments) ignores them and
		// issues a wider token.
		if req.Access != "" && (data.Access != req.Access || !sameSet(data.Projects, req.Projects) || !sameSet(data.Environments, req.Environments)) {
			return fmt.Errorf("the server ignored --access, --project or --env and issued a wider token, not shown here: revoke %q ('kuso token list', 'kuso token revoke <id>') and upgrade the server", data.Name)
		}
		if req.ReadProduction && !data.ReadProduction {
			fmt.Fprintln(os.Stderr, "The server ignored --read-production: this token can't read production. Upgrade the server for that.")
		}
		if req.Data && !data.Data {
			fmt.Fprintln(os.Stderr, "The server ignored --data: this token can't run SQL or see variable values. Upgrade the server for that.")
		}
		fmt.Printf("Token %q created with %s. Expires %s.\n\n", data.Name, scopeText(data.Access, data.Projects, data.Environments, data.Data, data.ReadProduction), data.ExpiresAt)
		fmt.Println("  --- This token is shown ONCE. Save it now. ---")
		fmt.Println()
		fmt.Println(data.Token)
		fmt.Println()
		fmt.Println("Use it with:  kuso login --api <url> --token '<the token>'")
		return nil
	},
}

var tokenListCmd = &cobra.Command{
	Use:     "list",
	Args:    cobra.NoArgs,
	Aliases: []string{"ls"},
	Short:   "List your API tokens (without the token values)",
	Example: `  kuso token list
  kuso token list --all        # every user's tokens (admin)
  kuso token list --all -o json | jq '.[] | select(.user.username=="ci")'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if tokenListAll {
			return listAllTokens()
		}
		resp, err := api.ListTokens()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list tokens: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			// No LAST USED column: the server never records token use
			// (the Token."lastUsed" column is never written), so it was
			// always blank.
			t.SetHeader([]string{"ID", "NAME", "SCOPE", "CREATED", "EXPIRES"})
			for _, tok := range items {
				t.Append([]string{
					asString(tok["id"]),
					asString(tok["name"]),
					tokenScopeText(tok),
					asString(tok["createdAt"]),
					asString(tok["expiresAt"]),
				})
			}
			t.Render()
			return nil
		}
	},
}

var tokenRevokeCmd = &cobra.Command{
	Use:     "revoke <id>",
	Aliases: []string{"delete", "rm"},
	Short:   "Revoke an API token",
	Long: "Revoke an API token.\n\n" +
		"Takes effect immediately: any CI job, script, or agent still\n" +
		"presenting the token starts getting 401s on its next request.\n" +
		"Revocation cannot be undone — issue a new token with\n" +
		"'kuso token create' if you revoke the wrong one.\n\n" +
		"--any revokes another user's token by id (admin; ids from\n" +
		"'kuso token list --all').",
	Example: `  kuso token revoke 3f9c2a
  kuso token revoke 3f9c2a --any --yes`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Revoking is instant and irreversible, and the id alone gives
		// no hint about which integration it belongs to — a mistyped
		// argument silently breaks a live pipeline.
		if err := confirmDestructive(tokenRevokeYes,
			fmt.Sprintf("Revoke API token %s? Anything still using it will start failing with 401.", args[0])); err != nil {
			return err
		}
		var resp *resty.Response
		var err error
		if tokenRevokeAny {
			resp, err = api.DeleteAnyToken(args[0])
		} else {
			resp, err = api.DeleteToken(args[0])
		}
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("token %s revoked\n", args[0])
		return nil
	},
}

func sameSet(got, want []string) bool {
	seen := map[string]bool{}
	for _, p := range want {
		seen[p] = true
	}
	if len(got) != len(seen) {
		return false
	}
	for _, p := range got {
		if !seen[p] {
			return false
		}
	}
	return true
}

func scopeText(access string, projects, environments []string, data, readProduction bool) string {
	if access == "" {
		access = "full" // a server from before scopes
	}
	out := access + " access"
	if len(projects) > 0 {
		out += " to " + strings.Join(projects, ", ")
	}
	if len(environments) > 0 {
		out += " in " + strings.Join(environments, ", ")
	}
	if data {
		out += ", with data"
	}
	if readProduction {
		out += ", reading production"
	}
	return out
}

// tokenScopeText is the SCOPE cell of a token list row.
func tokenScopeText(tok map[string]any) string {
	list := func(key string) []string {
		var out []string
		items, _ := tok[key].([]any)
		for _, v := range items {
			out = append(out, asString(v))
		}
		return out
	}
	data, _ := tok["data"].(bool)
	readProd, _ := tok["readProduction"].(bool)
	return scopeText(asString(tok["access"]), list("projects"), list("environments"), data, readProd)
}

// listAllTokens renders GET /api/tokens: every user's tokens.
func listAllTokens() error {
	resp, err := api.ListAllTokens()
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("list all tokens: %w", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(resp.Body(), &items); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if outputFormat == "json" {
		return jsonOut(items)
	}
	t := tablewriter.NewWriter(os.Stdout)
	t.SetHeader([]string{"ID", "USER", "NAME", "SCOPE", "ACTIVE", "CREATED", "EXPIRES"})
	for _, tok := range items {
		user, _ := tok["user"].(map[string]any)
		t.Append([]string{
			asString(tok["id"]),
			asString(user["username"]),
			asString(tok["name"]),
			tokenScopeText(tok),
			boolText(tok["isActive"]),
			asString(tok["createdAt"]),
			asString(tok["expiresAt"]),
		})
	}
	t.Render()
	return nil
}

// parseExpires accepts either an absolute RFC3339 / YYYY-MM-DD date or a
// relative "Nd" / "Nh" duration ("90d", "12h"). Returns the absolute
// expiry time.
func parseExpires(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("--expires is required (e.g. 90d, 2026-12-31)")
	}
	// "<n>d" -> n days from now.
	n := len(s)
	if n > 1 && (s[n-1] == 'd' || s[n-1] == 'D') {
		var days int
		if _, err := fmt.Sscanf(s[:n-1], "%d", &days); err == nil && days > 0 {
			return time.Now().Add(time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return time.Now().Add(d), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("could not parse expires: %q (try 90d, 2026-12-31, or RFC3339)", s)
}

func init() {
	rootCmd.AddCommand(tokenCmd)
	tokenCmd.AddCommand(tokenCreateCmd)
	tokenCreateCmd.Flags().StringVar(&tokenCreateName, "name", "", "human-readable name for the token (required)")
	tokenCreateCmd.Flags().StringVar(&tokenCreateExpires, "expires", "90d", "expires after: 90d, 12h, 2026-12-31, or RFC3339")
	// --expires-at accepted as a synonym so older docs / muscle memory
	// keep working. When both are set the last-parsed flag wins, which
	// for cobra means whichever the user typed second.
	tokenCreateCmd.Flags().StringVar(&tokenCreateExpires, "expires-at", "90d", "alias for --expires")
	tokenCmd.AddCommand(tokenListCmd)
	tokenListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	tokenCmd.AddCommand(tokenRevokeCmd)
	tokenRevokeCmd.Flags().BoolVarP(&tokenRevokeYes, "yes", "y", false, "skip the confirmation prompt")
	tokenRevokeCmd.Flags().BoolVar(&tokenRevokeAny, "any", false, "revoke any user's token by id (admin)")
	tokenListCmd.Flags().BoolVar(&tokenListAll, "all", false, "list every user's tokens (admin)")
	tokenCreateCmd.Flags().StringVar(&tokenCreateAccess, "access", "full", "what the token may do: read, deploy or full")
	tokenCreateCmd.Flags().StringArrayVar(&tokenCreateProject, "project", nil, "limit the token to this project (repeatable)")
	tokenCreateCmd.Flags().StringArrayVar(&tokenCreateEnv, "env", nil, "limit the token to this `environment`, or non-production (repeatable)")
	tokenCreateCmd.Flags().BoolVar(&tokenCreateReadProd, "read-production", false, "lets a token limited by --env also read production: status, logs, errors, builds, events and metrics, never variable values, SQL, a shell or a change")
	tokenCreateCmd.Flags().BoolVar(&tokenCreateData, "data", false, "lets a read token also run read-only SQL on its projects' databases and see plain, non-secret variable values, if its owner may")
	tokenCreateCmd.Flags().StringVar(&tokenCreateUser, "user", "", "issue the token for this user id instead of yourself (admin)")
}
