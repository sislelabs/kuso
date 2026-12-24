// Package kusoCli is the cobra-rooted CLI binary that ships as `kuso`.
// Each command lives in its own file (login.go, project.go, …) and
// registers itself onto rootCmd via init(); Execute() wires up the
// shared resty client, loads ~/.kuso config, and hands off to cobra.
package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
	"kuso/pkg/kusoApi"
)

// Package-level state shared across commands. The CLI is single-shot
// (run, exit) so this state is initialised once at Execute() and never
// mutated concurrently.
var (
	api *kusoApi.KusoClient

	// instanceList + currentInstanceName are populated from
	// ~/.kuso/kuso.yaml. instanceNameList is the ordered slice for
	// table rendering (`kuso remote`) and survey prompts.
	instanceList        map[string]Instance
	instanceNameList    []string
	currentInstanceName string
	currentInstance     Instance

	// outputFormat is wired by `kuso get -o json` and read by table
	// renderers to decide between human + machine output.
	//
	// IMPORTANT: every command binding this variable MUST register the
	// same default ("table"). pflag writes a flag's default into the
	// bound variable at registration time, so with one shared variable
	// the LAST init() to run decides the value for EVERY command —
	// init() order is alphabetical by filename, which is not something
	// a command author can reason about locally. Four JSON-only
	// commands used to register "json" here and, via user.go sorting
	// last, silently flipped the default for all ~48 table commands to
	// json. Those now bind outputFormatJSONOnly below.
	outputFormat string

	// outputFormatJSONOnly backs the handful of commands that emit JSON
	// unconditionally (their -o flag is accepted for symmetry but the
	// renderer ignores it). Kept separate so their "json" default can
	// never leak into the shared outputFormat above.
	outputFormatJSONOnly string

	// force suppresses interactive prompts in scripted contexts. Set
	// by per-command flags; respected by promptLine.
	force bool
)

var rootCmd = &cobra.Command{
	Use:   "kuso",
	Short: "kuso deploys your apps from git to a URL, on servers you run",
	// A failure inside a command's RunE is a RUNTIME error (the run failed, the
	// server 500'd, the build errored) — not the user misusing the CLI. Cobra's
	// default dumps the full usage/help block on any RunE error, which buries the
	// real message under a wall of flags (e.g. `kuso run … -f` printing Usage
	// after a seed's FK violation). Silence it: arg/flag PARSE errors still show
	// usage (cobra handles those before RunE). SilenceErrors lets Execute() print
	// the error exactly once instead of cobra + Execute() printing it twice.
	SilenceUsage:  true,
	SilenceErrors: true,
	// Typos like "kuso notifcations" get a "Did you mean" line.
	SuggestionsMinimumDistance: 2,
	Long: `kuso builds your app from a git repo and runs it at a URL, on servers you
run. A project holds your services (web, api, worker) and their databases.

What you do every day:

  Deploy          git push; or kuso build trigger <project> <service> --follow
  See what runs   kuso status <project>
  Read logs       kuso logs <project> <service> --follow
  Why it broke    kuso service crash <project> <service>
  Roll back       kuso build rollback <project> <service> --previous
  Add a database  kuso project addon add <project> db --kind postgres
  Query it        kuso db sql <project> db "SELECT count(*) FROM users"
  Set a variable  kuso env set <project> <service> KEY=value
  Staging         kuso environment create <project> staging,
                  then add --env staging to any command
  Custom domain   kuso domains add <project> <service> app.example.com

Start with 'kuso login', then 'kuso project create'. Every command has
--help, and 'kuso commands' lists them all.`,
	Example: `  kuso login --api https://kuso.example.com
  kuso project create my-app --repo https://github.com/me/my-app
  kuso status my-app
  kuso logs my-app web --follow
  kuso build trigger my-app web --env staging --follow`,
}

// Execute is the entry point called by cmd/main.go. Wires up shared
// state, registers commands (which is done via init() in their own
// files), and hands off to cobra.
// resolveAPIURL is the one place the target instance is picked, so
// doctor and every other command agree. KUSO_API_URL wins, then KUSO_URL
// (the name the MCP server reads), then the saved instance.
func resolveAPIURL() string {
	if v := envAPIURL(); v != "" {
		return v
	}
	return currentInstance.ApiUrl
}

