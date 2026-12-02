// `kuso instance-config` — read/write the instance-wide Kuso CR spec
// ("settings"). Mirrors GET/POST /api/config. `get` is readable by any
// authenticated user; `set` requires settings:admin (you'll get a 403
// otherwise).
//
//   kuso instance-config get [-o json]
//   kuso instance-config set <key>=<value> [<key>=<value> ...]
//
// `set` is read-modify-write: it fetches the current settings, applies
// the supplied top-level key=value pairs (values JSON-parsed when
// possible, else treated as a string), and POSTs the merged object back
// — the server replaces the whole settings blob, so untouched keys are
// preserved by the merge.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

var instanceConfigCmd = &cobra.Command{
	Use:     "instance-config",
	Aliases: []string{"iconfig"},
	Short:   "Read/write the instance config (Kuso CR settings)",
}

var instanceConfigGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show the instance config settings",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetInstanceConfig()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get instance config: %w", err)
		}
		var env struct {
			Settings map[string]any `json:"settings"`
		}
		if err := json.Unmarshal(resp.Body(), &env); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if env.Settings == nil {
			env.Settings = map[string]any{}
		}
		// Always pretty-print the settings object — it's nested config,
		// not a flat table.
		return jsonOut(env.Settings)
	},
}

var instanceConfigSetCmd = &cobra.Command{
	Use:   "set <key>=<value> [<key>=<value> ...]",
	Short: "Set top-level instance config keys (read-modify-write)",
	Args:  cobra.MinimumNArgs(1),
	Example: `  kuso instance-config set clusterissuer=letsencrypt-staging
  kuso instance-config set 'registry={"enabled":true}'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Read current settings so we preserve untouched keys (POST
		// replaces the whole settings object).
		resp, err := api.GetInstanceConfig()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("read current config: %w", err)
		}
		var env struct {
			Settings map[string]any `json:"settings"`
		}
		if err := json.Unmarshal(resp.Body(), &env); err != nil {
			return fmt.Errorf("decode current config: %w", err)
		}
		settings := env.Settings
		if settings == nil {
			settings = map[string]any{}
		}
		for _, kv := range args {
			i := strings.IndexByte(kv, '=')
			if i < 0 {
				return fmt.Errorf("invalid pair %q (want key=value)", kv)
			}
			key := kv[:i]
			raw := kv[i+1:]
			if key == "" {
				return fmt.Errorf("invalid pair %q (empty key)", kv)
			}
			// Try to parse the value as JSON (numbers, bools, objects,
			// arrays); fall back to the raw string when it isn't valid
			// JSON so `clusterissuer=letsencrypt-prod` works unquoted.
			var val any
			if err := json.Unmarshal([]byte(raw), &val); err != nil {
				val = raw
			}
			settings[key] = val
		}
		setResp, err := api.SetInstanceConfig(settings)
		if err := checkRespErr(setResp, err); err != nil {
			return fmt.Errorf("set instance config: %w", err)
		}
		fmt.Printf("instance config updated (%d key(s))\n", len(args))
		return nil
	},
}

// ---------- admin settings blobs: build + session ----------
//
// These are separate from the Kuso-CR "settings" above: they're the
// admin knobs persisted to the Setting table and exposed at
// GET/PUT /api/admin/settings/{build,session,network}. Both are admin-only and
// return a flat JSON object. `set` takes key=value pairs (values
// JSON-parsed when possible) and only changes the keys you name.

// runSettingsGet is shared by build-settings/session-settings get.
func runSettingsGet(path string) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	resp, err := api.RawGet(path)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("get %s: %w", path, err)
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return jsonOut(out)
}

// runSettingsSet fetches the current blob at path, checks every key the
// user named exists in it (the server ignores unknown keys, so a typo
// would report success), and PUTs the key=value args (JSON-parsed, else
// raw string). patch=true sends only the named keys, for an endpoint
// that treats omitted fields as "keep" — echoing the whole GET back
// there pins every derived value (build maxConcurrent overrides the
// adaptive cap). patch=false overlays them on the current blob.
func runSettingsSet(path string, args []string, patch bool) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	resp, err := api.RawGet(path)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("read current settings: %w", err)
	}
	cur := map[string]any{}
	if err := json.Unmarshal(resp.Body(), &cur); err != nil {
		return fmt.Errorf("decode current settings: %w", err)
	}
	out := cur
	if patch {
		out = map[string]any{}
	}
	for _, kv := range args {
		i := strings.IndexByte(kv, '=')
		if i < 0 {
			return fmt.Errorf("invalid pair %q (want key=value)", kv)
		}
		key := kv[:i]
		raw := kv[i+1:]
		if key == "" {
			return fmt.Errorf("invalid pair %q (empty key)", kv)
		}
		if _, ok := cur[key]; !ok {
			known := make([]string, 0, len(cur))
			for k := range cur {
				known = append(known, k)
			}
			sort.Strings(known)
			return fmt.Errorf("unknown key %q (known: %s)", key, strings.Join(known, ", "))
		}
		var val any
		if err := json.Unmarshal([]byte(raw), &val); err != nil {
			val = raw
		}
		out[key] = val
	}
	body, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	putResp, err := api.RawPut(path, body, "application/json")
	if err := checkRespErr(putResp, err); err != nil {
		return fmt.Errorf("put settings: %w", err)
	}
	fmt.Printf("settings updated (%d key(s))\n", len(args))
	return nil
}

var buildSettingsCmd = &cobra.Command{
	Use:   "build-settings",
	Short: "Read/write the instance build settings (admin)",
}

var buildSettingsGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show build settings (concurrency + build resources + registry override)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsGet("/api/admin/settings/build")
	},
}

var buildSettingsSetCmd = &cobra.Command{
	Use:   "set <key>=<value> [<key>=<value> ...]",
	Short: "Set build-settings keys (only the keys you name are sent)",
	Args:  cobra.MinimumNArgs(1),
	Example: `  kuso instance-config build-settings set maxConcurrent=2
  kuso instance-config build-settings set memoryLimit=4Gi cpuLimit=2000m`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsSet("/api/admin/settings/build", args, true)
	},
}

var sessionSettingsCmd = &cobra.Command{
	Use:   "session-settings",
	Short: "Read/write the instance session settings (admin)",
}

var sessionSettingsGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show session settings (how long an unused login lasts + never-expire toggle)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsGet("/api/admin/settings/session")
	},
}

var sessionSettingsSetCmd = &cobra.Command{
	Use:   "set <key>=<value> [<key>=<value> ...]",
	Short: "Set session-settings keys (read-modify-write)",
	Args:  cobra.MinimumNArgs(1),
	Example: `  kuso instance-config session-settings set ttlSeconds=2592000
  kuso instance-config session-settings set neverExpire=true`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsSet("/api/admin/settings/session", args, false)
	},
}

var networkSettingsCmd = &cobra.Command{
	Use:   "network-settings",
	Short: "Read/write the instance network settings (admin)",
}

var networkSettingsGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show whether app pods and builds are kept off the nodes' public IPs",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsGet("/api/admin/settings/network")
	},
}

var networkSettingsSetCmd = &cobra.Command{
	Use:   "set blockNodeIPs=true|false",
	Short: "Keep app pods and builds off the nodes' public IPs",
	Long: `Adds every node's public IPv4 address to the egress exceptions of every
project and of the build daemon, or removes them. No pod restarts; it
applies within a couple of minutes.

Apps can still call their own public domains. A pod that uses a node's IP
on purpose (SSH to the host, a database published on the host) loses it.

The server refuses when it can't tell that calls to your own domains stay
inside the cluster. To switch it on anyway:
  kuso api PUT admin/settings/network -f blockNodeIPs=true -f force=true`,
	Args:    cobra.ExactArgs(1),
	Example: "  kuso instance-config network-settings set blockNodeIPs=true",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsSet("/api/admin/settings/network", args, true)
	},
}

var authSettingsCmd = &cobra.Command{
	Use:   "auth-settings",
	Short: "Read/write the instance login settings (admin)",
}

var authSettingsGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show login settings (whether password login is off)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsGet("/api/admin/settings/auth")
	},
}

var authSettingsSetCmd = &cobra.Command{
	Use:   "set localLoginDisabled=<true|false>",
	Short: "Turn password login off or on",
	Long: `Turn password login off or on. Turning it off needs a session that signed
in through GitHub or OAuth2, so do it in the dashboard after signing in that
way; turning it back on works with any admin token. If the provider breaks,
set KUSO_FORCE_LOCAL_LOGIN=true on the kuso-server deployment.`,
	Args:    cobra.ExactArgs(1),
	Example: `  kuso instance-config auth-settings set localLoginDisabled=false`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsSet("/api/admin/settings/auth", args, true)
	},
}

var productionAccessCmd = &cobra.Command{
	Use:   "production-access",
	Short: "Read/write whether project editors may change production (admin)",
}

var productionAccessGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show whether editors may change production, and who they are",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsGet("/api/admin/settings/production-access")
	},
}

var productionAccessSetCmd = &cobra.Command{
	Use:   "set editorsMayEditProduction=true|false",
	Short: "Let project editors change production, or only deploy it",
	Long: `Off (the default), project editors deploy production's tracked branch, roll it
back, restart it and read it, and change every other environment freely. Changing
what production runs with (variables, settings, addons, domains, crons) needs the
project admin role.

On, editors change production too, except for what would expose or run code with
its secrets. It applies from the next request.`,
	Args:    cobra.ExactArgs(1),
	Example: "  kuso instance-config production-access set editorsMayEditProduction=true",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSettingsSet("/api/admin/settings/production-access", args, true)
	},
}

func init() {
	rootCmd.AddCommand(instanceConfigCmd)
	instanceConfigCmd.AddCommand(productionAccessCmd)
	productionAccessCmd.AddCommand(productionAccessGetCmd, productionAccessSetCmd)
	instanceConfigCmd.AddCommand(authSettingsCmd)
	authSettingsCmd.AddCommand(authSettingsGetCmd, authSettingsSetCmd)
	instanceConfigCmd.AddCommand(instanceConfigGetCmd)
	instanceConfigCmd.AddCommand(instanceConfigSetCmd)
	instanceConfigGetCmd.Flags().StringVarP(&outputFormatJSONOnly, "output", "o", "json", "output format: json")

	instanceConfigCmd.AddCommand(buildSettingsCmd)
	buildSettingsCmd.AddCommand(buildSettingsGetCmd)
	buildSettingsCmd.AddCommand(buildSettingsSetCmd)

	instanceConfigCmd.AddCommand(sessionSettingsCmd)
	sessionSettingsCmd.AddCommand(sessionSettingsGetCmd)
	sessionSettingsCmd.AddCommand(sessionSettingsSetCmd)

	instanceConfigCmd.AddCommand(networkSettingsCmd)
	networkSettingsCmd.AddCommand(networkSettingsGetCmd)
	networkSettingsCmd.AddCommand(networkSettingsSetCmd)
}
