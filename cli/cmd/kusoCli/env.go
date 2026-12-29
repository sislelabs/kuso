package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso env` — manage plain environment variables on a service.
//
//   kuso env list <project> <service> [-o json]
//   kuso env set <project> <service> KEY=VALUE [KEY2=VALUE2 ...]
//   kuso env unset <project> <service> KEY [KEY2 ...]
//
// `kuso secret` — manage secret-typed env vars (Kubernetes Secret-backed).
//
//   kuso secret list <project> <service>
//   kuso secret set <project> <service> KEY -      (value from stdin)
//   kuso secret generate <project> <service> KEY
//   kuso secret unset <project> <service> KEY
//
// Plain env vars sit on KusoService.spec.envVars and are visible in YAML.
// Secrets live in a per-service Kubernetes Secret and are mounted via
// envFromSecrets — the values never round-trip through the API.

var envCmd = &cobra.Command{
	Use:   "env",
	Short: "Manage plain environment variables on a service",
}

// envScopeFlag scopes `env set`/`env unset` to a single environment. Empty
// = service-level (the value applies to every env via propagation). Set
// (e.g. "staging") = a per-env override written onto that env's CR, which
// wins over the service-level value for the same key.
var envScopeFlag string

// envSecretFlag sends `env set` values as secretValue: stored in
// <service>-secrets like the default write, but recorded as a secret so
// `env list` masks it. Service-level only — see the guard in envSetCmd
// (the per-env override path has no secretValue wire field).
var envSecretFlag bool

// envForceFlag sets a value although the service takes the same name from a
// shared secret (env share) or an addon, like secret set --force.
var envForceFlag bool

// managedSecretSource mirrors the server's Source tag on env vars
// enumerated from the kuso-managed <service>-secrets envFrom mount
// (kube.KusoEnvVar.Source). Kept in sync with server-go's
// projects.managedSecretSource.
const managedSecretSource = "managed-secret"

const addonSecretSource = "addon-secret"

// envSecretSource marks a secret set for one environment only (the env's
// own <service>-<env>-secrets), listed by env list --env.
const envSecretSource = "env-secret"

// sharedEnvSource marks a row env list adds for a key the service takes
// from a project or instance shared secret (env share).
const sharedEnvSource = "shared"

type envListRow struct {
	Name      string         `json:"name"`
	Value     string         `json:"value"`
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
	Source    string         `json:"source,omitempty"`
	Addon     string         `json:"addon,omitempty"`
	// Plain: a managed-secret row written without --secret (nil for one
	// the server has no record of).
	Plain *bool `json:"plain,omitempty"`
	// EnvOnly: set on this environment alone (env list --env).
	EnvOnly bool `json:"envOnly,omitempty"`
}

// envRevealFlag is bound LOCALLY on envListCmd (NOT a shared package global).
// The CLI has a documented hazard where binding shared globals across many
// commands lets the last init() win and silently mis-render output; keep this
// per-command so `-r` only affects `env list`.
var envRevealFlag bool

// envUnsetYes is bound LOCALLY on envUnsetCmd for the same reason as
// envRevealFlag above — no shared globals for per-command flags.
var envUnsetYes bool

// secretKeyRefName/Key defensively extract valueFrom.secretKeyRef.{name,key}
// out of the loosely-typed valueFrom map. The wire shape is
// {"secretKeyRef":{"name":"<secret>","key":"<KEY>"}}; anything missing or
// mis-shaped yields "" so a malformed entry degrades to a blank rather than
// panicking.
func secretKeyRefName(valueFrom map[string]any) (name, key string) {
	if valueFrom == nil {
		return "", ""
	}
	ref, ok := valueFrom["secretKeyRef"].(map[string]any)
	if !ok {
		return "", ""
	}
	name, _ = ref["name"].(string)
	key, _ = ref["key"].(string)
	return name, key
}

var envListCmd = &cobra.Command{
	Use:     "list <project> <service>",
	Aliases: []string{"ls"},
	Short:   "List a service's env vars, managed secrets, and addon/shared refs",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// --reveal resolves every value to plaintext server-side (admin /
		// secrets:read only — a non-admin still gets masked values back).
		var (
			resp *resty.Response
			err  error
		)
		switch {
		case envScopeFlag != "":
			// One environment's own overrides (what `env set --env` writes).
			// Without this, an override was invisible in every view.
			resp, err = api.GetEnvScoped(args[0], args[1], envScopeFlag)
		case envRevealFlag:
			resp, err = api.GetEnvRevealed(args[0], args[1])
		default:
			resp, err = api.GetEnv(args[0], args[1])
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list env vars: %w", err)
		}
		// Server returns `{envVars: [{name, value, valueFrom, source}], masked,
		// revealed}`. Plain entries have value populated; ref entries have
		// valueFrom (value redacted to empty unless revealed); entries from the
		// kuso-managed <service>-secrets envFrom mount carry
		// source:"managed-secret" (value empty unless revealed). With
		// reveal=true AND admin, `revealed` is true and every value is
		// resolved to plaintext.
		var data struct {
			EnvVars  []envListRow `json:"envVars"`
			Masked   bool         `json:"masked"`
			Revealed bool         `json:"revealed"`
			// EnvService: the environment runs as this copy of the service,
			// and EnvVars is its whole list.
			EnvService string `json:"envService,omitempty"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if envRevealFlag && !data.Revealed {
			fmt.Fprintln(os.Stderr, "note: --reveal was refused: reading values needs the project admin role (secrets:read), so they stay masked")
		}
		// Keys the service takes from a shared secret (env share) reach the
		// pod too; without them a later env set of the name looked safe.
		if envScopeFlag == "" || data.EnvService != "" {
			subOf := args[1]
			if data.EnvService != "" {
				subOf = data.EnvService
			}
			sub, err := readSubscription(args[0], subOf)
			var ae *apiError
			switch {
			case errors.As(err, &ae) && ae.status == http.StatusForbidden:
				// Older servers refuse this to read and env-limited tokens.
				fmt.Fprintln(os.Stderr, "note: keys taken from shared secrets are not listed: this token may not read the service's shared-key subscription")
				sub = &subscriptionShape{}
			case err != nil:
				return err
			}
			listed := map[string]bool{}
			for _, e := range data.EnvVars {
				listed[e.Name] = true
			}
			for _, k := range sub.Subscribed {
				if !listed[k] {
					data.EnvVars = append(data.EnvVars, envListRow{Name: k, Source: sharedEnvSource})
				}
			}
		}
		switch outputFormat {
		case "json":
			return jsonOut(data)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "VALUE", "TYPE"})
			sort.Slice(data.EnvVars, func(i, j int) bool { return data.EnvVars[i].Name < data.EnvVars[j].Name })
			// revealed is only true when the server actually resolved values
			// (reveal=true AND admin). A non-admin's reveal request comes back
			// revealed:false, so we correctly fall back to masked rendering.
			revealed := data.Revealed
			row := func(e envListRow, cells []string) {
				if data.EnvService != "" && e.EnvOnly {
					cells[2] += ", this env only"
				}
				t.Append(cells)
			}
			for _, e := range data.EnvVars {
				switch {
				case e.Source == sharedEnvSource:
					row(e, []string{e.Name, "(from a shared secret)", "shared"})
				case e.Source == managedSecretSource && e.Plain != nil && *e.Plain:
					row(e, []string{e.Name, e.Value, "plain"})
				case e.Source == managedSecretSource:
					// The kuso managed secret: value lives in the
					// <service>-secrets Secret (envFrom-mounted), off the CR.
					val := "•••••"
					if revealed {
						val = e.Value
					}
					row(e, []string{e.Name, val, "secret"})
				case e.Source == envSecretSource:
					val := "•••••"
					if revealed {
						val = e.Value
					}
					row(e, []string{e.Name, val, "secret"})
				case e.Source == addonSecretSource:
					// Mounted from the addon's conn Secret. A blank value here
					// read as "unset" and invited an `env set` that shadows it.
					val := "(from addon " + e.Addon + ")"
					if revealed {
						val = e.Value
					}
					row(e, []string{e.Name, val, "addon"})
				case e.ValueFrom != nil:
					// An addon/shared reference — valueFrom.secretKeyRef points
					// at another Secret. Show the wiring target when not
					// revealed; the resolved value when revealed.
					name, key := secretKeyRefName(e.ValueFrom)
					val := "→ " + name + "." + key
					if revealed {
						val = e.Value
					}
					row(e, []string{e.Name, val, "ref"})
				default:
					// A plain literal on the CR.
					row(e, []string{e.Name, e.Value, "env"})
				}
			}
			t.Render()
			if envScopeFlag != "" && data.EnvService == "" {
				printEnvOverridesHint(args[0], args[1], envScopeFlag)
			}
			return nil
		}
	},
}

// printEnvOverridesHint: env list --env shows only the environment's own
// overrides, so an empty table read as "this environment gets nothing".
func printEnvOverridesHint(project, service, env string) {
	fmt.Fprintf(os.Stderr, "note: these are %s's own overrides; it also runs with the service's variables: kuso env list %s %s\n", env, project, service)
	if env != "production" {
		fmt.Fprintf(os.Stderr, "every value %s gets (needs the project admin role): kuso env pull %s %s --env %s -o dotenv\n", env, project, service, env)
	}
}

var envSetCmd = &cobra.Command{
	Use:   "set <project> <service> KEY=VALUE [KEY=VALUE ...]",
	Short: "Set or replace plain env vars on a service",
	Long: `Set or replace plain env vars on a service.

Values that are not ${{ }} references or build-time names are stored in
the service's managed Secret, with or without --secret. env list
shows a value in the clear unless it was set with --secret or its name or
value looks like a credential (API_KEY, a URL with a password, …).

Names that load or choose code (NODE_OPTIONS, JAVA_TOOL_OPTIONS, LD_PRELOAD,
BASH_ENV, PYTHONPATH, NIXPACKS_*, BP_* and similar) run code with the
service's secrets, so setting or changing one needs the project admin role.
The server keeps the list: kuso api GET config/exec-env-names`,
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, kvs := args[0], args[1], args[2:]
		if envSetDryRun {
			if envSecretFlag || envScopeFlag != "" {
				return asUsage(fmt.Errorf("--dry-run previews service-level writes; drop --secret and --env"))
			}
			sets, err := parseKeyValues(kvs)
			if err != nil {
				return err
			}
			return previewServiceChanges(project, service, kusoApi.ServiceChangesRequest{EnvSet: sets, Force: envForceFlag})
		}

		// --secret: store an actual secret VALUE in the kuso-managed
		// <service>-secrets Secret (envFrom-mounted) via the single-var
		// PUT, sending {"secretValue":"…"}. This is a service-level write
		// only — the per-env override path (--env) has no secretValue wire
		// field, so combining the two would silently drop the secret. Refuse.
		if envSecretFlag {
			if envScopeFlag != "" {
				return fmt.Errorf("--secret cannot be combined with --env (managed-secret values are service-level only)")
			}
			for _, kv := range kvs {
				eq := strings.IndexByte(kv, '=')
				if eq <= 0 {
					return fmt.Errorf("argument %q is not KEY=VALUE", kv)
				}
				val := kv[eq+1:]
				resp, err := api.SetEnvVar(project, service, kv[:eq], kusoApi.SetEnvVarRequest{SecretValue: &val, Force: envForceFlag})
				if err := checkRespErr(resp, err); err != nil {
					return err
				}
			}
			fmt.Printf("set %d secret env var(s) on %s/%s [managed-secret]; its pods restart if a value changed\n", len(kvs), project, service)
			return nil
		}

		// --env: write per-env overrides directly onto ONE env CR. Each
		// KEY=VALUE is an idempotent per-key upsert (the server merges it
		// over the service-level value), so no read-merge-whole-list dance.
		if envScopeFlag != "" {
			for _, kv := range kvs {
				eq := strings.IndexByte(kv, '=')
				if eq <= 0 {
					return fmt.Errorf("argument %q is not KEY=VALUE", kv)
				}
				resp, err := api.SetEnvScopedVar(project, service, envScopeFlag, kv[:eq], kusoApi.EnvVarRequest{Value: kv[eq+1:]})
				if err := checkRespErr(resp, err); err != nil {
					return err
				}
			}
			fmt.Printf("set %d env override(s) on %s/%s [env=%s]; its pods there restart if a value changed\n", len(kvs), project, service, envScopeFlag)
			return nil
		}

		// Several keys go in one batch so the pods roll once, not once
		// per key. An older server without the endpoint falls through to
		// the per-key writes below.
		if len(kvs) > 1 {
			sets, err := parseKeyValues(kvs)
			if err != nil {
				return err
			}
			res, err := applyServiceChanges(project, service, kusoApi.ServiceChangesRequest{EnvSet: sets, Force: envForceFlag})
			if err != errChangesUnsupported {
				if res != nil {
					fmt.Printf("set %d env var(s) on %s/%s (%s)\n", appliedCount(res, "env-set"), project, service, rolloutNote(res))
				}
				return err
			}
		}

		// Default (no --secret, no --env): the UNIFIED "one secret primitive"
		// write. Each KEY=VALUE goes to the single-var PUT with {value, auto:
		// true} and the SERVER decides storage — a ${{ ref }} becomes
		// addon/shared wiring, a build-relevant name stays a CR literal, and
		// everything else becomes a managed secret. The user no longer picks
		// plain-vs-secret. Because each write is an idempotent per-key upsert,
		// there's no read-merge-whole-list dance (and thus no risk of a failed
		// read clobbering untouched vars, and no admin-mask merge hazard).
		for _, kv := range kvs {
			eq := strings.IndexByte(kv, '=')
			if eq <= 0 {
				return fmt.Errorf("argument %q is not KEY=VALUE", kv)
			}
			resp, err := api.SetEnvVar(project, service, kv[:eq], kusoApi.SetEnvVarRequest{
				Value: kv[eq+1:],
				Auto:  true,
				Force: envForceFlag,
			})
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
		}
		fmt.Printf("set %d env var(s) on %s/%s; its pods restart if a value changed\n", len(kvs), project, service)
		return nil
	},
}

var envUnsetCmd = &cobra.Command{
	Use:   "unset <project> <service> KEY [KEY ...]",
	Short: "Remove plain env var(s) from a service",
	Long: "Remove plain env var(s) from a service.\n\n" +
		"Removing a variable rolls the pods, and an app that reads it at\n" +
		"boot may crash-loop on the new revision. Values are NOT recoverable\n" +
		"from kuso once unset — re-add them from your own records.",
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, keys := args[0], args[1], args[2:]
		if envUnsetDryRun {
			if envScopeFlag != "" {
				return asUsage(fmt.Errorf("--dry-run previews service-level removals; drop --env"))
			}
			return previewServiceChanges(project, service, kusoApi.ServiceChangesRequest{EnvUnset: keys})
		}

		// KEY is variadic, so one stray shell word (an unquoted glob, a
		// trailing token) silently removes an extra variable. Echo the
		// exact key list back before doing it, and gate both the
		// --env-scoped and service-level paths below.
		scope := fmt.Sprintf("%s/%s", project, service)
		if envScopeFlag != "" {
			scope += " [env=" + envScopeFlag + "]"
		}
		if err := confirmDestructive(envUnsetYes,
			fmt.Sprintf("Unset %d env var(s) on %s: %s? Pods will roll and the values are not recoverable.",
				len(keys), scope, strings.Join(keys, ", "))); err != nil {
			return err
		}

		// --env: remove per-env overrides directly from ONE env CR.
		if envScopeFlag != "" {
			for _, k := range keys {
				resp, err := api.UnsetEnvScopedVar(project, service, envScopeFlag, k)
				if err != nil {
					return err
				}
				if resp.StatusCode() == 404 {
					return fmt.Errorf("%s is not an override on %s/%s [env=%s]", k, project, service, envScopeFlag)
				}
				if resp.StatusCode() >= 300 {
					return checkRespErr(resp, nil)
				}
			}
			fmt.Printf("unset %d env override(s) on %s/%s [env=%s]\n", len(keys), project, service, envScopeFlag)
			return nil
		}

		// Several keys: one batch, one rollout. Missing keys aren't
		// counted as removed. Older servers fall through to per-key.
		if len(keys) > 1 {
			res, err := applyServiceChanges(project, service, kusoApi.ServiceChangesRequest{EnvUnset: keys})
			if err != errChangesUnsupported {
				if res == nil {
					return err
				}
				n := appliedCount(res, "env-unset")
				if n == 0 && err == nil {
					return errors.New(unsetEnvLine(0, keys, project, service))
				}
				fmt.Printf("%s (%s)\n", unsetEnvLine(n, keys, project, service), rolloutNote(res))
				return err
			}
		}

		// Per-key DELETE for each name. The server's UnsetEnvVar removes
		// ANY form — a CR literal, a secretKeyRef, or a managed-secret key.
		// This replaces the old read-modify-write bulk SetEnv, which only
		// rewrote spec.envVars and therefore could NOT remove a managed
		// secret (its value lives in <service>-secrets, off the CR) —
		// `env unset` reported success but left the secret behind. Per-key
		// deletes are idempotent; a 404 means the key was already gone.
		removed := 0
		for _, k := range keys {
			resp, err := api.DeleteEnvVar(project, service, k)
			if err != nil {
				return err
			}
			switch {
			case resp.StatusCode() < 300:
				removed++
			case resp.StatusCode() == 404:
				// A missing key and a missing service both 404. Only the
				// first is "already absent"; a typo'd service must not
				// report success.
				if sr, serr := api.GetService(project, service); serr == nil && sr.StatusCode() == 404 {
					return fmt.Errorf("service %s/%s not found", project, service)
				}
			default:
				return fmt.Errorf("unset %s: %w", k, checkRespErr(resp, nil))
			}
		}
		if removed == 0 {
			return errors.New(unsetEnvLine(removed, keys, project, service))
		}
		fmt.Println(unsetEnvLine(removed, keys, project, service))
		return nil
	},
}

// ----------------- secrets -----------------
//
// Secrets are mounted into the running pod via envFromSecrets on the
// KusoEnvironment. There are two scopes:
//
//   - shared (default): one Secret per service, read by its production and
//     by environments added to it. Not by previews, nor by an environment
//     made with "kuso environment create": its copy has a Secret of its own.
//   - per-env (--env <name>): a Secret only mounted on that env. Per-env
//     values OVERRIDE shared, since shared is mounted first.
//
// Examples:
//   kuso secret set hello web DATABASE_URL postgres://...
//     # shared
//   kuso secret set hello web SENTRY_DSN $prodDsn --env production
//     # only the production env sees this
//   kuso secret set hello web FEATURE_X 1 --env preview-pr-42
//     # only the preview-pr-42 env sees this

var secretEnvFlag string
var secretForceFlag bool

var secretCmd = &cobra.Command{
	Use:   "secret",
	Short: "Manage secret-typed env vars (Kubernetes Secret-backed)",
}

var secretListCmd = &cobra.Command{
	Use:     "list <project> <service>",
	Aliases: []string{"ls"},
	Short:   "List secret keys on a service (values are never returned)",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListSecrets(args[0], args[1], secretEnvFlag)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list secrets: %w", err)
		}
		var data struct {
			Keys []string `json:"keys"`
			Env  *string  `json:"env"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Strings(data.Keys)
		switch outputFormat {
		case "json":
			return jsonOut(data)
		default:
			scope := reachOfSecret(args[0], args[1], "").String()
			if len(data.Keys) == 0 {
				fmt.Printf("(no secrets in scope %q)\n", scope)
				return nil
			}
			fmt.Printf("# scope: %s\n", scope)
			for _, k := range data.Keys {
				fmt.Println(k)
			}
			return nil
		}
	},
}

