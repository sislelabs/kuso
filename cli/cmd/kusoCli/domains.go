package kusoCli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso domains` is a discoverable shortcut over the same surface as
// `kuso project service set --domains ...`. The setting-domains flow
// is the most common UI footgun (rolling-restart, cert minting, DNS
// drift) so the CLI gets first-class verbs that explain what is
// actually happening.

var domainsCmd = &cobra.Command{
	Use:   "domains",
	Short: "Manage custom hostnames on a service",
	Long: `Add, remove, or list the custom hostnames bound to a service.

Each kuso service comes with an auto-domain (project.baseDomain or the
cluster default). Custom hostnames live alongside it: traefik mounts
them in the same Ingress and cert-manager mints a Let's Encrypt cert
per host once the DNS A-record points at the cluster IP.

Use 'kuso project update <project> --domain <baseDomain>' to change
the auto-domain for every service in the project at once.`,
}

var (
	domainsListOutput string
	// domainsEnv scopes the domain verbs to a single environment. Empty =
	// service-level: add/remove operate on spec.domains and the server
	// mirrors them to the PRODUCTION env. Set (e.g. "staging",
	// "preview-pr-7") = per-env: operate directly on that env's
	// additionalHosts, so staging can serve its own hostname without
	// production claiming it.
	domainsEnv string
)

// envCRName mirrors the server's envCRNameFor: <project>-<short-svc>-<env>.
func envCRName(project, service, env string) string {
	short := strings.TrimPrefix(service, project+"-")
	return project + "-" + short + "-" + env
}

// findServiceEnv returns the KusoEnvironment users call env of service, and
// its CR name. The name can't be built: a group's copy is
// <project>-<service>-<env>-production.
func findServiceEnv(project, service, env string) (string, json.RawMessage, error) {
	if envCopyTarget != nil && service == envCopyTarget.name {
		env = envCopyTarget.group
	}
	resp, err := api.GetEnvironments(project)
	if err := checkRespErr(resp, err); err != nil {
		return "", nil, fmt.Errorf("list environments: %w", err)
	}
	var envs []json.RawMessage
	if err := json.Unmarshal(resp.Body(), &envs); err != nil {
		return "", nil, fmt.Errorf("decode environments: %w", err)
	}
	for _, raw := range envs {
		var e map[string]any
		if err := json.Unmarshal(raw, &e); err != nil {
			return "", nil, fmt.Errorf("decode environments: %w", err)
		}
		svc, base, group := short(asString(mapAt(e, "spec")["service"]), project), envBaseService(e, project), envGroupOf(e)
		if envMatches(svc, group, project, []string{service}, []string{env}) || envMatches(base, group, project, []string{service}, []string{env}) || namesCopy(svc, base, project, []string{service}) {
			return resourceName(e), raw, nil
		}
	}
	return "", nil, &apiError{msg: fmt.Sprintf("%s/%s has no %s environment; list them with: kuso environment list %s", project, displayService(service), env, project), status: 404, code: "not_found"}
}

var domainsListCmd = &cobra.Command{
	Use:   "list <project> <service>",
	Short: "List custom domains on a service (or one env with --env)",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service := args[0], args[1]

		// --env: read the env CR's host + additionalHosts directly (no
		// service-level spec.domains involved).
		if domainsEnv != "" {
			_, raw, err := findServiceEnv(project, service, domainsEnv)
			if err != nil {
				return err
			}
			var env struct {
				Spec struct {
					Host            string   `json:"host"`
					AdditionalHosts []string `json:"additionalHosts"`
					DomainRoutes    []struct {
						Host string `json:"host"`
						kusoApi.DomainRules
					} `json:"domainRoutes"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				return fmt.Errorf("decode environment: %w", err)
			}
			if domainsListOutput == "json" {
				return jsonOut(env.Spec.AdditionalHosts)
			}
			rules := map[string]string{}
			for _, r := range env.Spec.DomainRoutes {
				rules[strings.ToLower(r.Host)] = describeDomainRules(r.DomainRules)
			}
			fmt.Printf("%s\t(auto-domain)%s\n", env.Spec.Host, rules[strings.ToLower(env.Spec.Host)])
			for _, h := range env.Spec.AdditionalHosts {
				fmt.Printf("%s\t(custom, env=%s)%s\n", h, domainsEnv, rules[strings.ToLower(h)])
			}
			if len(env.Spec.AdditionalHosts) == 0 {
				fmt.Printf("no custom domains on %s/%s env=%s\n", project, displayService(service), domainsEnv)
			}
			return nil
		}

		resp, err := api.GetService(project, service)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get service: %w", err)
		}
		var svc struct {
			Spec struct {
				Domains []struct {
					Host string `json:"host"`
					TLS  bool   `json:"tls"`
					kusoApi.DomainRules
				} `json:"domains"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(resp.Body(), &svc); err != nil {
			return fmt.Errorf("decode service: %w", err)
		}
		// JSON output: round-trip the parsed shape so scripts get a
		// stable schema (no auto-domain — that comes from project
		// settings, list separately if needed).
		if domainsListOutput == "json" {
			return jsonOut(svc.Spec.Domains)
		}
		if len(svc.Spec.Domains) == 0 {
			fmt.Printf("no custom domains on %s/%s — only the auto-domain is bound\n", args[0], args[1])
			return nil
		}
		for _, d := range svc.Spec.Domains {
			tls := "tls"
			if !d.TLS {
				tls = "no-tls"
			}
			fmt.Printf("%s\t%s%s\n", d.Host, tls, describeDomainRules(d.DomainRules))
		}
		return nil
	},
}

var (
	domainsAddNoTLS     bool
	domainsAddTLSSecret string
	domainsAddRules     domainRuleFlags
	domainsRemoveYes    bool
)

// domainRuleFlags are the routing flags shared by `domains add` and
// `environment domain add`.
type domainRuleFlags struct {
	path, redirectTo string
	stripPath        bool
	headers          []string
	replace          bool
}

func (f *domainRuleFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.path, "path", "", "serve only this path and everything under it (e.g. /api)")
	cmd.Flags().BoolVar(&f.stripPath, "strip-path", false, "remove --path before the request reaches the app")
	cmd.Flags().StringVar(&f.redirectTo, "redirect-to", "", "redirect every request to this hostname, keeping path and query")
	cmd.Flags().StringArrayVar(&f.headers, "header", nil, "response header to set, as 'Name: value' (repeatable)")
	cmd.Flags().BoolVar(&f.replace, "replace", false, "overwrite an existing entry for the host, clearing rules not given here")
}

// apply puts the flags on req.
func (f *domainRuleFlags) apply(req *kusoApi.AddDomainRequest) error {
	req.DomainRules = kusoApi.DomainRules{Path: f.path, StripPath: f.stripPath, RedirectTo: f.redirectTo}
	req.Replace = f.replace
	for _, h := range f.headers {
		name, value, ok := strings.Cut(h, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return fmt.Errorf("--header %q: want 'Name: value'", h)
		}
		if req.Headers == nil {
			req.Headers = map[string]string{}
		}
		req.Headers[name] = strings.TrimSpace(value)
	}
	return nil
}

func describeDomainRules(r kusoApi.DomainRules) string {
	var parts []string
	if r.Path != "" {
		parts = append(parts, "path="+r.Path)
	}
	if r.StripPath {
		parts = append(parts, "strip-path")
	}
	if r.RedirectTo != "" {
		parts = append(parts, "redirect-to="+r.RedirectTo)
	}
	names := make([]string, 0, len(r.Headers))
	for name := range r.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		parts = append(parts, name+": "+r.Headers[name])
	}
	if len(parts) == 0 {
		return ""
	}
	return "\t" + strings.Join(parts, "; ")
}

// carryDomainRules copies the rules of hosts that stay in the list, so a
// plain host list doesn't reset them.
func carryDomainRules(next, cur []kusoApi.PatchServiceDomain) {
	for i := range next {
		for _, c := range cur {
			if strings.EqualFold(c.Host, next[i].Host) {
				next[i].DomainRules = c.DomainRules
				if next[i].TLSSecret == "" {
					next[i].TLSSecret = c.TLSSecret
				}
			}
		}
	}
}

var domainsAddCmd = &cobra.Command{
	Use:   "add <project> <service> <host>",
	Short: "Bind a custom hostname to a service",
	Long: `Append a custom hostname to a service. Point the host's DNS at the
cluster; kuso doesn't manage your registrar. After the add, the command
prints the record to create (from the server's ingress address).

cert-manager will mint a Let's Encrypt cert on first request to the
host (HTTP-01 challenge). If the host doesn't resolve to the cluster
yet you'll see traefik default-cert during the propagation window.

Adding a host that is already bound with the same settings fails with
409 and changes nothing. Adding it again with a different --no-tls,
--tls-secret or routing flag updates that host; --replace also clears
the routing flags you leave out.

Routing. --path serves one path of the host, so another service of the
same project can serve the rest; --strip-path hides that path from the
app. --redirect-to sends every request to another hostname (301, or 308
for anything but GET) keeping path and query. --header sets a response
header.

  kuso domains add shop api shop.com --path /api --strip-path
  kuso domains add shop web www.shop.com --redirect-to shop.com
  kuso domains add shop web shop.com --replace --header 'X-Frame-Options: DENY'

Wildcard hosts ("*.example.com") route every matching subdomain and
require --tls-secret — the name of a pre-provisioned wildcard cert
Secret (mint it once with a cert-manager DNS-01 Certificate). No
per-host Let's Encrypt certs are issued for covered subdomains, which
lifts the ~50 certs/week LE ceiling for many-tenant platforms:

  kuso domains add shop web '*.example.com' --tls-secret wildcard-example-tls`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		host := strings.TrimSpace(args[2])
		if host == "" {
			return fmt.Errorf("host must be non-empty")
		}
		project, service := args[0], args[1]
		req := kusoApi.AddDomainRequest{Host: host, TLS: kusoApi.BoolPtr(!domainsAddNoTLS), TLSSecret: domainsAddTLSSecret}
		if err := domainsAddRules.apply(&req); err != nil {
			return err
		}

		// --env: bind directly to that environment's additionalHosts.
		if domainsEnv != "" {
			// Per-env domains always get TLS: the server's AddEnvDomain
			// takes no tls toggle (only tlsSecret, for wildcards), so
			// silently accepting --no-tls here would provision a cert
			// anyway and report success. Fail loudly instead of lying.
			if domainsAddNoTLS {
				return fmt.Errorf("--no-tls is not supported with --env: per-environment domains are always TLS-enabled; " +
					"drop --env to set a plaintext host at the service level")
			}
			resp, err := api.AddEnvDomain(project, service, domainsEnv, req)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("add env domain: %w", err)
			}
			fmt.Printf("bound %s to %s/%s env=%s\n", host, project, service, domainsEnv)
			fmt.Print(dnsTargetHint(host, fetchIngressTarget()))
			if domainsAddWait {
				return waitDomainReady(project, service, domainsEnv, host, true, domainsAddWaitTimeout)
			}
			return nil
		}

		resp, err := api.AddDomain(project, service, req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("add domain: %w", err)
		}
		fmt.Printf("bound %s to %s/%s\n", host, project, service)
		fmt.Print(dnsTargetHint(host, fetchIngressTarget()))
		if domainsAddWait {
			return waitDomainReady(project, service, "", host, !domainsAddNoTLS, domainsAddWaitTimeout)
		}
		return nil
	},
}

var domainsRemoveCmd = &cobra.Command{
	Use:     "remove <project> <service> <host>",
	Aliases: []string{"rm"},
	Short:   "Unbind a custom hostname from a service",
	Long: "Unbind a custom hostname from a service.\n\n" +
		"The host stops serving as soon as the ingress reconciles — this is a\n" +
		"user-visible outage for anyone hitting that URL. Re-adding it later\n" +
		"re-requests a certificate, which counts against the Let's Encrypt\n" +
		"rate limit (50 certs/week per registered domain), so an unbind/rebind\n" +
		"loop can lock you out of issuing certs for that domain.",
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, host := args[0], args[1], args[2]

		// Gate BOTH removal paths (env-scoped and service-scoped) — the
		// live hostname goes dark either way.
		scope := fmt.Sprintf("%s/%s", project, service)
		if domainsEnv != "" {
			scope += " env=" + domainsEnv
			if err := requireEnvDomain(project, service, domainsEnv, host); err != nil {
				return err
			}
		}
		if err := confirmDestructive(domainsRemoveYes,
			fmt.Sprintf("Unbind %s from %s? The hostname stops serving and re-adding it re-requests a certificate.", host, scope)); err != nil {
			return err
		}

		if domainsEnv != "" {
			resp, err := api.RemoveEnvDomain(project, service, domainsEnv, host)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("remove env domain: %w", err)
			}
			fmt.Printf("unbound %s from %s/%s env=%s\n", host, project, service, domainsEnv)
			return nil
		}

		resp, err := api.RemoveDomain(project, service, host)
		if err != nil {
			return fmt.Errorf("remove domain: %w", err)
		}
		if resp.StatusCode() == 404 {
			return fmt.Errorf("%s is not bound to %s/%s", host, project, service)
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		fmt.Printf("unbound %s from %s/%s\n", host, project, service)
		return nil
	},
}

func init() {
	domainsAddCmd.Flags().BoolVar(&domainsAddNoTLS, "no-tls", false, "for a host that can't get a certificate (not a public name): route it over HTTP only; refused for public hostnames, which are always HTTPS")
	domainsAddCmd.Flags().StringVar(&domainsAddTLSSecret, "tls-secret", "", "pre-provisioned TLS secret name (required for wildcard hosts)")
	domainsAddRules.register(domainsAddCmd)
	domainsRemoveCmd.Flags().BoolVarP(&domainsRemoveYes, "yes", "y", false, "skip the confirmation prompt")
	// --env on the group: scope add/remove/list to one environment. Empty
	// (default) = service-level (the server mirrors to production).
	domainsCmd.PersistentFlags().StringVar(&domainsEnv, "env", "",
		"scope to one environment (e.g. staging, preview-pr-7); empty = service-level + production mirror")
	// domainsListOutput was declared and read (twice) but its flag was
	// never registered, so `kuso domains list p s -o json` failed with
	// "unknown shorthand flag: 'o'" and the JSON branch was dead code.
	// Bind its own variable rather than the shared outputFormat — see
	// output_format_test.go for why that global is not safe to reuse.
	domainsListCmd.Flags().StringVarP(&domainsListOutput, "output", "o", "table", "output format [table, json]")
	domainsCmd.AddCommand(domainsListCmd, domainsAddCmd, domainsRemoveCmd)
	rootCmd.AddCommand(domainsCmd)
}

// fetchIngressTarget reads GET /api/config/ingress. Nil on any failure,
// including a 404 from servers that predate the endpoint.
func fetchIngressTarget() *kusoApi.IngressTarget {
	resp, err := api.GetIngressTarget()
	if err != nil || resp.StatusCode() >= 300 {
		return nil
	}
	var t kusoApi.IngressTarget
	if json.Unmarshal(resp.Body(), &t) != nil {
		return nil
	}
	return &t
}

// dnsTargetHint tells the user which DNS record to create for host.
// Wildcard hosts get the same advice; the record name is the pattern.
func dnsTargetHint(host string, t *kusoApi.IngressTarget) string {
	if t == nil || t.Source == "none" || (len(t.IPs) == 0 && len(t.Hostnames) == 0) {
		return "Point DNS for " + host + " at your cluster's public IP (find it with: kuso node list)\n"
	}
	var b strings.Builder
	switch {
	case len(t.IPs) == 1:
		fmt.Fprintf(&b, "Point an A record for %s at %s\n", host, t.IPs[0])
	case len(t.IPs) > 1:
		fmt.Fprintf(&b, "Point A records for %s at any of: %s\n", host, strings.Join(t.IPs, ", "))
	default:
		fmt.Fprintf(&b, "Point a CNAME record for %s at %s\n", host, t.Hostnames[0])
	}
	return b.String()
}
