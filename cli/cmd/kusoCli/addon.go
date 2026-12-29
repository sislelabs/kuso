package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// addon.go rounds out the `kuso project addon` subtree to match the web
// UI: enable/disable the public TCP endpoint, reveal connection
// credentials, and update a live addon's spec (version / size / HA /
// storage / database). The add/list/subscribe/delete/connect commands
// live in project.go alongside the rest of the addon subtree.

var (
	addonUpdateVersion     string
	addonUpdateSize        string
	addonUpdateStorageSize string
	addonUpdateDatabase    string
	addonUpdateHA          bool
	addonUpdateTLS         string
	addonUpdateSync        string
	addonSecretReveal      bool
	addonSecretKeysOnly    bool
)

// addonPublicTCPCmd groups the public-TCP toggles.
var addonPublicTCPCmd = &cobra.Command{
	Use:     "public-tcp",
	Aliases: []string{"publictcp", "tcp"},
	Short:   "Expose (or hide) an addon on a raw public TCP port",
	Long: `Manage an addon's public TCP endpoint. When enabled, kuso allocates a
port from the cluster's configured pool and binds a Traefik IngressRouteTCP
to the addon's primary Service. Unless you restrict it with --allow-cidr,
the addon's own protocol auth (Postgres SCRAM, Redis ACL, MinIO keys, …) is
the ONLY access gate. Admin-only.`,
}

var (
	addonPublicTCPAllowCIDRs []string
	addonPublicTCPClearCIDRs bool
	addonPublicTCPMaxConns   int32
)

var addonPublicTCPEnableCmd = &cobra.Command{
	Use:   "enable <project> <addon>",
	Short: "Allocate a public TCP port for the addon, or change its restrictions (admin only)",
	Long: `Allocate a public TCP port for the addon. Re-running on an enabled addon
keeps its port and updates only the restrictions you pass:

  --allow-cidr        accept connections only from these CIDRs (repeatable)
  --clear-allow-cidrs accept connections from any source again
  --max-connections   cap concurrent connections per client IP (0 removes the cap)

Restrictions match the source address Traefik sees, which is the real
client only when the Traefik Service preserves it (externalTrafficPolicy:
Local); otherwise every client appears as an in-cluster address.`,
	Example: `  kuso project addon public-tcp enable shop postgres
  kuso project addon public-tcp enable shop postgres --allow-cidr 203.0.113.7/32 --allow-cidr 198.51.100.0/24
  kuso project addon public-tcp enable shop postgres --max-connections 20
  kuso project addon public-tcp enable shop postgres --clear-allow-cidrs
  # then connect at kuso.sislelabs.com:<port> with the addon's own creds`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var opts kusoApi.PublicTCPOptions
		allowSet := cmd.Flags().Changed("allow-cidr")
		if allowSet && addonPublicTCPClearCIDRs {
			return fmt.Errorf("--allow-cidr and --clear-allow-cidrs are mutually exclusive")
		}
		if allowSet {
			ranges := append([]string(nil), addonPublicTCPAllowCIDRs...)
			opts.SourceRanges = &ranges
		} else if addonPublicTCPClearCIDRs {
			opts.SourceRanges = &[]string{}
		}
		if cmd.Flags().Changed("max-connections") {
			n := addonPublicTCPMaxConns
			opts.MaxConnections = &n
		}
		resp, err := api.EnablePublicTCP(args[0], args[1], opts)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("enable public-tcp: %w", err)
		}
		var out struct {
			Port           int      `json:"port"`
			SourceRanges   []string `json:"sourceRanges"`
			MaxConnections int      `json:"maxConnections"`
			Warning        string   `json:"warning"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		fmt.Printf("addon %s/%s exposed on public TCP port %d\n", args[0], args[1], out.Port)
		if len(out.SourceRanges) > 0 {
			fmt.Printf("allowed sources: %s\n", strings.Join(out.SourceRanges, ", "))
		} else {
			fmt.Fprintln(cmd.ErrOrStderr(), "note: reachable from the public internet — the addon's own auth is the only gate (restrict with --allow-cidr)")
		}
		if out.MaxConnections > 0 {
			fmt.Printf("max connections per client IP: %d\n", out.MaxConnections)
		}
		if out.Warning != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+out.Warning)
		}
		return nil
	},
}

var addonPublicTCPDisableYes bool

var addonPublicTCPDisableCmd = &cobra.Command{
	Use:     "disable <project> <addon>",
	Aliases: []string{"rm", "remove"},
	Short:   "Free the addon's public TCP port and remove the route (admin only)",
	Long: `Free the addon's public TCP port and remove the Traefik route. External
clients connected through the endpoint are cut off immediately, and a
later re-enable may allocate a DIFFERENT port — external connection
strings pointing at the old one break.

Prompts for confirmation unless --yes.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonPublicTCPDisableYes,
			fmt.Sprintf("Remove the public TCP endpoint from %s/%s? External clients are cut off and a re-enable may use a different port.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DisablePublicTCP(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("disable public-tcp: %w", err)
		}
		fmt.Printf("public TCP endpoint removed from %s/%s\n", args[0], args[1])
		return nil
	},
}

