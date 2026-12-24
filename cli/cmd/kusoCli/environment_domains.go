// environment_domains.go adds the env-scoped domain subtree:
//
//	kuso environment domain add <project> <service> <env> <host>
//	kuso environment domain rm  <project> <service> <env> <host>
//	kuso environment domain set <project> <service> <env> [host...]
//
// These bind extra DNS names to ONE environment's additionalHosts
// (per-env routing) rather than the service as a whole — the wire
// surface behind the dashboard's per-env Networking section. add/rm
// are incremental; set replaces the whole list (no args = clear all).
//
// Registered on environmentCmd (defined in environment.go) via this
// file's own init().

package kusoCli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var environmentDomainCmd = &cobra.Command{
	Use:     "domain",
	Aliases: []string{"domains"},
	Short:   "Manage an environment's additional hostnames (per-env routing)",
	Long: `Bind extra DNS names to ONE environment (staging, preview-pr-N, …) instead
of the service as a whole. A host may only be claimed by one env at a time,
except that services of one project may split it with --path. Adding a
host already routed elsewhere returns 409.`,
}

var (
	envDomainAddTLSSecret string
	envDomainAddRules     domainRuleFlags
)

var environmentDomainAddCmd = &cobra.Command{
	Use:   "add <project> <service> <env> <host>",
	Short: "Add one hostname to an environment's additionalHosts",
	Example: `  kuso environment domain add shop api staging api-staging.example.com
  kuso environment domain add shop api staging staging.example.com --path /api --strip-path`,
	Args: cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, env, host := args[0], args[1], args[2], args[3]
		req := kusoApi.AddDomainRequest{Host: host, TLSSecret: envDomainAddTLSSecret}
		if err := envDomainAddRules.apply(&req); err != nil {
			return err
		}
		resp, err := api.AddEnvDomain(project, service, env, req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("add env domain: %w", err)
		}
		fmt.Printf("added %s to %s/%s env %s\n", host, project, service, env)
		return nil
	},
}

// envDomainRmYes / envDomainSetYes — bound locally, one per command.
var (
	envDomainRmYes  bool
	envDomainSetYes bool
)

var environmentDomainRmCmd = &cobra.Command{
	Use:     "rm <project> <service> <env> <host>",
	Aliases: []string{"remove", "delete"},
	Short:   "Remove one hostname from an environment's additionalHosts",
	Long: "Remove one hostname from an environment's additionalHosts.\n\n" +
		"The host stops serving as soon as the ingress reconciles — a\n" +
		"user-visible outage for anyone hitting that URL. Re-adding it later\n" +
		"re-requests a certificate, which counts against the Let's Encrypt\n" +
		"rate limit (50 certs/week per registered domain).",
	Example: `  kuso environment domain rm shop api staging api-staging.example.com`,
	Args:    cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, env, host := args[0], args[1], args[2], args[3]
		if err := requireEnvDomain(project, service, env, host); err != nil {
			return err
		}
		// Same guard + wording as the twin `domains remove` — the live
		// hostname goes dark either way.
		if err := confirmDestructive(envDomainRmYes,
			fmt.Sprintf("Unbind %s from %s/%s env %s? The hostname stops serving and re-adding it re-requests a certificate.",
				host, project, service, env)); err != nil {
			return err
		}
		resp, err := api.RemoveEnvDomain(project, service, env, host)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("remove env domain: %w", err)
		}
		fmt.Printf("removed %s from %s/%s env %s\n", host, project, service, env)
		return nil
	},
}

// requireEnvDomain fails when env doesn't serve host, which the server's
// remove answers with success. An env this can't read is left to the server.
func requireEnvDomain(project, service, env, host string) error {
	resp, err := api.GetEnvironment(project, envCRName(project, service, env))
	if checkRespErr(resp, err) != nil {
		return nil
	}
	var cr struct {
		Spec struct {
			AdditionalHosts []string `json:"additionalHosts"`
			WildcardDomains []struct {
				Host string `json:"host"`
			} `json:"wildcardDomains"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(resp.Body(), &cr); err != nil {
		return fmt.Errorf("decode environment: %w", err)
	}
	hosts := cr.Spec.AdditionalHosts
	for _, w := range cr.Spec.WildcardDomains {
		hosts = append(hosts, w.Host)
	}
	if slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, strings.TrimSpace(host)) }) {
		return nil
	}
	return fmt.Errorf("%s is not bound to %s/%s env %s", host, project, service, env)
}

var environmentDomainSetCmd = &cobra.Command{
	Use:   "set <project> <service> <env> [host...]",
	Short: "Replace an environment's additionalHosts list (no hosts = clear all)",
	Long: `Replace the environment's entire additionalHosts list with the hosts given.
Pass no hosts to clear every additional host on that env.

Any host dropped from the list stops serving as soon as the ingress
reconciles, and re-adding one later re-requests its certificate
(Let's Encrypt rate limits apply).`,
	Example: `  kuso environment domain set shop api staging a.example.com b.example.com
  kuso environment domain set shop api staging   # clears all`,
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, env := args[0], args[1], args[2]
		hosts := args[3:]
		// This is a whole-list REPLACE: anything not in the new list goes
		// dark. Guard it like `domains remove`, with a sharper prompt for
		// the clear-all form.
		prompt := fmt.Sprintf("Replace additionalHosts on %s/%s env %s with %d host(s)? Hosts not in the new list stop serving.",
			project, service, env, len(hosts))
		if len(hosts) == 0 {
			prompt = fmt.Sprintf("Clear ALL additional hosts on %s/%s env %s? Every additional hostname stops serving.",
				project, service, env)
		}
		if err := confirmDestructive(envDomainSetYes, prompt); err != nil {
			return err
		}
		resp, err := api.SetEnvDomains(project, service, env, hosts)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("set env domains: %w", err)
		}
		fmt.Printf("set %d host(s) on %s/%s env %s\n", len(hosts), project, service, env)
		return nil
	},
}

func init() {
	// environmentCmd is the package-level var defined in environment.go.
	environmentCmd.AddCommand(environmentDomainCmd)
	environmentDomainAddCmd.Flags().StringVar(&envDomainAddTLSSecret, "tls-secret", "", "pre-provisioned TLS secret name (required for wildcard hosts)")
	envDomainAddRules.register(environmentDomainAddCmd)
	environmentDomainCmd.AddCommand(environmentDomainAddCmd)
	environmentDomainRmCmd.Flags().BoolVarP(&envDomainRmYes, "yes", "y", false, "skip the confirmation prompt")
	environmentDomainCmd.AddCommand(environmentDomainRmCmd)
	environmentDomainSetCmd.Flags().BoolVarP(&envDomainSetYes, "yes", "y", false, "skip the confirmation prompt")
	environmentDomainCmd.AddCommand(environmentDomainSetCmd)
}