var secretSetCmd = &cobra.Command{
	Use:   "set <project> <service> KEY [VALUE|-]",
	Short: "Set or replace a secret value (default scope: shared; --env to scope to one env)",
	Long: `Set or replace a secret value. VALUE "-" reads it from stdin and
--from-file reads it from a file, which keeps it out of shell history
and the process list.

Without --env it reaches production and the environments added to the
service, not previews or environments made with "kuso environment create":
those keep their own values, set with --env <name>. The output names both.`,
	Example: `  pbpaste | kuso secret set shop api STRIPE_KEY -
  kuso secret set shop api TLS_KEY --from-file ./tls.key
  kuso secret generate shop api JWT_SECRET`,
	Args: cobra.RangeArgs(3, 4),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if key, _, ok := strings.Cut(args[2], "="); ok {
			return fmt.Errorf("secret set takes the key alone, not KEY=VALUE: kuso secret set %s %s %s - (then paste the value), or kuso secret generate %s %s %s for a random one", args[0], args[1], key, args[0], args[1], key)
		}
		literal := ""
		if len(args) == 4 {
			literal = args[3]
		}
		value, err := resolveSecretValue(literal, len(args) == 4, secretSetFromFile)
		if err != nil {
			return err
		}
		resp, err := api.SetSecret(args[0], args[1], kusoApi.SetSecretRequest{
			Key:   args[2],
			Value: value,
			Env:   secretEnvFlag,
			Force: secretForceFlag,
		})
		if err != nil {
			return err
		}
		if resp.StatusCode() == 409 {
			if s := parseShadowed(resp.Body()); s != nil {
				// Service-scoped writes shadow the project-shared Secret —
				// kube's envFrom mounts service-scoped after shared, so the
				// service value silently overrides. That's usually fine and
				// often intentional (per-service override of a shared
				// default), but requiring --force prevents the user from
				// accidentally diverging two services' values.
				return fmt.Errorf(
					"%s is already set as a project-shared secret on %s\n"+
						"\nthis service-scoped write would override the shared value at pod start.\n"+
						"if that's intentional, fix one of:\n"+
						"  • drop the shared key:  kuso shared-secret unset %s %s\n"+
						"  • or force the write:  kuso secret set %s %s %s … --force\n",
					s.Key, args[0],
					args[0], s.Key,
					args[0], args[1], s.Key,
				)
			}
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		reach := reachOfSecret(args[0], args[1], args[2])
		fmt.Printf("secret %s set on %s/%s [%s]\n", args[2], args[0], displayService(args[1]), reach)
		reach.noteSeparate(cmd.ErrOrStderr())
		return nil
	},
}