var addonSecretCmd = &cobra.Command{
	Use:   "secret <project> <addon>",
	Short: "Show an addon's connection details (keys masked unless --reveal)",
	Long: `Print the addon's connection secret. By default values are masked and
only keys are shown; --reveal prints plaintext (DATABASE_URL, passwords,
access keys, …). Revealing values is admin-gated server-side — the same
boundary as reading env values or opening a shell. --keys lists keys only
(viewer-gated) and never touches the values.`,
	Example: `  kuso project addon secret shop storage-staging
  kuso project addon secret shop storage-staging --reveal
  kuso project addon secret shop storage-staging --keys`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, addon := args[0], args[1]

		// --keys: viewer-gated keys-only listing, never fetches values.
		if addonSecretKeysOnly {
			resp, err := api.AddonSecretKeys(project, addon)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("addon secret keys: %w", err)
			}
			var out struct {
				Keys []string `json:"keys"`
			}
			if err := json.Unmarshal(resp.Body(), &out); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			sort.Strings(out.Keys)
			for _, k := range out.Keys {
				fmt.Println(k)
			}
			return nil
		}

		resp, err := api.AddonSecret(project, addon)
		if err != nil {
			return fmt.Errorf("addon secret: %w", err)
		}
		if resp.StatusCode() == 403 {
			return fmt.Errorf("forbidden: revealing addon connection values requires the admin role (use --keys for names only)")
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		var out struct {
			Values map[string]string `json:"values"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			// Same masking contract as the table path below: values stay
			// hidden unless --reveal is passed. JSON is the scriptable
			// surface, so serializing the raw values here would silently
			// bypass the flag.
			vals := out.Values
			if !addonSecretReveal {
				vals = make(map[string]string, len(out.Values))
				for k, v := range out.Values {
					vals[k] = maskSecret(v)
				}
				// A script consuming this JSON used to get real values.
				// Masking is now the default; warn on stderr (never on
				// stdout — the JSON must stay clean) so the breakage is
				// self-explaining and points at the flag.
				fmt.Fprintln(os.Stderr, "warning: connection values are masked; pass --reveal to emit real values")
			}
			b, _ := json.MarshalIndent(vals, "", "  ")
			fmt.Println(string(b))
			return nil
		}
		keys := make([]string, 0, len(out.Values))
		for k := range out.Values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := out.Values[k]
			if !addonSecretReveal {
				v = maskSecret(v)
			}
			fmt.Printf("%s=%s\n", k, v)
		}
		return nil
	},
}

// maskSecret shows only the value's length: even three characters of a
// password are part of it.
func maskSecret(v string) string {
	if v == "" {
		return ""
	}
	return fmt.Sprintf("•••(%d chars)", len(v))
}

// validateAddonTLSFlag gates the --tls flag client-side so a typo'd
// mode fails fast instead of round-tripping to the server's validator.
// Only the two chart-supported modes exist; "verify-full" in particular
// is a common guess that the self-signed cert can never satisfy.
func validateAddonTLSFlag(v string) error {
	if v != "disable" && v != "require" {
		return fmt.Errorf("--tls must be \"disable\" or \"require\", got %q", v)
	}
	return nil
}

func validateSyncReplicationFlag(v string) error {
	if v != "off" && v != "preferred" && v != "required" {
		return fmt.Errorf("--sync-replication must be \"off\", \"preferred\" or \"required\", got %q", v)
	}
	return nil
}

var addonUpdateCmd = &cobra.Command{
	Use:   "update <project> <addon>",
	Short: "Update a live addon's spec (version, size, HA, storage, database, tls, sync replication)",
	Long: `Patch an addon's spec. Only the flags you pass are changed. Some fields
trigger a rolling restart of the addon pod.

--storage-size (or a bigger --size) grows the disk where the storage class can
expand, and is refused with the reason where it can't; a disk never shrinks.
--version, --ha and --database can't change on a live addon: use 'kuso project
addon upgrade' to move a Postgres to a newer major.

--tls flips in-cluster wire TLS on a postgres addon: the DB pod restarts
serving (or dropping) TLS and the conn secret re-renders with the matching
sslmode. Subscribed services keep the OLD sslmode until their pods restart —
redeploy or restart them after the flip. An HA Postgres always serves TLS, so
there only the connection URLs change and the database doesn't restart.

--sync-replication makes a commit on an HA Postgres wait until a standby has
it, so a failover loses no acknowledged commit. 'preferred' goes on without a
standby when none is up; 'required' stops writes until one is back. Nothing
restarts.`,
	Example: `  kuso project addon update beacon beacon-postgres --storage-size 50Gi
  kuso project addon update beacon beacon-cache --size medium
  kuso project addon update beacon beacon-postgres --tls require
  kuso project addon update beacon beacon-postgres --sync-replication required`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var req kusoApi.UpdateAddonRequest
		changed := false
		if cmd.Flags().Changed("version") {
			req.Version = &addonUpdateVersion
			changed = true
		}
		if cmd.Flags().Changed("size") {
			req.Size = &addonUpdateSize
			changed = true
		}
		if cmd.Flags().Changed("storage-size") {
			req.StorageSize = &addonUpdateStorageSize
			changed = true
		}
		if cmd.Flags().Changed("database") {
			req.Database = &addonUpdateDatabase
			changed = true
		}
		if cmd.Flags().Changed("ha") {
			req.HA = &addonUpdateHA
			changed = true
		}
		if cmd.Flags().Changed("tls") {
			if err := validateAddonTLSFlag(addonUpdateTLS); err != nil {
				return err
			}
			req.TLS = &addonUpdateTLS
			changed = true
		}
		if cmd.Flags().Changed("sync-replication") {
			if err := validateSyncReplicationFlag(addonUpdateSync); err != nil {
				return err
			}
			req.SyncReplication = &addonUpdateSync
			changed = true
		}
		if !changed {
			return fmt.Errorf("pass at least one of --version --size --storage-size --database --ha --tls --sync-replication")
		}
		if addonUpdateDryRun {
			return previewAddonUpdate(args[0], args[1], req)
		}
		resp, err := api.UpdateAddon(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("update addon: %w", err)
		}
		fmt.Printf("addon %s/%s updated\n", args[0], args[1])
		return waitAddonSettledIfAsked(args[0], args[1], addonRestartSettle)
	},
}

func init() {
	// Hang the new commands off the existing addon subtree defined in
	// project.go (projectAddonCmd is registered there).
	projectAddonCmd.AddCommand(addonPublicTCPCmd)
	addonPublicTCPCmd.AddCommand(addonPublicTCPEnableCmd)
	addonPublicTCPEnableCmd.Flags().StringArrayVar(&addonPublicTCPAllowCIDRs, "allow-cidr", nil, "only accept connections from this CIDR (repeatable); replaces the current list")
	addonPublicTCPEnableCmd.Flags().BoolVar(&addonPublicTCPClearCIDRs, "clear-allow-cidrs", false, "remove the source allow-list (accept any source)")
	addonPublicTCPEnableCmd.Flags().Int32Var(&addonPublicTCPMaxConns, "max-connections", 0, "max concurrent connections per client IP (0 removes the cap)")
	addonPublicTCPCmd.AddCommand(addonPublicTCPDisableCmd)
	addonPublicTCPDisableCmd.Flags().BoolVarP(&addonPublicTCPDisableYes, "yes", "y", false, "skip the confirmation prompt")

	projectAddonCmd.AddCommand(addonSecretCmd)
	addonSecretCmd.Flags().BoolVar(&addonSecretReveal, "reveal", false, "print plaintext values (admin only)")
	addonSecretCmd.Flags().BoolVar(&addonSecretKeysOnly, "keys", false, "list key names only (viewer-gated, never fetches values)")
	addonSecretCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")

	projectAddonCmd.AddCommand(addonUpdateCmd)
	addonUpdateCmd.Flags().StringVar(&addonUpdateVersion, "version", "", "chart/image version")
	addonUpdateCmd.Flags().StringVar(&addonUpdateSize, "size", "", "tier: tiny|small|medium|large (tiny: postgres, redis, valkey, nats, mailpit, meilisearch only)")
	addonUpdateCmd.Flags().StringVar(&addonUpdateStorageSize, "storage-size", "", "disk size, e.g. 20Gi (can only grow, and only where the storage class can expand)")
	addonUpdateCmd.Flags().StringVar(&addonUpdateDatabase, "database", "", "default database name")
	addonUpdateCmd.Flags().BoolVar(&addonUpdateHA, "ha", false, "enable high-availability (multi-replica)")
	addonUpdateCmd.Flags().StringVar(&addonUpdateSync, "sync-replication", "", "HA postgres: off|preferred|required (commits wait for a standby)")
	addonUpdateCmd.Flags().StringVar(&addonUpdateTLS, "tls", "", "in-cluster wire TLS for postgres: disable|require (restart subscribed services after flipping)")
}