func envAPIURL() string {
	for _, k := range []string{"KUSO_API_URL", "KUSO_URL"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// resolveToken picks the bearer for the instance resolveAPIURL targets.
// KUSO_TOKEN wins. When the URL comes from KUSO_API_URL/KUSO_URL the
// token must belong to THAT instance (matched by saved apiurl, then by
// instance name == host, as the MCP server does); with no match we send
// no token rather than leak the current instance's JWT to another host.
func resolveToken() string {
	tok, _ := resolveSavedToken()
	return tok
}

// resolveSavedToken is resolveToken that also names the saved instance the
// token came from, "" for KUSO_TOKEN.
func resolveSavedToken() (tok, instance string) {
	// Set but empty is a CI secret that isn't there, not a wish to act as
	// whoever logged in on this machine.
	if tok, set := os.LookupEnv("KUSO_TOKEN"); set {
		return strings.TrimSpace(tok), ""
	}
	if repoAgent != nil {
		return repoAgent.Token, ""
	}
	if credentialsConfig == nil {
		return "", ""
	}
	envURL := envAPIURL()
	if envURL == "" {
		if currentInstanceName == "" {
			return "", ""
		}
		return strings.TrimSpace(credentialsConfig.GetString(currentInstanceName)), currentInstanceName
	}
	want := strings.TrimRight(envURL, "/")
	for name, inst := range instanceList {
		if strings.TrimRight(strings.TrimSpace(inst.ApiUrl), "/") == want {
			if tok := strings.TrimSpace(credentialsConfig.GetString(name)); tok != "" {
				return tok, name
			}
		}
	}
	if u, err := url.Parse(envURL); err == nil && u.Hostname() != "" {
		host := u.Hostname()
		for name := range instanceList {
			if strings.EqualFold(name, host) {
				if tok := strings.TrimSpace(credentialsConfig.GetString(name)); tok != "" {
					return tok, name
				}
			}
		}
		if tok := strings.TrimSpace(credentialsConfig.GetString(host)); tok != "" {
			return tok, host
		}
	}
	return "", ""
}

func Execute() {
	rootCmd.CompletionOptions.HiddenDefaultCmd = false
	rootCmd.AddCommand(version.CliCommand())
	registerCommandGroups(rootCmd)
	enforceArgContracts(rootCmd)
	registerCompletions(rootCmd)
	setUsageTemplate(rootCmd)

	loadInstances()
	loadCredentials()

	// Initialise the API client up front so commands can call methods
	// on it even when the user isn't logged in yet (login itself still
	// works, since it uses Login() with the URL but no token).
	api = &kusoApi.KusoClient{}
	// KUSO_TOKEN beats saved credentials — same precedence `kuso doctor`
	// (doctor.go) and the MCP server (mcp/internal/config) already use.
	//
	// This path used to read the credentials file ONLY, so a container
	// or CI job that exported KUSO_TOKEN got the worst possible
	// outcome: `kuso doctor` reported "[PASS] token" (it does check the
	// env var) while every real command failed "not logged in; run
	// 'kuso login' first". The diagnostic tool actively disagreed with
	// the thing it was diagnosing.
	target, _, findErr := rootCmd.Find(os.Args[1:])
	if findErr == nil {
		pickRepoAgent(target, resolveAPIURL())
	}
	tok, savedInstance := resolveSavedToken()
	if v, set := os.LookupEnv("KUSO_TOKEN"); set && strings.TrimSpace(v) == "" {
		fmt.Fprintln(os.Stderr, "warning: KUSO_TOKEN is set but empty, so no token is sent; unset it to use the saved login")
	}
	// KUSO_API_URL likewise lets a headless caller point at an instance
	// without a prior `kuso remote add`; the saved instance still wins
	// when the env var is unset.
	apiURL := resolveAPIURL()
	api.Init(apiURL, tok)
	if savedInstance != "" && findErr == nil && !noRenewCommands[target.Name()] {
		if next := renewSavedLogin(savedInstance, tok, time.Now()); next != tok {
			tok = next
			api.Init(apiURL, tok)
		}
	}
	api.ExtraQuery, api.OnDeferred = deferredQuery, printDeferred
	version.ServerVersion = func() (string, error) {
		if tok == "" {
			return "", fmt.Errorf("not logged in; run 'kuso login'")
		}
		resp, err := api.RawGet("/api/system/version")
		if err := checkRespErr(resp, err); err != nil {
			return "", err
		}
		var v struct {
			Current string `json:"current"`
		}
		if err := json.Unmarshal(resp.Body(), &v); err != nil {
			return "", fmt.Errorf("decode version: %w", err)
		}
		return v.Current + " (" + apiURL + ")", nil
	}
	version.Identity = identityLine

	for _, cmd := range rootCmd.Commands() {
		setUsageTemplate(cmd)
	}

	autoUpdateHook(os.Args[1:], os.Stderr, time.Now())

	cmd, err := rootCmd.ExecuteC()
	noticeOutdated(cmd, os.Args[1:])
	if err != nil {
		os.Exit(reportFailure(cmd, os.Args[1:], err, os.Stderr))
	}
}

// reportFailure shows err the way the command's output format promises and
// returns the exit code.
func reportFailure(cmd *cobra.Command, args []string, err error, stderr io.Writer) int {
	err = classifyUsage(err)
	asJSON := wantsJSON(cmd, args)
	var child childExitError
	if errors.As(err, &child) {
		// The command printed its own output, unless -o json captured it:
		// then the error object is the only place that output shows.
		if asJSON {
			writeJSONError(stderr, cmd.CommandPath(), err)
		}
		return int(child)
	}
	if asJSON {
		writeJSONError(stderr, cmd.CommandPath(), err)
		return exitCodeOf(err)
	}
	// With SilenceErrors set on rootCmd, cobra no longer prints the error
	// itself — so this is the single place the message is shown.
	project, service := failedTarget(cmd)
	fmt.Fprintln(stderr, plainError(err, project, service))
	if hint := agentRefusalHint(err.Error()); hint != "" {
		fmt.Fprintln(stderr, hint)
	}
	return exitCodeOf(err)
}

// errNotLoggedIn is the server-version lookup without a login.
var errNotLoggedIn = errors.New("not logged in; run 'kuso login'")

// exitError is an error that decides the process's exit code.
type exitError struct {
	msg  string
	code int
}

func (e *exitError) Error() string { return e.msg }

func exitCodeOf(err error) int {
	var e *exitError
	if errors.As(err, &e) && e.code > 0 {
		return e.code
	}
	if errors.As(err, new(*usageError)) {
		return 2
	}
	return 1
}