// secretUnsetYes is bound LOCALLY on secretUnsetCmd — no shared globals
// for per-command flags (see envRevealFlag).
var secretUnsetYes bool

var secretUnsetCmd = &cobra.Command{
	Use:   "unset <project> <service> KEY",
	Short: "Remove a secret key from a service (--env to scope to one env)",
	Long: "Remove a secret key from a service (--env to scope to one env).\n\n" +
		"Removing a secret rolls the pods, and an app that reads it at boot\n" +
		"may crash-loop on the new revision. The value is NOT recoverable\n" +
		"from kuso once unset — re-add it from your own records.",
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Same guard as the twin `env unset` — the value is gone for good
		// and the pods roll.
		reach := reachOfSecret(args[0], args[1], args[2])
		if err := confirmDestructive(secretUnsetYes,
			fmt.Sprintf("Unset secret %s on %s/%s [%s]? Pods will roll and the value is not recoverable.",
				args[2], args[0], displayService(args[1]), reach)); err != nil {
			return err
		}
		resp, err := api.UnsetSecret(args[0], args[1], args[2], secretEnvFlag)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("secret %s unset on %s/%s [%s]\n", args[2], args[0], displayService(args[1]), reach)
		reach.noteSeparate(cmd.ErrOrStderr())
		return nil
	},
}

// subscriptionShape mirrors the GET /shared-env-keys response.
// LegacyMode was removed in v0.16.11 — server startup migration seeds
// every service with an explicit subscription, so the field is always
// authoritative.
type subscriptionShape struct {
	Subscribed []string `json:"subscribed"`
	Sources    []struct {
		Keys []string `json:"keys"`
	} `json:"sources"`
}

func readSubscription(project, service string) (*subscriptionShape, error) {
	resp, err := api.GetSharedEnvKeys(project, service)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("read current subscription: %w", err)
	}
	var out subscriptionShape
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode subscription: %w", err)
	}
	return &out, nil
}

var envShareCmd = &cobra.Command{
	Use:   "share <project> <service> KEY [KEY ...]",
	Short: "Subscribe a service to keys from project/instance shared secrets",
	Long: `Subscribe a service to specific keys from the project-shared and instance-shared
secrets. Only subscribed keys reach the pod, so adding a new key to a
shared secret doesn't silently leak into every service.

Examples:
  kuso env share myproj api DATABASE_URL JWT_SECRET
  kuso env share myproj worker DATABASE_URL          # narrow to just one key
  kuso env unshare myproj api JWT_SECRET             # remove a subscription`,
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, addKeys := args[0], args[1], args[2:]
		existing, err := readSubscription(project, service)
		if err != nil {
			return err
		}
		available := append([]string{}, existing.Subscribed...)
		for _, src := range existing.Sources {
			available = append(available, src.Keys...)
		}
		if unknown := missingFrom(addKeys, available); len(unknown) > 0 {
			return fmt.Errorf("no project or instance shared secret has %s; set it first: kuso shared-secret set %s %s=- (then paste the value)", strings.Join(unknown, ", "), project, unknown[0])
		}
		next, resp, err := editSubscription(existing.Subscribed, func(cur []string) []string {
			return addMissing(cur, addKeys)
		}, func(next, expected []string) (*resty.Response, error) {
			return api.SetSharedEnvKeys(project, service, next, expected)
		}, func() ([]string, error) {
			now, err := readSubscription(project, service)
			if err != nil {
				return nil, err
			}
			return now.Subscribed, nil
		})
		if err != nil {
			return err
		}
		// Report the server's authoritative resulting subscription, not the
		// locally-computed intent — so a silent revert (or a server-side
		// dedupe) is visible instead of a misleading count.
		fmt.Printf("subscribed %s/%s — now subscribed to %d shared key(s)\n", project, service, serverSharedKeyCount(resp.Body(), len(next)))
		return nil
	},
}

func unsetEnvLine(removed int, keys []string, project, service string) string {
	if removed == 0 {
		return fmt.Sprintf("nothing to unset: %s not set on %s/%s", strings.Join(keys, ", "), project, service)
	}
	return fmt.Sprintf("unset %d env var(s) on %s/%s", removed, project, service)
}

// missingFrom is the names in want that have doesn't list.
func missingFrom(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}

func addMissing(have, add []string) []string {
	out := slices.Clone(have)
	for _, a := range add {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// editSubscription writes the changed list only over the one it was made
// from, and makes the change again when somebody else wrote in between.
func editSubscription(cur []string, change func([]string) []string, write func(next, expected []string) (*resty.Response, error), read func() ([]string, error)) ([]string, *resty.Response, error) {
	for try := 0; ; try++ {
		next := change(cur)
		resp, err := write(next, cur)
		if err == nil && resp.StatusCode() == http.StatusConflict && try < 5 {
			if cur, err = read(); err != nil {
				return nil, nil, err
			}
			continue
		}
		return next, resp, checkRespErr(resp, err)
	}
}

func namesOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// serverSharedKeyCount decodes spec.sharedEnvKeys from a KusoService PUT
// response and returns its length. Falls back to `fallback` if the body
// can't be decoded (older server, non-JSON).
func serverSharedKeyCount(body []byte, fallback int) int {
	var sj struct {
		Spec struct {
			SharedEnvKeys []string `json:"sharedEnvKeys"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &sj); err != nil || sj.Spec.SharedEnvKeys == nil {
		return fallback
	}
	return len(sj.Spec.SharedEnvKeys)
}

var envUnshareCmd = &cobra.Command{
	Use:   "unshare <project> <service> KEY [KEY ...]",
	Short: "Remove keys from a service's shared-secret subscription",
	Args:  cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, drop := args[0], args[1], args[2:]
		existing, err := readSubscription(project, service)
		if err != nil {
			return err
		}
		if unknown := missingFrom(drop, existing.Subscribed); len(unknown) > 0 {
			return fmt.Errorf("%s/%s does not subscribe to %s", project, service, strings.Join(unknown, ", "))
		}
		next, resp, err := editSubscription(existing.Subscribed, func(cur []string) []string {
			return missingFrom(cur, drop)
		}, func(next, expected []string) (*resty.Response, error) {
			return api.SetSharedEnvKeys(project, service, next, expected)
		}, func() ([]string, error) {
			now, err := readSubscription(project, service)
			if err != nil {
				return nil, err
			}
			return now.Subscribed, nil
		})
		if err != nil {
			return err
		}
		fmt.Printf("unsubscribed %s/%s — now subscribed to %d shared key(s)\n", project, service, serverSharedKeyCount(resp.Body(), len(next)))
		return nil
	},
}

func init() {
	rootCmd.AddCommand(envCmd)
	envCmd.AddCommand(envListCmd, envSetCmd, envUnsetCmd, envShareCmd, envUnshareCmd)
	envCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	// --reveal/-r: bound LOCALLY on envListCmd (never a shared global — see the
	// envRevealFlag doc). Asks the server to resolve every value to plaintext;
	// requires the admin/secrets:read role or values stay masked.
	envListCmd.Flags().BoolVarP(&envRevealFlag, "reveal", "r", false, "resolve and print real values (requires secrets:read/admin)")
	envListCmd.Flags().StringVar(&envScopeFlag, "env", "", "show only this `environment`'s overrides (what env set --env wrote) instead of the service-level vars")
	// --env on set/unset: write a per-env override instead of a service-level
	// var. Empty keeps the service-level (all-envs) behavior.
	envSetCmd.Flags().StringVar(&envScopeFlag, "env", "", "scope to one `environment` by name (e.g. production, staging, preview-pr-12); empty = service-level (all envs)")
	envSetCmd.Flags().BoolVar(&envSecretFlag, "secret", false, "keep the value masked in env list (without it a value that doesn't look like a credential is listed in the clear); either way it is stored in <service>-secrets")
	envSetCmd.Flags().BoolVar(&envForceFlag, "force", false, "set a name the service also takes from a shared secret (env share) or an addon (DATABASE_URL from db); the service value then replaces it")
	envUnsetCmd.Flags().StringVar(&envScopeFlag, "env", "", "scope to one `environment` by name (e.g. production, staging, preview-pr-12); empty = service-level (all envs)")
	envUnsetCmd.Flags().BoolVarP(&envUnsetYes, "yes", "y", false, "skip the confirmation prompt")

	for _, c := range []*cobra.Command{envSetCmd, envUnsetCmd, secretSetCmd, secretUnsetCmd} {
		addRolloutWait(c, "env")
	}
	addRolloutWait(envShareCmd, "")
	addRolloutWait(envUnshareCmd, "")

	rootCmd.AddCommand(secretCmd)
	secretCmd.AddCommand(secretListCmd, secretSetCmd, secretUnsetCmd)
	secretCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	secretCmd.PersistentFlags().StringVar(&secretEnvFlag, "env", "", "scope to one `environment` by name (e.g. production, staging, preview-pr-12); empty = the service's shared value")
	secretSetCmd.Flags().StringVar(&secretSetFromFile, "from-file", "", "read the value from this `path`")
	secretSetCmd.Flags().BoolVar(&secretForceFlag, "force", false, "override the shadow check (set even if a project-shared secret with the same key exists)")
	secretUnsetCmd.Flags().BoolVarP(&secretUnsetYes, "yes", "y", false, "skip the confirmation prompt")
}
