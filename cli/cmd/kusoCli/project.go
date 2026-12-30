package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"kuso/pkg/kusoApi"
)

// `kuso project` covers project lifecycle. Mirrors the v0.2 server REST
// surface (POST /api/projects, DELETE /api/projects/:p, etc.) and stays
// agent-friendly: every flag is required, no interactive survey prompts.

var projectCmd = &cobra.Command{
	Use:   "project",
	Short: "Manage projects (create, delete, describe)",
}

// ---------------- project create ----------------

var (
	projectCreateRepo           string
	projectCreateBranch         string
	projectCreateDomain         string
	projectCreatePreviews       bool
	projectCreateInstallationID int64
	projectCreateNamespace      string
)

var projectCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create a new project",
	Args:  cobra.ExactArgs(1),
	Example: `  kuso project create beacon --repo https://github.com/sislelabs/beacon
  kuso project create beacon --repo ... --branch main --previews --domain beacon.example.com
  kuso project create tools     # no repo: services run ready-made images`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.CreateProjectRequest{
			Name:       args[0],
			BaseDomain: projectCreateDomain,
			Namespace:  projectCreateNamespace,
			Previews:   &kusoApi.PreviewsSettings{Enabled: projectCreatePreviews},
		}
		if projectCreateRepo != "" {
			req.DefaultRepo = &kusoApi.RepoRef{URL: projectCreateRepo, DefaultBranch: projectCreateBranch}
		}
		if projectCreateInstallationID > 0 {
			req.GitHub = &kusoApi.GitHubInstallationRef{InstallationID: projectCreateInstallationID}
		}
		resp, err := api.CreateProject(req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("create: %w", err)
		}
		fmt.Printf("project %s created\n", args[0])
		if projectCreatePreviews {
			fmt.Println("note: PR previews copy a staging environment's config and secrets; PRs are skipped until the project has a staging environment")
		}
		return nil
	},
}

// ---------------- project update ----------------

var (
	projectUpdateBranch         string
	projectUpdateRepo           string
	projectUpdateDomain         string
	projectUpdateDescription    string
	projectUpdateInstallation   int64
	projectUpdateInstallReset   bool
	projectUpdatePreviews       string // "on" | "off" | "" (leave alone)
	projectUpdatePreviewsTTL    int
	projectUpdatePreviewsDomain string // base domain for preview hosts, "" = leave alone
	projectUpdatePreviewsAuth   string // htpasswd Secret previews sit behind, "" = public
	projectUpdatePreviewsDrafts string // "on" | "off": skip draft PRs
	projectUpdatePreviewsLabel  string // label a PR needs for a preview, "" = none
	projectUpdateBranchEnvs     string // branch pattern for branch envs, "" = off
	projectUpdateBranchEnvsTTL  string
	projectUpdateBranchEnvsMax  int
	projectUpdateReclaimDays    int
	projectUpdateAlwaysOn       string // "on" | "off" | "" (leave alone)
	projectUpdateDeps           string // "on" | "off" | "" (leave alone)
	projectUpdateDepsAutomerge  string // "minor" | "all" | "off" | "" (leave alone)
	projectUpdateIncidentMon    string // "on" | "off" | "" (leave alone)
	projectUpdateRepoPath       string
	projectUpdateRepoClear      bool
)

var projectUpdateCmd = &cobra.Command{
	Use:   "update <name>",
	Short: "Patch a project's spec (defaults left alone unless flagged)",
	Long: `Update specific fields on a project. Only the flags you pass are
changed; everything else is left as-is. To explicitly disable previews
use --previews=off; to enable, --previews=on (the project needs a staging
environment first: previews copy its config and secrets, never
production's). To detach a GitHub App
installation use --github-installation-clear (sets installationId to 0).`,
	Args: cobra.ExactArgs(1),
	Example: `  kuso project update beacon --previews=on
  kuso project update beacon --branch develop --domain beacon.example.com
  kuso project update beacon --github-installation 12345678
  kuso project update beacon --github-installation-clear
  kuso project update beacon --repo-path apps/api
  kuso project update beacon --repo-clear
  kuso project update beacon --incident-monitoring=on
  kuso project update beacon --previews-skip-drafts=on --previews-require-label preview
  kuso project update beacon --branch-envs 'agent/*' --branch-envs-ttl 48h
  kuso project update beacon --previews-reclaim-days 0
  kuso project update beacon --config-as-code off`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.UpdateProjectRequest{}
		if cmd.Flags().Changed("description") {
			req.Description = kusoApi.StringPtr(projectUpdateDescription)
		}
		if cmd.Flags().Changed("domain") {
			req.BaseDomain = kusoApi.StringPtr(projectUpdateDomain)
		}
		if projectUpdateRepoClear {
			if cmd.Flags().Changed("repo") || cmd.Flags().Changed("branch") || cmd.Flags().Changed("repo-path") {
				return fmt.Errorf("--repo-clear can't be combined with --repo / --branch / --repo-path")
			}
			req.ClearDefaultRepo = true
		} else if cmd.Flags().Changed("repo") || cmd.Flags().Changed("branch") || cmd.Flags().Changed("repo-path") {
			req.DefaultRepo = &kusoApi.RepoRef{
				URL:           projectUpdateRepo,
				DefaultBranch: projectUpdateBranch,
				Path:          projectUpdateRepoPath,
			}
			// The server reads an all-empty defaultRepo as "remove it";
			// only --repo-clear should do that.
			if *req.DefaultRepo == (kusoApi.RepoRef{}) {
				return fmt.Errorf("--repo / --branch / --repo-path are empty; use --repo-clear to remove the default repo")
			}
		}
		if cmd.Flags().Changed("incident-monitoring") {
			switch projectUpdateIncidentMon {
			case "on", "true", "yes":
				req.IncidentMonitoring = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.IncidentMonitoring = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--incident-monitoring must be on|off (got %q)", projectUpdateIncidentMon)
			}
		}
		if projectUpdateInstallReset {
			req.GitHub = &kusoApi.GitHubInstallationRef{InstallationID: 0}
		} else if cmd.Flags().Changed("github-installation") {
			req.GitHub = &kusoApi.GitHubInstallationRef{InstallationID: projectUpdateInstallation}
		}
		if cmd.Flags().Changed("previews") || cmd.Flags().Changed("previews-ttl") || cmd.Flags().Changed("previews-domain") || cmd.Flags().Changed("previews-auth-secret") ||
			cmd.Flags().Changed("previews-skip-drafts") || cmd.Flags().Changed("previews-require-label") ||
			cmd.Flags().Changed("branch-envs") || cmd.Flags().Changed("branch-envs-ttl") || cmd.Flags().Changed("branch-envs-max") ||
			cmd.Flags().Changed("previews-reclaim-days") {
			pv := &kusoApi.PreviewsPatch{}
			switch projectUpdatePreviews {
			case "on", "true", "yes":
				pv.Enabled = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				pv.Enabled = kusoApi.BoolPtr(false)
			case "":
				// leave alone
			default:
				return fmt.Errorf("--previews must be on|off (got %q)", projectUpdatePreviews)
			}
			if cmd.Flags().Changed("previews-ttl") {
				pv.TTLDays = kusoApi.IntPtr(projectUpdatePreviewsTTL)
			}
			if cmd.Flags().Changed("previews-domain") {
				pv.BaseDomain = kusoApi.StringPtr(projectUpdatePreviewsDomain)
			}
			if cmd.Flags().Changed("previews-auth-secret") {
				pv.BasicAuthSecret = kusoApi.StringPtr(projectUpdatePreviewsAuth)
			}
			if cmd.Flags().Changed("previews-skip-drafts") {
				switch projectUpdatePreviewsDrafts {
				case "on", "true", "yes":
					pv.SkipDrafts = kusoApi.BoolPtr(true)
				case "off", "false", "no":
					pv.SkipDrafts = kusoApi.BoolPtr(false)
				default:
					return fmt.Errorf("--previews-skip-drafts must be on|off (got %q)", projectUpdatePreviewsDrafts)
				}
			}
			if cmd.Flags().Changed("previews-require-label") {
				pv.RequireLabel = kusoApi.StringPtr(projectUpdatePreviewsLabel)
			}
			if cmd.Flags().Changed("branch-envs") {
				pv.BranchEnvs = &kusoApi.BranchEnvsSettings{Pattern: projectUpdateBranchEnvs, TTL: projectUpdateBranchEnvsTTL, Max: projectUpdateBranchEnvsMax}
			} else if cmd.Flags().Changed("branch-envs-ttl") || cmd.Flags().Changed("branch-envs-max") {
				return fmt.Errorf("--branch-envs-ttl / --branch-envs-max go with --branch-envs <pattern> (the setting is replaced as a whole)")
			}
			if cmd.Flags().Changed("previews-reclaim-days") {
				pv.ReclaimAfterDays = kusoApi.IntPtr(projectUpdateReclaimDays)
			}
			req.Previews = pv
		}
		if dp, err := dependencyUpdatesFlags(cmd.Flags().Changed, projectUpdateDeps, projectUpdateDepsAutomerge); err != nil {
			return err
		} else if dp != nil {
			req.DependencyUpdates = dp
		}
		if cmd.Flags().Changed("always-on") {
			switch projectUpdateAlwaysOn {
			case "on", "true", "yes":
				req.AlwaysOn = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.AlwaysOn = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--always-on must be on|off (got %q)", projectUpdateAlwaysOn)
			}
		}
		req.RequestLimits = requestLimitFlags(cmd)
		if err := configAsCodeFlags(cmd, &req); err != nil {
			return err
		}
		resp, err := api.UpdateProject(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("update: %w", err)
		}
		fmt.Printf("project %s updated\n", args[0])
		return nil
	},
}

// ---------------- project delete ----------------

var (
	projectDeleteYes       bool
	projectDeletePurgeData bool
)

var projectDeleteCmd = &cobra.Command{
	Use:     "delete <name>",
	Aliases: []string{"rm"},
	Short:   "Delete a project (cascades to services, envs, addons; PVCs are KEPT unless --purge-data)",
	Long: `Delete a kuso project and every owned resource (services, envs,
addons, builds, secrets).

Addon PVCs are KEPT by default. The helm-operator stamps
"helm.sh/resource-policy: keep" on every addon PVC so an accidental
project delete doesn't turn into accidental data loss. Pass
--purge-data to also wipe the PVCs — required when you actually
want a clean slate. Without it, a delete+recreate cycle with the
same names picks the OLD data back up (the addon conn Secret is
kept alongside the PVC, so the old password still matches).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if projectDeletePurgeData {
			// The biggest delete kuso has: type-the-name, like gh repo delete.
			if err := confirmTypedName(projectDeleteYes, args[0], fmt.Sprintf(
				"Delete project %q AND PURGE ALL DATA (PVCs)? Once it leaves the recycle bin this is irreversible.", args[0])); err != nil {
				return err
			}
		} else if err := confirmDestructive(projectDeleteYes,
			fmt.Sprintf("Delete project %q (cascades to services, envs, addons)?", args[0])); err != nil {
			return err
		}
		resp, err := api.DeleteProjectOpts(args[0], kusoApi.DeleteProjectOptions{PurgeData: projectDeletePurgeData})
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete: %w", err)
		}
		fmt.Print(projectDeletedMsg(args[0], projectDeletePurgeData, resp.Body()))
		return nil
	},
}

// projectDeletedMsg renders the delete result. A 200 body carries
// warnings when the project was deleted but a cleanup step left
// something behind (e.g. RBAC forbade deleting its namespace).
func projectDeletedMsg(name string, purged bool, body []byte) string {
	suffix := ""
	if purged {
		suffix = " (PVCs purged)"
	}
	var res struct {
		Warnings []string `json:"warnings"`
		Pending  bool     `json:"pending"`
	}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &res)
	}
	verb := "deleted"
	if res.Pending {
		verb, suffix = "is being deleted", ""
	}
	out := fmt.Sprintf("project %s %s%s\n", name, verb, suffix)
	if !purged {
		out += fmt.Sprintf("its volumes and database credentials were kept: a new project %s with the same service and addon names gets that data back, and nothing lists it until then. To erase it, recreate the project and delete it with --purge-data\n", name)
	}
	for _, w := range res.Warnings {
		out += "WARNING: " + w + "\n"
	}
	return out
}

// ---------------- project describe ----------------

var projectDescribeCmd = &cobra.Command{
	Use:     "describe <name>",
	Aliases: []string{"get"},
	Short:   "Show a project with its services, environments, and addons",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetProject(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get: %w", err)
		}
		var data map[string]any
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(data)
		default:
			project := mapAt(data, "project")
			spec := mapAt(project, "spec")
			repo := mapAt(spec, "defaultRepo")
			previews := mapAt(spec, "previews")
			fmt.Printf("project: %s\n", asString(mapAt(project, "metadata")["name"]))
			fmt.Printf("  repo:      %s\n", asString(repo["url"]))
			fmt.Printf("  branch:    %s\n", asString(repo["defaultBranch"]))
			fmt.Printf("  base:      %s\n", asString(spec["baseDomain"]))
			fmt.Printf("  previews:  %s\n", boolText(previews["enabled"]))
			if be := mapAt(previews, "branchEnvs"); asString(be["pattern"]) != "" {
				fmt.Printf("  branch envs: pushes to %s\n", asString(be["pattern"]))
			}

			services, _ := data["services"].([]any)
			envs, _ := data["environments"].([]any)
			// The describe rollup carries no addons; count them from the
			// addons endpoint and say so when that call fails rather than
			// printing a confident 0.
			addonCount := "?"
			if ar, err := api.GetAddonsForProject(args[0]); err == nil && ar.StatusCode() < 300 {
				var addons []json.RawMessage
				if json.Unmarshal(ar.Body(), &addons) == nil {
					addonCount = strconv.Itoa(len(addons))
				}
			}
			fmt.Printf("services (%d), environments (%d), addons (%s)\n",
				len(services), len(envs), addonCount)
			return nil
		}
	},
}

// ---------------- project service add ----------------

var (
	serviceAddPath        string
	serviceAddRepo        string
	serviceAddBranch      string
	serviceAddRuntime     string
	serviceAddDockerfile  string
	serviceAddPort        int
	serviceAddImageRepo   string
	serviceAddImageTag    string
	serviceAddFromService string
	serviceAddCommand     []string
	// --replicas: HPA min. 0 = use chart default (1). Setting this to
	// 2 is the cheapest way to get rolling updates without a request
	// gap, and the cheapest way to survive a node drain.
	serviceAddMinReplicas int
	serviceAddMaxReplicas int
	serviceAddNoBuild     bool
	serviceAddWait        bool
	serviceAddWaitTimeout time.Duration
)

var projectServiceCmd = &cobra.Command{
	Use:   "service",
	Short: "Manage services within a project",
}

// serviceCmd is the top-level alias for `kuso project service ...`.
// Lets users type `kuso service add <project> <name>` directly, mirroring
// `kuso project create`. The subcommands themselves are shared with
// projectServiceCmd via init() — same RunE, same flags, same examples.
var serviceCmd = &cobra.Command{
	Use:     "service",
	Aliases: []string{"svc"},
	Short:   "Manage services (alias for `kuso project service`)",
}

// requestLimitFlags builds the requestLimits patch from whichever of the
// three ingress-limit flags were passed; nil when none were.
func requestLimitFlags(cmd *cobra.Command) *kusoApi.RequestLimitsPatch {
	var out *kusoApi.RequestLimitsPatch
	for _, f := range []struct {
		name string
		val  int
		dst  func(*kusoApi.RequestLimitsPatch) **int
	}{
		{"max-concurrent", limitMaxConcurrent, func(p *kusoApi.RequestLimitsPatch) **int { return &p.MaxConcurrent }},
		{"rate-limit", limitRate, func(p *kusoApi.RequestLimitsPatch) **int { return &p.RatePerSecond }},
		{"rate-burst", limitBurst, func(p *kusoApi.RequestLimitsPatch) **int { return &p.Burst }},
	} {
		if !cmd.Flags().Changed(f.name) {
			continue
		}
		if out == nil {
			out = &kusoApi.RequestLimitsPatch{}
		}
		v := f.val
		*f.dst(out) = &v
	}
	return out
}

// addRequestLimitFlags registers the ingress-limit flags. capFallback
// and rateFallback say what 0 means at this level.
func addRequestLimitFlags(cmd *cobra.Command, capFallback, rateFallback string) {
	cmd.Flags().IntVar(&limitMaxConcurrent, "max-concurrent", 0, "requests in flight at once per ingress replica before the service answers 429 (-1 = no cap, 0 = "+capFallback+")")
	cmd.Flags().IntVar(&limitRate, "rate-limit", 0, "requests per second per ingress replica (-1 = no limit, 0 = "+rateFallback+")")
	cmd.Flags().IntVar(&limitBurst, "rate-burst", 0, "requests allowed above --rate-limit in a burst (0 = the rate)")
}

// runServiceAdd is shared by both `kuso project service add` and the
// top-level `kuso service add` aliases. Same flags, same behavior.
var serviceSkipImageCheck bool

// splitImageFlags accepts "repo:tag" in --image-repo: the tag moves to
// --image-tag, and giving both is an error.
func splitImageFlags(repo, tag *string) error {
	r := *repo
	i := strings.LastIndexByte(r, ':')
	if i < 0 || i < strings.LastIndexByte(r, '/') || strings.Contains(r, "@") {
		return nil
	}
	if *tag != "" && *tag != r[i+1:] {
		return fmt.Errorf("--image-repo %s already carries a tag; pass the repository alone with --image-tag %s", r, *tag)
	}
	*repo, *tag = r[:i], r[i+1:]
	return nil
}

// imageCheckHint names the flag instead of the HTTP parameter.
func imageCheckHint(err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		ae.msg = strings.ReplaceAll(ae.msg, "?skipImageCheck=true", "--skip-image-check")
	}
	return err
}

// checkReplicasFlag refuses replica counts below 1: "--replicas 0" reads as
// "stop" or "sleep", and each has its own command.
func checkReplicasFlag(name string, v int) error {
	if (name != "replicas" && name != "max-replicas") || v > 0 {
		return nil
	}
	return fmt.Errorf("--%s must be at least 1 (got %d); to run none, use 'kuso project service stop', or 'kuso project service sleep <project> <service> on' to scale to zero when idle", name, v)
}

var runServiceAdd = func(cmd *cobra.Command, args []string) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	command, err := parseArgvFlag("--command", serviceAddCommand)
	if err != nil {
		return err
	}
	req := kusoApi.CreateServiceRequest{
		Name:       args[1],
		Runtime:    serviceAddRuntime,
		Dockerfile: serviceAddDockerfile,
		Port:       int32(serviceAddPort),
		Repo: &kusoApi.ServiceRepoSpec{
			URL:           strings.TrimSpace(serviceAddRepo),
			Path:          serviceAddPath,
			DefaultBranch: serviceAddBranch,
		},
		Command:        command,
		SkipFirstBuild: serviceAddNoBuild,
	}
	// Build a ServiceScale only when the user actually set a flag —
	// passing an all-zero struct would clobber the chart's defaults
	// (Min=1, Max=5) with explicit 0s, which the operator interprets
	// as "scale to zero", which is almost never what `--replicas 0`
	// would mean to a user typing the flag.
	for name, v := range map[string]int{"replicas": serviceAddMinReplicas, "max-replicas": serviceAddMaxReplicas} {
		if cmd.Flags().Changed(name) {
			if err := checkReplicasFlag(name, v); err != nil {
				return err
			}
		}
	}
	if serviceAddMinReplicas > 0 || serviceAddMaxReplicas > 0 {
		req.Scale = &kusoApi.ServiceScale{
			Max: serviceAddMaxReplicas,
		}
		if serviceAddMinReplicas > 0 {
			req.Scale.Min = &serviceAddMinReplicas
		}
		// If only min is set, default max to min so the autoscaler
		// doesn't render a Max < Min and refuse to schedule. Mirrors
		// what `kuso service set` does on a partial update.
		if serviceAddMaxReplicas == 0 {
			req.Scale.Max = serviceAddMinReplicas
		}
	}
	if err := splitImageFlags(&serviceAddImageRepo, &serviceAddImageTag); err != nil {
		return err
	}
	api.SkipImageCheck(serviceSkipImageCheck)
	// runtime=image: point kuso at a pre-built image instead of a
	// repo. The server requires image.repository when runtime is
	// "image" and rejects the request otherwise; the CLI mirrors
	// that check so the failure is friendly.
	if serviceAddRuntime == "image" || serviceAddRuntime == "worker" && serviceAddImageRepo != "" {
		if serviceAddImageRepo == "" {
			return fmt.Errorf("--runtime=image requires --image-repo (e.g. ghcr.io/owner/app)")
		}
		req.Image = &kusoApi.ServiceImageSpec{
			Repository: serviceAddImageRepo,
			Tag:        serviceAddImageTag,
		}
	} else if serviceAddImageRepo != "" || serviceAddImageTag != "" {
		return fmt.Errorf("--image-repo / --image-tag only valid with --runtime=image or --runtime=worker")
	}
	// runtime=worker: no repo of its own; runs the sibling's image
	// (--from-service) or one from a registry (--image-repo). Friendly
	// client-side check; the server enforces the same constraint.
	if serviceAddRuntime == "worker" {
		if (serviceAddFromService == "") == (serviceAddImageRepo == "") {
			return fmt.Errorf("--runtime=worker needs --from-service (the sibling service whose image to reuse) or --image-repo (an image from a registry), not both")
		}
		req.FromService = serviceAddFromService
		if serviceAddRepo != "" || serviceAddBranch != "" {
			return fmt.Errorf("--repo / --branch not valid with --runtime=worker (it runs an existing image)")
		}
		// Workers don't build independently. Drop the default "."
		// repo path so the server-side spec stays clean (the worker
		// CR has no Repo block at all).
		req.Repo = nil
		if len(command) == 0 {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: --runtime=worker without --command runs the image's default ENTRYPOINT; usually you want --command ./worker (or similar)\n")
		}
	} else if serviceAddFromService != "" {
		return fmt.Errorf("--from-service only valid with --runtime=worker (got runtime=%q)", serviceAddRuntime)
	}
	if req.Repo != nil {
		token, terr := resolveRepoToken(cmd)
		if terr != nil {
			return terr
		}
		req.Repo.Token = token
	}
	if req.Runtime == "" && req.Repo != nil {
		det, derr := detectServiceRuntime(args[0], req.Repo.URL, req.Repo.DefaultBranch, req.Repo.Path, req.Repo.Token)
		if derr != nil {
			req.Runtime = "nixpacks"
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: couldn't detect runtime (%v); using nixpacks — pass --runtime to override\n", derr)
		} else {
			req.Runtime = det.Runtime
			if req.Port == 0 && det.Port > 0 {
				req.Port = int32(det.Port)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "detected runtime: %s (%s)\n", det.Runtime, det.Reason)
		}
	}
	res, err := serviceAddResources(cmd)
	if err != nil {
		return err
	}
	req.Resources = res
	if err := applyServiceAddFields(cmd, &req); err != nil {
		return err
	}
	resp, err := api.AddService(args[0], req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("add service: %w", imageCheckHint(err))
	}
	var created struct {
		FirstBuild *serviceFirstBuild `json:"firstBuild"`
	}
	_ = json.Unmarshal(resp.Body(), &created)
	host := ""
	if er, err := api.GetEnvironment(args[0], envCRName(args[0], args[1], "production")); err == nil && er.StatusCode() < 300 {
		var env struct {
			Spec struct {
				Host string `json:"host"`
			} `json:"spec"`
		}
		if json.Unmarshal(er.Body(), &env) == nil {
			host = env.Spec.Host
		}
	}
	fmt.Print(serviceAddedSummary(args[0], args[1], host, created.FirstBuild))
	if len(req.Command) > 0 {
		fmt.Printf("  command: %s\n", shellArgv(req.Command))
	}
	if req.Release != nil {
		fmt.Printf("  release hook: %s\n", shellArgv(req.Release.Command))
	}
	if !serviceAddWait {
		return nil
	}
	return waitServiceAdded(args[0], args[1], created.FirstBuild)
}

// waitServiceAdded is service add --wait: the first build and its rollout,
// or for a service that deploys without a build (an image), the rollout.
func waitServiceAdded(project, service string, fb *serviceFirstBuild) error {
	switch {
	case fb != nil && fb.Skipped:
		fmt.Println("nothing to wait for: the first build was skipped (--no-build)")
		return nil
	case fb != nil && fb.Triggered:
		return waitBuild(project, service, "", false, serviceAddWaitTimeout)
	case fb != nil:
		return &rolloutError{state: "build_failed", msg: "the first build did not start: " + fb.Error}
	}
	if err := waitRollout(project, []string{service}, []string{"production"}, serviceAddWaitTimeout); err != nil {
		return err
	}
	fmt.Println(rolloutDone(project, fmt.Sprintf("%s/%s (production) is serving", project, service)))
	return nil
}

type detectedRuntime struct {
	Runtime string `json:"runtime"`
	Port    int    `json:"port"`
	Reason  string `json:"reason"`
}

type githubRepoEntry struct {
	FullName       string `json:"fullName"`
	DefaultBranch  string `json:"defaultBranch"`
	InstallationID int64  `json:"installationId"`
}

// githubFullName extracts "owner/repo" from a github.com URL, or "" when
// the URL isn't a GitHub repo.
func githubFullName(repoURL string) string {
	u := strings.TrimSpace(repoURL)
	u = strings.TrimPrefix(u, "https://")
	u = strings.TrimPrefix(u, "http://")
	u = strings.TrimPrefix(u, "www.")
	var ok bool
	if u, ok = strings.CutPrefix(u, "github.com/"); !ok {
		if u, ok = strings.CutPrefix(u, "git@github.com:"); !ok {
			return ""
		}
	}
	u = strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git")
	parts := strings.Split(u, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// normalizeRepoSubpath maps the --path flag ("." default) onto the
// detect-runtime path shape: "" for the repo root, no leading "./" or "/".
func normalizeRepoSubpath(p string) string {
	p = strings.TrimSpace(p)
	if p == "." {
		return ""
	}
	p = strings.TrimPrefix(p, "./")
	return strings.Trim(p, "/")
}

func findGithubRepo(repos []githubRepoEntry, fullName string) (githubRepoEntry, bool) {
	for _, r := range repos {
		if strings.EqualFold(r.FullName, fullName) {
			return r, true
		}
	}
	return githubRepoEntry{}, false
}

// detectServiceRuntime asks the server to detect runtime + port the same
// way the web add-service flow does. repoURL/branch fall back to the
// project's default repo when empty.
func detectServiceRuntime(project, repoURL, branch, path, token string) (*detectedRuntime, error) {
	if strings.TrimSpace(repoURL) == "" || branch == "" {
		resp, err := api.GetProject(project)
		if err := checkRespErr(resp, err); err != nil {
			return nil, fmt.Errorf("read project: %w", err)
		}
		var pr struct {
			Project struct {
				Spec struct {
					DefaultRepo struct {
						URL           string `json:"url"`
						DefaultBranch string `json:"defaultBranch"`
					} `json:"defaultRepo"`
				} `json:"spec"`
			} `json:"project"`
		}
		_ = json.Unmarshal(resp.Body(), &pr)
		if strings.TrimSpace(repoURL) == "" {
			repoURL = pr.Project.Spec.DefaultRepo.URL
			if branch == "" {
				branch = pr.Project.Spec.DefaultRepo.DefaultBranch
			}
		}
	}
	det, appErr := detectRuntimeViaApp(repoURL, branch, path)
	if appErr == nil {
		return det, nil
	}
	// No GitHub App, or it can't see this repo: ask the server to read the
	// repo directly (public, or private with --repo-token).
	if det, err := detectRuntimeByURL(repoURL, branch, path, token); err == nil {
		return det, nil
	} else if strings.TrimSpace(token) != "" || githubFullName(repoURL) == "" {
		return nil, err
	}
	return nil, appErr
}

// detectRuntimeByURL uses POST /api/repos/inspect, which needs no GitHub App.
func detectRuntimeByURL(repoURL, branch, path, token string) (*detectedRuntime, error) {
	if strings.TrimSpace(repoURL) == "" {
		return nil, fmt.Errorf("no repo URL to inspect")
	}
	body, _ := json.Marshal(map[string]string{
		"url": repoURL, "branch": branch, "path": normalizeRepoSubpath(path), "token": token,
	})
	resp, err := api.RawPost("/api/repos/inspect", body, "application/json")
	if err := checkRespErr(resp, err); err != nil {
		return nil, err
	}
	var out struct {
		Runtime     *detectedRuntime `json:"runtime"`
		RuntimeNote string           `json:"runtimeNote"`
	}
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("unexpected repo inspect response")
	}
	if out.Runtime == nil || out.Runtime.Runtime == "" {
		if out.RuntimeNote != "" {
			return nil, fmt.Errorf("%s", out.RuntimeNote)
		}
		return nil, fmt.Errorf("the server could not detect a runtime")
	}
	return out.Runtime, nil
}

// detectRuntimeViaApp is the GitHub App path: the same detection the web
// repo picker uses.
func detectRuntimeViaApp(repoURL, branch, path string) (*detectedRuntime, error) {
	full := githubFullName(repoURL)
	if full == "" {
		return nil, fmt.Errorf("not a GitHub repo")
	}
	resp, err := api.RawGet("/api/github/repos")
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("list GitHub repos: %w", err)
	}
	var repos []githubRepoEntry
	if err := json.Unmarshal(resp.Body(), &repos); err != nil {
		return nil, fmt.Errorf("decode GitHub repos: %w", err)
	}
	repo, ok := findGithubRepo(repos, full)
	if !ok {
		return nil, fmt.Errorf("the GitHub App can't see %s", full)
	}
	if branch == "" {
		branch = repo.DefaultBranch
	}
	owner, name, _ := strings.Cut(repo.FullName, "/")
	body, _ := json.Marshal(map[string]any{
		"installationId": repo.InstallationID,
		"owner":          owner,
		"repo":           name,
		"branch":         branch,
		"path":           normalizeRepoSubpath(path),
	})
	resp, err = api.RawPost("/api/github/detect-runtime", body, "application/json")
	if err := checkRespErr(resp, err); err != nil {
		return nil, err
	}
	var out detectedRuntime
	if err := json.Unmarshal(resp.Body(), &out); err != nil || out.Runtime == "" {
		return nil, fmt.Errorf("unexpected detect-runtime response")
	}
	return &out, nil
}

// serviceFirstBuild mirrors the create-service response's optional
// firstBuild block. Absent when there was nothing to build.
type serviceFirstBuild struct {
	Triggered bool   `json:"triggered"`
	Skipped   bool   `json:"skipped"`
	Error     string `json:"error"`
}

// serviceAddedSummary is the output of `service add`. The server's
// firstBuild carries no build id; build wait without one waits on the
// newest unfinished build.
func serviceAddedSummary(project, service, host string, fb *serviceFirstBuild) string {
	var b strings.Builder
	fmt.Fprintf(&b, "service %s/%s added\n", project, service)
	if host != "" {
		fmt.Fprintf(&b, "host: %s\n", host)
	}
	switch {
	case fb == nil:
	case fb.Skipped:
		fmt.Fprintf(&b, "first build skipped (--no-build). Deploy with: kuso build trigger %s %s\n", project, service)
	case fb.Triggered:
		fmt.Fprintf(&b, "first build started. Wait until it serves with: kuso build wait %s %s\n", project, service)
	default:
		msg := fb.Error
		if msg == "" {
			msg = "no reason given"
		}
		fmt.Fprintf(&b, "first build did not start: %s\n", msg)
		fmt.Fprintf(&b, "retry with: kuso build trigger %s %s\n", project, service)
	}
	return b.String()
}

var serviceAddCmd = &cobra.Command{
	Use:   "add <project> <name>",
	Short: "Add a service to a project (creates production env automatically)",
	Args:  cobra.ExactArgs(2),
	Example: `  kuso project service add beacon api --port 8080
  kuso project service add beacon web --path apps/web --port 3000
  # Multi-repo project: build this service from its own repo:
  kuso project service add beacon api --repo https://github.com/acme/api --branch develop
  # Force a Dockerfile build instead of auto-detection:
  kuso service add beacon api --runtime dockerfile --port 8080
  # Run migrations before each deploy, with a postgres snapshot first:
  kuso service add beacon api --release-cmd 'npx prisma migrate deploy' --snapshot-before-deploy=on
  # Static site with build-time config:
  kuso service add beacon web --runtime static --static-build-cmd 'npm run build' --static-output-dir dist \
    --build-arg NODE_ENV=production --public-env NEXT_PUBLIC_API_URL
  # A process that serves no port, from a registry image:
  kuso service add beacon jobs --runtime worker --image-repo ghcr.io/acme/jobs --command 'node worker.js'`,
	RunE: runServiceAdd,
}

// Top-level alias commands. Cobra requires distinct *cobra.Command per
// parent (it sets cmd.parent on AddCommand), so we mirror the few
// service subcommands as thin shells that share runE closures + flag
// vars with the project-scoped originals.
var serviceAddTopCmd = &cobra.Command{
	Use:   "add <project> <name>",
	Short: "Add a service to a project (alias for `kuso project service add`)",
	Args:  cobra.ExactArgs(2),
	RunE:  runServiceAdd,
}

var serviceDeleteYes, serviceDeleteWithEnvs bool

var serviceDeleteCmd = &cobra.Command{
	Use:     "delete <project> <name>",
	Aliases: []string{"rm"},
	Short:   "Delete a service",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, name := args[0], stripPrefix(args[1], args[0]+"-")
		copies, all, err := envCopiesOf(project)
		if err != nil && !serviceDeleteWithEnvs {
			return fmt.Errorf("delete service: nothing was deleted: couldn't check for copies of %s in other environments: %w", name, err)
		}
		if !slices.Contains(all, name) {
			name = args[1]
		}
		var envs []envCopy
		for _, c := range copies {
			if c.base == name {
				envs = append(envs, c)
			}
		}
		sort.Slice(envs, func(i, j int) bool { return envs[i].group < envs[j].group })
		groups := make([]string, len(envs))
		for i, e := range envs {
			groups[i] = e.group
		}
		// A refusal answers with what would go too, not with the service list
		// read to find that out.
		jsonResult = map[string]any{"environments": groups}
		prompt := fmt.Sprintf("Delete service %s/%s?", project, name)
		if c, ok := copies[name]; ok {
			prompt = fmt.Sprintf("Delete the %s environment of %s/%s?", c.group, project, c.base)
		}
		if len(envs) > 0 {
			if !serviceDeleteWithEnvs {
				return fmt.Errorf("deleting %s also deletes it from the %s %s, with that environment's databases when no other service is left in it; add --with-environments to do that",
					name, envCopyGroups(envs), envWord(len(envs)))
			}
			prompt = fmt.Sprintf("Delete service %s/%s and its %s %s? An environment left without services loses its databases too.", project, name, envCopyGroups(envs), envWord(len(envs)))
		}
		if err := confirmDestructive(serviceDeleteYes, prompt); err != nil {
			return err
		}
		jsonResult = nil
		resp, err := api.DeleteService(project, args[1], serviceDeleteWithEnvs)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete service: %w", err)
		}
		if c, ok := copies[name]; ok {
			fmt.Printf("deleted the %s environment of %s/%s\n", c.group, project, c.base)
			return nil
		}
		if len(envs) > 0 {
			fmt.Printf("service %s/%s and its %s %s deleted\n", project, name, envCopyGroups(envs), envWord(len(envs)))
			return nil
		}
		fmt.Printf("service %s/%s deleted\n", project, name)
		return nil
	},
}

// ---------------- project service rename ----------------

var serviceRenameYes bool

var serviceRenameCmd = &cobra.Command{
	Use:   "rename <project> <old> <new>",
	Short: "Rename a service (clone-then-delete; brief downtime)",
	Long: `Rename a service. Implemented as clone-then-delete because kube
resource names are immutable, so the operation has real cost:

  - the new KusoService + KusoEnvironment CRs come up first, the old
    ones come down second; production traffic to the old hostname
    returns 503 for the seconds in between
  - variables of the project's other services and environments that hold
    this one's address (e.g. ${{api.URL}}) are pointed at the new one,
    which restarts their pods; the command lists them
  - values stored as secrets are not rewritten: the ones still holding
    the old address are listed, set those again
  - an address baked into an image at build time needs a rebuild
  - the service's copies in other environments (staging) go with it; they
    keep their own names and addresses
  - a deploy hook moves too, but its URL changes: paste the new one
  - it waits for no build: while one runs, the rename is refused
  - build history, logs, errors, requests and usage follow to the new name,
    and you can still roll back to builds from before
  - preview envs are dropped (they regenerate on the next PR event)`,
	Example: `  kuso project service rename beacon api web
  kuso project service rename beacon worker queue --yes`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, oldName, newName := args[0], args[1], args[2]
		if oldName == newName {
			return fmt.Errorf("old and new names are the same")
		}
		if err := confirmDestructive(serviceRenameYes,
			fmt.Sprintf("Rename %s/%s → %s/%s? This causes brief downtime.",
				project, oldName, project, newName)); err != nil {
			return err
		}
		resp, err := api.RenameService(project, oldName, newName)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("rename service: %w", err)
		}
		fmt.Printf("service renamed: %s/%s → %s/%s\n", project, oldName, project, newName)
		var out struct {
			References renameReferences `json:"references"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		printRenameReferences(os.Stdout, out.References)
		if slices.ContainsFunc(out.References.Remaining, func(r renameReference) bool { return r.Kind == "deploy hook" }) {
			fmt.Printf("the deploy hook has a new URL: kuso project service deploy-hook %s %s\n", project, newName)
		}
		return nil
	},
}

type renameReferences struct {
	Updated   []renameReference `json:"updated"`
	Remaining []renameReference `json:"remaining"`
}

type renameReference struct {
	Kind string   `json:"kind"`
	Name string   `json:"name"`
	Vars []string `json:"vars"`
}

func printRenameReferences(w io.Writer, refs renameReferences) {
	list := func(title string, in []renameReference) {
		if len(in) == 0 {
			return
		}
		fmt.Fprintln(w, title)
		for _, r := range in {
			fmt.Fprintf(w, "  %s %s: %s\n", r.Kind, r.Name, strings.Join(r.Vars, ", "))
		}
	}
	list("now use the new address:", refs.Updated)
	list("still hold the old address (set these again):", refs.Remaining)
}

// ---------------- project service set ----------------

var (
	serviceSetDisplayName        string
	serviceSetPort               int32
	serviceSetRuntime            string
	serviceSetDomains            string // comma- or newline-separated host list
	serviceSetInternal           string // "on" | "off" | "" (leave alone)
	serviceSetPrivateEgress      string // "on" | "off" | "" (leave alone)
	serviceSetTCPLiveness        string // "on" | "off" | "" (leave alone)
	serviceSetPlatformAPIEgress  string // "on" | "off" | "" (leave alone)
	serviceSetWaitForCI          string // "on" | "off" | "" (leave alone)
	serviceSetStrictBuildSecrets string // "on" | "off" | "" (leave alone)
	serviceSetAutoDeploy         string // "on" | "off" | "" (leave alone)
	serviceSetMinReplicas        int
	serviceSetMaxReplicas        int
	serviceSetScaleUpWindow      int
	serviceSetScaleUpPods        int
	serviceSetScaleUpPercent     int
	serviceSetScaleDownWindow    int
	// Shared by `service set` and `project update`: the two commands
	// never run in one process.
	limitMaxConcurrent         int
	limitRate                  int
	limitBurst                 int
	serviceSetPath             string   // monorepo subpath (relative to repo root)
	serviceSetBranch           string   // git branch override
	serviceSetRepo             string   // new source repo URL (re-point the service)
	serviceSetProvider         string   // "github" | "gitlab" | "" (infer from URL)
	serviceSetGitlabToken      string   // GitLab clone credential (write-only)
	serviceSetGitlabTokenStdin bool     // read the GitLab token from stdin instead of the flag
	repoToken                  string   // repo clone token: GitLab token or GitHub PAT (write-only); shared by add + set
	repoTokenStdin             bool     // read the repo token from stdin instead of the flag
	serviceSetCapAdd           []string // Linux capabilities to add back (e.g. SETUID,SETGID)
	serviceSetAllowPrivEsc     string   // "on" | "off" | "" (leave alone)
	serviceSetUserNamespace    string   // "on" | "off" | "default"
)

// currentSecurityContext decodes a GET service body's spec.securityContext
// into the patch shape, so every field the server returns is sent back.
func currentSecurityContext(body []byte) (*kusoApi.PatchSecurityContextRequest, error) {
	var wire struct {
		Spec struct {
			SecurityContext *kusoApi.PatchSecurityContextRequest `json:"securityContext"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("decode current service: %w", err)
	}
	if wire.Spec.SecurityContext == nil {
		return &kusoApi.PatchSecurityContextRequest{}, nil
	}
	return wire.Spec.SecurityContext, nil
}

// parseUserNamespaceFlag maps --user-namespace to spec.securityContext.hostUsers:
// on runs the pods in a user namespace (hostUsers false); off and default
// both clear the field, which is kuso's default of no user namespace.
func parseUserNamespaceFlag(v string) (*bool, error) {
	switch v {
	case "on", "true", "yes":
		return kusoApi.BoolPtr(false), nil
	case "off", "false", "no", "default":
		return nil, nil
	}
	return nil, fmt.Errorf("--user-namespace must be on|off|default (got %q)", v)
}

// addRepoTokenFlags registers --repo-token / --repo-token-stdin, read by
// resolveRepoToken.
func addRepoTokenFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&repoToken, "repo-token", "", "access token for a private repo (GitHub personal access token, GitLab deploy/project/personal token); stored server-side as a Secret, never returned. Or set KUSO_REPO_TOKEN")
	cmd.Flags().BoolVar(&repoTokenStdin, "repo-token-stdin", false, "read the repo token from stdin instead of --repo-token (keeps it out of shell history)")
}

// resolveRepoToken returns the repo clone token the user supplied (a
// GitLab token or a GitHub personal access token), preferring an explicit
// flag, then stdin, then the KUSO_REPO_TOKEN / KUSO_GITLAB_TOKEN env vars.
// It returns "" when none is present — the caller then leaves any
// server-stored token untouched. The value is never printed. The
// --gitlab-token* flags are the older spelling of --repo-token*.
func resolveRepoToken(cmd *cobra.Command) (string, error) {
	changed := func(name string) bool { return cmd.Flags().Lookup(name) != nil && cmd.Flags().Changed(name) }
	fromStdin := (changed("repo-token-stdin") && repoTokenStdin) || (changed("gitlab-token-stdin") && serviceSetGitlabTokenStdin)
	if fromStdin {
		if changed("repo-token") || changed("gitlab-token") {
			return "", fmt.Errorf("--repo-token and --repo-token-stdin are mutually exclusive")
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read repo token from stdin: %w", err)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			return "", fmt.Errorf("--repo-token-stdin set but stdin was empty")
		}
		return tok, nil
	}
	if changed("repo-token") {
		return strings.TrimSpace(repoToken), nil
	}
	if changed("gitlab-token") {
		return strings.TrimSpace(serviceSetGitlabToken), nil
	}
	for _, name := range []string{"KUSO_REPO_TOKEN", "KUSO_GITLAB_TOKEN"} {
		if env := strings.TrimSpace(os.Getenv(name)); env != "" {
			return env, nil
		}
	}
	return "", nil
}

var serviceSetCmd = &cobra.Command{
	Use:   "set <project> <service>",
	Short: "Edit a service's spec (display name / port / runtime / domains / visibility)",
	Long: `Patch fields on an existing service. Only the flags you pass are
changed; everything else is left as-is. Mirrors the UI's
Settings → Source / Networking flow.

  --display-name "Todo API"     # canvas + overlay label
  --port 8080                   # container port
  --runtime nixpacks            # build runtime
  --domains api.example.com,alt.example.com  # custom domains (replaces list)
  --internal=on                 # skip public Ingress (in-cluster only)
  --internal=off                # re-expose publicly
  --private-egress=on           # deny public internet egress
  --private-egress=off          # allow public internet egress
  --platform-api-egress=on      # allow calling the kuso API (http://kuso-server) from pods
  --platform-api-egress=off     # revoke kuso API access (the default)
  --wait-for-ci=on              # hold push/PR builds until GitHub checks / GitLab jobs pass
  --wait-for-ci=off             # build immediately on push (the default)
  --cap-add SETUID --cap-add SETGID   # add back Linux capabilities (repeatable)
  --allow-privilege-escalation=on     # allow a process to gain more privs than its parent
  --allow-privilege-escalation=off    # disallow (kuso's hardened default)
  --user-namespace=on                 # run pods in a user namespace (container root != host root)
  --user-namespace=default            # no user namespace (kuso's default)
  --watch-paths 'apps/web/**,packages/**'  # push builds only when these change ('' = default)
  --image-pull-secret ghcr.io   # pull a runtime=image service with a 'kuso registry login' credential ('' clears)
  --repo https://gitlab.com/acme/api.git  # re-point the service at a new source repo
  --provider gitlab             # VCS provider (optional; inferred from the URL)
  --repo-token <token>          # private-repo access token (stored as a Secret, never returned)
  --size medium                 # apply a pod-size preset's requests/limits (none clears)
  --memory-limit 1536Mi         # set one quantity, keeping the rest
  --memory-request 256Mi --cpu-request 100m
  --target-cpu 70               # autoscaler CPU target (% of request, may be above 100)
  --command ./worker            # replace the run argv ('' clears)
  --dockerfile Dockerfile.prod  # Dockerfile name relative to the repo path
  --release-cmd 'npm run migrate' --release-timeout 300   # pre-deploy hook
  --release-clear               # remove the release hook
  --snapshot-before-deploy=on   # back up subscribed postgres before the hook
  --previews=off                # never build PR previews for this service
  --build-arg NODE_ENV=production --build-arg API=https://x  # replaces ALL build args
  --build-args-clear
  --public-env NEXT_PUBLIC_API_URL   # bake a placeholder, fill it at pod start
  --public-env-clear
  --static-build-cmd 'npm run build' --static-output-dir dist   # runtime=static
  --image-repo ghcr.io/acme/app --image-tag v2                 # runtime=image
  --env staging --image-tag v2                                 # runtime=image, that environment only
  --healthcheck-path /healthz --healthcheck-period 10          # HTTP health check ('' = TCP check)

Volumes and node placement have their own commands:
'kuso service volume' and 'kuso service placement'.

--repo-token is how a private repo builds with no GitHub App: a GitHub
personal access token (fine-grained, Contents: read) or a GitLab deploy /
project-access / personal token. The server stores it in a per-service
Secret and never returns it. Supply it via --repo-token, on stdin with
--repo-token-stdin, or the KUSO_REPO_TOKEN env var. It is never echoed.
--gitlab-token / --gitlab-token-stdin / KUSO_GITLAB_TOKEN still work.`,
	Example: `  kuso project service set demo kuso-demo-todo-web --display-name "Todo Web"
  kuso project service set demo kuso-demo-todo-api --port 8080
  kuso project service set demo worker --internal=on
  kuso project service set demo kuso-demo-todo-web --domains todo.example.com
  kuso project service set demo api --repo https://gitlab.com/acme/api.git --repo-token glpat-xxxx
  kuso project service set demo api --repo https://github.com/acme/private.git --repo-token github_pat_xxxx
  printf %s "$TOKEN" | kuso project service set demo api --provider gitlab --repo-token-stdin
  kuso service set demo api --release-cmd './bin/migrate' --snapshot-before-deploy=on
  kuso service set demo web --runtime static --static-build-cmd 'npm run build' --static-output-dir dist
  kuso service set demo app --image-tag v1.4.2`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := splitImageFlags(&serviceSetImageRepo, &serviceSetImageTag); err != nil {
			return err
		}
		// A copy has one environment, so --env on it means the whole copy
		// unless an image is being set.
		if cmd.Flags().Changed("env") && (envCopyTarget == nil || serviceSetImageTag != "" || serviceSetImageRepo != "") {
			return setEnvImage(cmd, args[0], args[1], serviceSetEnv)
		}
		api.SkipImageCheck(serviceSkipImageCheck)
		req := kusoApi.PatchServiceRequest{}
		if cmd.Flags().Changed("display-name") {
			v := serviceSetDisplayName
			req.DisplayName = &v
		}
		if cmd.Flags().Changed("port") {
			v := serviceSetPort
			req.Port = &v
		}
		if cmd.Flags().Changed("runtime") {
			v := serviceSetRuntime
			req.Runtime = &v
		}
		if cmd.Flags().Changed("domains") {
			// Split on comma OR whitespace so the user can paste either
			// "a.com,b.com" or "a.com b.com" or a newline-separated
			// list. Empty entries are dropped.
			parts := strings.FieldsFunc(serviceSetDomains, func(r rune) bool {
				return r == ',' || r == ' ' || r == '\n' || r == '\t'
			})
			doms := make([]kusoApi.PatchServiceDomain, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				doms = append(doms, kusoApi.PatchServiceDomain{Host: p, TLS: true})
			}
			// Empty list = clear all custom domains; non-empty = replace.
			if len(doms) > 0 {
				resp, err := api.GetService(args[0], args[1])
				if err := checkRespErr(resp, err); err != nil {
					return fmt.Errorf("get service: %w", err)
				}
				var cur struct {
					Spec struct {
						Domains []kusoApi.PatchServiceDomain `json:"domains"`
					} `json:"spec"`
				}
				if err := json.Unmarshal(resp.Body(), &cur); err != nil {
					return fmt.Errorf("decode service: %w", err)
				}
				carryDomainRules(doms, cur.Spec.Domains)
			}
			req.Domains = &doms
		}
		if cmd.Flags().Changed("internal") {
			switch serviceSetInternal {
			case "on", "true", "yes":
				req.Internal = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.Internal = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--internal must be on|off (got %q)", serviceSetInternal)
			}
		}
		if cmd.Flags().Changed("tcp-liveness") {
			switch serviceSetTCPLiveness {
			case "on", "true", "yes":
				req.TCPLiveness = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.TCPLiveness = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--tcp-liveness must be on|off (got %q)", serviceSetTCPLiveness)
			}
		}
		if cmd.Flags().Changed("private-egress") {
			switch serviceSetPrivateEgress {
			case "on", "true", "yes":
				req.PrivateEgress = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.PrivateEgress = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--private-egress must be on|off (got %q)", serviceSetPrivateEgress)
			}
		}
		if cmd.Flags().Changed("platform-api-egress") {
			switch serviceSetPlatformAPIEgress {
			case "on", "true", "yes":
				req.PlatformAPIEgress = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.PlatformAPIEgress = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--platform-api-egress must be on|off (got %q)", serviceSetPlatformAPIEgress)
			}
		}
		if cmd.Flags().Changed("strict-build-secrets") {
			switch serviceSetStrictBuildSecrets {
			case "on", "true", "yes":
				req.StrictBuildSecrets = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.StrictBuildSecrets = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--strict-build-secrets must be on|off (got %q)", serviceSetStrictBuildSecrets)
			}
		}
		if cmd.Flags().Changed("wait-for-ci") {
			switch serviceSetWaitForCI {
			case "on", "true", "yes":
				req.WaitForCI = kusoApi.BoolPtr(true)
			case "off", "false", "no":
				req.WaitForCI = kusoApi.BoolPtr(false)
			default:
				return fmt.Errorf("--wait-for-ci must be on|off (got %q)", serviceSetWaitForCI)
			}
		}
		if cmd.Flags().Changed("auto-deploy") {
			switch serviceSetAutoDeploy {
			case "on", "true", "yes":
				req.AutoDeployPaused = kusoApi.BoolPtr(false)
			case "off", "false", "no":
				req.AutoDeployPaused = kusoApi.BoolPtr(true)
			default:
				return fmt.Errorf("--auto-deploy must be on|off (got %q)", serviceSetAutoDeploy)
			}
		}
		req.RequestLimits = requestLimitFlags(cmd)
		scaleFlags := []struct {
			name string
			val  int
			dst  func(*kusoApi.PatchScaleRequest) **int
		}{
			{"replicas", serviceSetMinReplicas, func(s *kusoApi.PatchScaleRequest) **int { return &s.Min }},
			{"max-replicas", serviceSetMaxReplicas, func(s *kusoApi.PatchScaleRequest) **int { return &s.Max }},
			{"scale-up-stabilization", serviceSetScaleUpWindow, func(s *kusoApi.PatchScaleRequest) **int { return &s.ScaleUpStabilizationSeconds }},
			{"scale-up-pods", serviceSetScaleUpPods, func(s *kusoApi.PatchScaleRequest) **int { return &s.ScaleUpPods }},
			{"scale-up-percent", serviceSetScaleUpPercent, func(s *kusoApi.PatchScaleRequest) **int { return &s.ScaleUpPercent }},
			{"scale-down-stabilization", serviceSetScaleDownWindow, func(s *kusoApi.PatchScaleRequest) **int { return &s.ScaleDownStabilizationSeconds }},
		}
		for _, f := range scaleFlags {
			if !cmd.Flags().Changed(f.name) {
				continue
			}
			if err := checkReplicasFlag(f.name, f.val); err != nil {
				return err
			}
			if req.Scale == nil {
				req.Scale = &kusoApi.PatchScaleRequest{}
			}
			v := f.val
			*f.dst(req.Scale) = &v
		}
		repoTouched := cmd.Flags().Changed("path") ||
			cmd.Flags().Changed("branch") ||
			cmd.Flags().Changed("repo") ||
			cmd.Flags().Changed("provider") ||
			cmd.Flags().Changed("gitlab-token") ||
			cmd.Flags().Changed("gitlab-token-stdin") ||
			cmd.Flags().Changed("repo-token") ||
			cmd.Flags().Changed("repo-token-stdin")
		if repoTouched {
			// Server-side semantic: PatchRepoRequest with empty URL
			// CLEARS the repo block entirely (intentional, for the
			// "this is the new source" use case). So changing just
			// path/branch/provider/token has to round-trip the existing
			// URL through a fetch-then-patch sequence — otherwise we'd
			// silently nuke the service's connection to its source repo.
			// The token is WRITE-ONLY (never returned on read), so it's
			// the one field we never round-trip: we only send it when the
			// user supplies one.
			cur, err := api.GetService(args[0], args[1])
			if err := checkRespErr(cur, err); err != nil {
				return fmt.Errorf("fetch current service spec: %w", err)
			}
			var curWire struct {
				Spec struct {
					Repo *struct {
						URL           string `json:"url"`
						DefaultBranch string `json:"defaultBranch"`
						Path          string `json:"path"`
						Provider      string `json:"provider"`
					} `json:"repo"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(cur.Body(), &curWire); err != nil {
				return fmt.Errorf("decode current service: %w", err)
			}
			rp := &kusoApi.PatchRepoRequest{}
			if curWire.Spec.Repo != nil {
				rp.URL = curWire.Spec.Repo.URL
				rp.Branch = curWire.Spec.Repo.DefaultBranch
				rp.Path = curWire.Spec.Repo.Path
				rp.Provider = curWire.Spec.Repo.Provider
			}
			// --repo re-points the service at a new source URL.
			if cmd.Flags().Changed("repo") {
				rp.URL = strings.TrimSpace(serviceSetRepo)
			}
			if rp.URL == "" {
				return fmt.Errorf("--path/--branch/--provider/--repo-token require a repo URL on the service; pass --repo <url> or use `kuso service add` to set one")
			}
			if cmd.Flags().Changed("path") {
				rp.Path = serviceSetPath
			}
			if cmd.Flags().Changed("branch") {
				rp.Branch = serviceSetBranch
			}
			if cmd.Flags().Changed("provider") {
				p := strings.ToLower(strings.TrimSpace(serviceSetProvider))
				if p != "github" && p != "gitlab" {
					return fmt.Errorf("--provider must be github|gitlab (got %q)", serviceSetProvider)
				}
				rp.Provider = p
			}
			// Repo clone token — write-only. Read it from --repo-token,
			// --repo-token-stdin, or the KUSO_REPO_TOKEN env var (in that
			// order of precedence). We never echo it back.
			token, err := resolveRepoToken(cmd)
			if err != nil {
				return err
			}
			if token != "" {
				rp.Token = token
			}
			req.Repo = rp
		}
		if cmd.Flags().Changed("cap-add") || cmd.Flags().Changed("allow-privilege-escalation") || cmd.Flags().Changed("user-namespace") {
			// Server-side semantic: a non-nil securityContext REPLACES the
			// whole block verbatim (no per-field merge server-side). So
			// changing one sub-field has to round-trip the others' current
			// values through a fetch-then-patch sequence — otherwise we'd
			// silently reset them to their zero value.
			cur, err := api.GetService(args[0], args[1])
			if err := checkRespErr(cur, err); err != nil {
				return fmt.Errorf("fetch current service spec: %w", err)
			}
			sc, err := currentSecurityContext(cur.Body())
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("user-namespace") {
				hu, err := parseUserNamespaceFlag(serviceSetUserNamespace)
				if err != nil {
					return err
				}
				sc.HostUsers = hu
			}
			if cmd.Flags().Changed("cap-add") {
				caps := make([]string, 0, len(serviceSetCapAdd))
				for _, c := range serviceSetCapAdd {
					c = strings.TrimSpace(c)
					if c != "" {
						caps = append(caps, c)
					}
				}
				sc.Capabilities = &kusoApi.PatchCapabilitiesRequest{Add: caps}
			}
			if cmd.Flags().Changed("allow-privilege-escalation") {
				switch serviceSetAllowPrivEsc {
				case "on", "true", "yes":
					sc.AllowPrivilegeEscalation = kusoApi.BoolPtr(true)
				case "off", "false", "no":
					sc.AllowPrivilegeEscalation = kusoApi.BoolPtr(false)
				default:
					return fmt.Errorf("--allow-privilege-escalation must be on|off (got %q)", serviceSetAllowPrivEsc)
				}
			}
			req.SecurityContext = sc
		}
		if cmd.Flags().Changed("watch-paths") {
			wp := parseWatchPathsFlag(serviceSetWatchPaths)
			req.WatchPaths = &wp
		}
		if cmd.Flags().Changed("image-pull-secret") {
			if cmd.Flags().Changed("image-repo") {
				// The service may not have an image yet; applyServiceSetFields
				// fills repository/tag and keeps this pull secret.
				ref := strings.TrimSpace(serviceSetImagePullSecret)
				req.Image = &kusoApi.PatchImageRequest{PullSecret: &ref}
			} else {
				cur, err := api.GetService(args[0], args[1])
				if err := checkRespErr(cur, err); err != nil {
					return fmt.Errorf("fetch current service spec: %w", err)
				}
				img, err := imagePullSecretPatch(cur.Body(), serviceSetImagePullSecret)
				if err != nil {
					return err
				}
				req.Image = img
			}
		}
		if err := applyServiceSetFields(cmd, &req, func() (*currentServiceSpec, error) {
			return fetchServiceSpec(args[0], args[1])
		}); err != nil {
			return err
		}
		res, err := serviceSetResources(cmd, args[0], args[1])
		if err != nil {
			return err
		}
		req.Resources = res
		if reflect.DeepEqual(req, kusoApi.PatchServiceRequest{}) {
			return fmt.Errorf("nothing to change: pass at least one setting flag (see 'kuso service set --help')")
		}
		if serviceSetDryRun {
			raw, err := json.Marshal(req)
			if err != nil {
				return err
			}
			return previewServiceChanges(args[0], args[1], kusoApi.ServiceChangesRequest{Patch: raw})
		}
		resp, err := api.PatchService(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("patch service: %w", imageCheckHint(err))
		}
		fmt.Printf("service %s/%s updated\n", args[0], args[1])
		if warn := resp.Header().Get("X-Kuso-Warning"); warn != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+warn)
		}
		if req.Command != nil && len(*req.Command) > 0 {
			fmt.Printf("  command: %s\n", shellArgv(*req.Command))
		}
		if req.Release != nil && !req.Release.Clear {
			fmt.Printf("  release hook: %s\n", shellArgv(req.Release.Command))
		}
		if req.Image != nil {
			for _, kept := range ownImageEnvs(args[0], args[1]) {
				fmt.Printf("  %s; 'kuso deploy image %s %s --env <env> --tag <tag>' changes it\n", kept, args[0], args[1])
			}
		}
		return nil
	},
}

// ---------------- project addon add ----------------

var (
	addonAddKind    string
	addonAddVersion string
	addonAddSize    string
	addonAddHA      bool
	addonAddTLS     string
	addonAddSync    string
	// addonAddStorageSize / addonAddDatabase mirror `addon update`.
	addonAddStorageSize string
	addonAddDatabase    string
	addonAddVariant     string
	addonAddPooler      bool
	addonAddPoolSize    int32
	addonAddLabels      []string
	addonAddNodes       []string
)

// supportedAddonKinds mirrors addons.SupportedKinds in server-go (the
// kinds the kusoaddon chart actually deploys).
var supportedAddonKinds = []string{
	"postgres", "redis", "valkey", "mongodb", "mysql", "rabbitmq", "s3",
	"mailpit", "nats", "meilisearch", "clickhouse", "redpanda",
}

// reservedAddonKinds are in the CRD enum but the chart only renders a
// "not implemented" marker for them, so `addon add` refuses them (the
// addon would deploy nothing). connect-external still accepts them:
// nothing is deployed for an external addon anyway.
var reservedAddonKinds = []string{"memcached", "elasticsearch", "kafka", "cockroachdb", "couchdb"}

var projectAddonCmd = &cobra.Command{
	Use:   "addon",
	Short: "Manage addons within a project",
}

var addonAddCmd = &cobra.Command{
	Use:   "add <project> <name>",
	Short: "Add an addon to a project",
	Long: `Add an addon (database, cache, queue, ...) to a project.

Its connection secret (DATABASE_URL, REDIS_URL, ...) is mounted into every
service that has no explicit addon subscription list, unless that would replace
variables a service already has (a second database). Otherwise, and on services
with a list, it needs a subscription:

  kuso project addon subscribe <project> <service> <addon>

After the add, the command prints which services mount it.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso project addon add beacon pg --kind postgres --version 16
  kuso project addon add beacon pg --kind postgres --tls require
  kuso project addon add beacon cache --kind redis --version 7 --size small
  kuso project addon add beacon pg --kind postgres --storage-size 20Gi --database beacon
  kuso project addon add beacon pg --kind postgres --pooler --pool-size 20
  kuso project addon add beacon pg --kind postgres --node worker-2`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if contains(reservedAddonKinds, addonAddKind) {
			return fmt.Errorf("--kind %s is reserved: kuso can't deploy it yet (connect an external one with `kuso project addon connect-external`); deployable kinds: %s", addonAddKind, strings.Join(supportedAddonKinds, ", "))
		}
		if !contains(supportedAddonKinds, addonAddKind) {
			return fmt.Errorf("--kind must be one of: %s", strings.Join(supportedAddonKinds, ", "))
		}
		if cmd.Flags().Changed("tls") {
			if err := validateAddonTLSFlag(addonAddTLS); err != nil {
				return err
			}
			if addonAddTLS == "require" && addonAddKind != "postgres" {
				return fmt.Errorf("--tls require is only supported with --kind postgres")
			}
		}
		if cmd.Flags().Changed("sync-replication") {
			if err := validateSyncReplicationFlag(addonAddSync); err != nil {
				return err
			}
			if addonAddSync != "off" && (addonAddKind != "postgres" || !addonAddHA) {
				return fmt.Errorf("--sync-replication needs --kind postgres --ha: without standbys there is nothing to wait for")
			}
		}
		// One-line HA reminder for fragile single-pod kinds; stderr so
		// scripts parsing stdout stay clean.
		if !addonAddHA {
			if note := addonHANote(addonAddKind); note != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), note)
			}
		}
		if (addonAddPooler || cmd.Flags().Changed("pool-size")) && addonAddKind != "postgres" {
			return fmt.Errorf("--pooler is only supported with --kind postgres")
		}
		if cmd.Flags().Changed("pool-size") && !addonAddPooler {
			return fmt.Errorf("--pool-size needs --pooler")
		}
		if addonAddVariant != "" && addonAddKind != "postgres" {
			return fmt.Errorf("--variant only supports --kind postgres")
		}
		if addonAddPoolSize < 0 {
			return fmt.Errorf("--pool-size must be >= 0 (0 = the default of 25)")
		}
		req := kusoApi.CreateAddonRequest{
			Name:    args[1],
			Kind:    addonAddKind,
			Version: addonAddVersion,
			Size:    addonAddSize,
			HA:      addonAddHA,
			TLS:     addonAddTLS,

			SyncReplication: addonAddSync,
			StorageSize:     addonAddStorageSize,
			Database:        addonAddDatabase,
			Variant:         addonAddVariant,
		}
		if addonAddPooler {
			req.Pooler = &kusoApi.AddonPoolerSpec{Enabled: true, PoolSize: addonAddPoolSize}
		}
		if len(addonAddLabels) > 0 || len(addonAddNodes) > 0 {
			labels, err := placementLabels(addonAddLabels)
			if err != nil {
				return err
			}
			req.Placement = &kusoApi.Placement{Labels: labels, Nodes: addonAddNodes}
		}
		resp, err := api.AddAddon(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("add addon: %w", err)
		}
		fmt.Printf("addon %s/%s (%s) added\n", args[0], args[1], addonAddKind)
		if warn := resp.Header().Get("X-Kuso-Warning"); warn != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+warn)
		}
		printAddonMounts(cmd.OutOrStdout(), args[0], strings.TrimPrefix(args[1], args[0]+"-"))
		return waitAddonIfAsked(args[0], args[1])
	},
}

// subscribableAddonsShape mirrors the GET
// /services/{service}/subscribed-addons response.
type subscribableAddonsShape struct {
	Subscribed []string `json:"subscribed"`
	Available  []string `json:"available"`
}

func readSubscribedAddons(project, service string) (*subscribableAddonsShape, error) {
	resp, err := api.GetSubscribedAddons(project, service)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("read subscribed addons: %w", err)
	}
	var out subscribableAddonsShape
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode subscribed addons: %w", err)
	}
	return &out, nil
}

var addonListCmd = &cobra.Command{
	Use:   "list <project> [service]",
	Short: "List a project's addons, or which ones a service is subscribed to",
	Long: `Show a service's addon subscriptions. Only subscribed addons have their
connection secret (DATABASE_URL, REDIS_URL, …) injected into the service's pods.

Without a service it lists the project's addons, as kuso get addons does.

Examples:
  kuso project addon list myproj
  kuso project addon list myproj web
  kuso project addon subscribe myproj web cache      # mount the redis addon's conn
  kuso project addon unsubscribe myproj web cache`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if len(args) == 1 {
			return getAddonsCmd.RunE(cmd, args)
		}
		sub, err := readSubscribedAddons(args[0], args[1])
		if err != nil {
			return err
		}
		if outputFormat == "json" {
			return jsonOut(sub)
		}
		subSet := map[string]bool{}
		for _, a := range sub.Subscribed {
			subSet[a] = true
		}
		all := append([]string{}, sub.Available...)
		sort.Strings(all)
		if len(all) == 0 {
			fmt.Printf("%s/%s: no project addons available to subscribe to\n", args[0], args[1])
			return nil
		}
		fmt.Printf("addons for %s/%s (✓ = subscribed, conn injected):\n", args[0], args[1])
		for _, a := range all {
			mark := " "
			if subSet[a] {
				mark = "✓"
			}
			fmt.Printf("  %s %s\n", mark, a)
		}
		return nil
	},
}

var addonSubscribeCmd = &cobra.Command{
	Use:   "subscribe <project> <service> <addon> [addon ...]",
	Short: "Subscribe a service to project addons (inject their connection secrets)",
	Args:  cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, add := args[0], args[1], args[2:]
		sub, err := readSubscribedAddons(project, service)
		if err != nil {
			return err
		}
		// A just-added addon can be a moment behind in the server's list.
		for i := 0; i < 3 && len(missingFrom(add, append(sub.Available, sub.Subscribed...))) > 0; i++ {
			pollSleep(time.Second)
			if sub, err = readSubscribedAddons(project, service); err != nil {
				return err
			}
		}
		if unknown := missingFrom(add, append(sub.Available, sub.Subscribed...)); len(unknown) > 0 {
			return fmt.Errorf("project %s has no addon %s (available: %s)", project, strings.Join(unknown, ", "), namesOrNone(sub.Available))
		}
		next, _, err := editSubscription(sub.Subscribed, func(cur []string) []string {
			return addMissing(cur, add)
		}, func(next, expected []string) (*resty.Response, error) {
			return api.SetSubscribedAddons(project, service, next, expected)
		}, func() ([]string, error) {
			sub, err := readSubscribedAddons(project, service)
			if err != nil {
				return nil, err
			}
			return sub.Subscribed, nil
		})
		if err != nil {
			return err
		}
		fmt.Printf("subscribed %s/%s — now subscribed to: %s\n", project, service, strings.Join(next, ", "))
		fmt.Fprintln(os.Stderr, "note: this rolls the service's pod(s) to mount the new connection secret(s).")
		return nil
	},
}

var addonUnsubscribeCmd = &cobra.Command{
	Use:   "unsubscribe <project> <service> <addon> [addon ...]",
	Short: "Unsubscribe a service from project addons (stop injecting their secrets)",
	Args:  cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, drop := args[0], args[1], args[2:]
		sub, err := readSubscribedAddons(project, service)
		if err != nil {
			return err
		}
		if unknown := missingFrom(drop, sub.Subscribed); len(unknown) > 0 {
			return fmt.Errorf("%s/%s is not subscribed to %s (subscribed to: %s)", project, service, strings.Join(unknown, ", "), namesOrNone(sub.Subscribed))
		}
		next, _, err := editSubscription(sub.Subscribed, func(cur []string) []string {
			return missingFrom(cur, drop)
		}, func(next, expected []string) (*resty.Response, error) {
			return api.SetSubscribedAddons(project, service, next, expected)
		}, func() ([]string, error) {
			sub, err := readSubscribedAddons(project, service)
			if err != nil {
				return nil, err
			}
			return sub.Subscribed, nil
		})
		if err != nil {
			return err
		}
		fmt.Printf("unsubscribed %s/%s — now subscribed to: %s\n", project, service,
			strings.Join(next, ", "))
		fmt.Fprintln(os.Stderr, "note: this rolls the service's pod(s).")
		return nil
	},
}

var (
	addonDeleteYes   bool
	addonDeletePurge bool
	addonDeleteForce bool
)

var addonDeleteCmd = &cobra.Command{
	Use:     "delete <project> <name>",
	Aliases: []string{"rm"},
	Short:   "Delete an addon (its data volume and credentials are kept unless --purge-data)",
	Long: `Delete an addon. By default its data volume and credentials are kept:
'kuso project addon reattach' brings the addon back over them, and adding a new
one under the same name is refused until they are removed. --purge-data
removes them too. It also works after an earlier plain delete, to clear
the data that delete kept. Purged data is gone for good.

An addon that variables still reference (${{ db.KEY }}) is not deleted; the
error names them. --force deletes it anyway: pods using those variables then
don't start.`,
	Example: `  kuso project addon delete shop db
  kuso project addon delete shop db --purge-data -y`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		prompt := fmt.Sprintf("Delete addon %s/%s? Its data volume is kept.", args[0], args[1])
		if addonDeletePurge {
			prompt = fmt.Sprintf("Delete addon %s/%s AND permanently erase its data?", args[0], args[1])
		}
		if err := confirmDestructive(addonDeleteYes, prompt); err != nil {
			return err
		}
		mounted := addonSubscribers(args[0], args[1])
		resp, err := api.DeleteAddonWith(args[0], args[1], addonDeletePurge, addonDeleteForce)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete addon: %w", err)
		}
		if len(mounted) > 0 {
			verb := "restarts"
			if len(mounted) > 1 {
				verb = "restart"
			}
			defer fmt.Printf("it was connected to %s, which %s without its variables; variables that reference it (${{ %s.KEY }}) stay set and need changing: kuso env list %s <service>\n",
				strings.Join(mounted, ", "), verb, args[1], args[0])
		}
		if addonDeletePurge {
			fmt.Printf("addon %s/%s deleted with its data\n", args[0], args[1])
			return nil
		}
		fmt.Printf("addon %s/%s deleted; its data was kept (bring it back with: kuso project addon reattach %s %s --confirm %s; erase it with: kuso project addon delete %s %s --purge-data)\n", args[0], args[1], args[0], args[1], args[1], args[0], args[1])
		return nil
	},
}

// addonSubscribers names the services that mount the addon. Best-effort.
func addonSubscribers(project, addon string) []string {
	resp, err := api.GetServices(project)
	if checkRespErr(resp, err) != nil {
		return nil
	}
	var items []map[string]any
	if json.Unmarshal(resp.Body(), &items) != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		svc := stripPrefix(resourceName(it), project+"-")
		if sub, err := readSubscribedAddons(project, svc); err == nil && contains(sub.Subscribed, addon) {
			out = append(out, svc)
		}
	}
	sort.Strings(out)
	return out
}

// ---------------- project addon connect-external / resync-external ----------------

var (
	addonExtKind   string
	addonExtSecret string
	addonExtKeys   []string
	addonExtCreds  []string
)

var addonConnectExternalCmd = &cobra.Command{
	Use:   "connect-external <project> <name>",
	Short: "Register an external (managed) datastore as an addon — mirrors an existing kube Secret as <name>-conn",
	Long: `connect-external lets a project use a database that kuso does NOT manage.

Instead of provisioning a StatefulSet, kuso copies the keys from an existing
kube Secret (containing DATABASE_URL / POSTGRES_PASSWORD / etc.) into the
addon's conn secret, so every service in the project can envFrom: it
exactly like a native addon.

Use this for managed Postgres (Hetzner Cloud / Neon / RDS / Supabase /
PlanetScale) or managed Redis (Upstash / ElastiCache).

Two ways to supply the credentials:

  --secret NAME   adopt a kube Secret that already exists, labelled
                  kuso.sislelabs.com/addon=<project>-<name>
  --set K=V       hand kuso the values and let it create the Secret

Use --set when you have a connection string and nothing else — there is no
other kuso verb that writes a namespace Secret, so --secret alone means
producing one out of band. Repeat --set per key; at minimum pass the kind's
connection URL (DATABASE_URL for postgres, REDIS_URL for redis, ...).

To front an external postgres with the addon's PgBouncer — worth it when the
provider caps connections — enable the pooler with an external backend after
creating it:

  kuso project addon pooler enable <p> <name> --external-backend=on \
    --host <provider-host> --port 5432 --pool-size 6

poolSize is PgBouncer's default_pool_size (backend connections per user/db).
Keep it below what the provider actually leaves you: PlanetScale's 25-slot
plan spends ~13 on its own roles, so 6 is safe there. 0 = the in-cluster
default of 25.

The pooler signs in with POSTGRES_USER and POSTGRES_PASSWORD, or with the login
in DATABASE_URL when those two are missing.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso project addon connect-external beacon pg --kind postgres --secret hetzner-pg-creds
  kuso project addon connect-external beacon pg --kind postgres --secret hetzner-pg-creds --key DATABASE_URL --key POSTGRES_HOST
  kuso project addon connect-external shop psdb --kind postgres \
    --set DATABASE_URL='postgres://user:pw@host.psdb.cloud:5432/db?sslmode=require' \
    --set POSTGRES_HOST=host.psdb.cloud --set POSTGRES_USER=user --set POSTGRES_PASSWORD=pw`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if !contains(supportedAddonKinds, addonExtKind) && !contains(reservedAddonKinds, addonExtKind) {
			return fmt.Errorf("--kind must be one of: %s, %s", strings.Join(supportedAddonKinds, ", "), strings.Join(reservedAddonKinds, ", "))
		}
		if addonExtSecret == "" && len(addonExtCreds) == 0 {
			return fmt.Errorf("pass --secret to adopt an existing Secret, or --set K=V to have kuso create one")
		}
		if addonExtSecret != "" && len(addonExtCreds) > 0 {
			return fmt.Errorf("--secret and --set are mutually exclusive: --secret adopts an existing Secret, --set creates one")
		}

		creds := map[string]string{}
		for _, kv := range addonExtCreds {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("--set %q is not KEY=VALUE", kv)
			}
			creds[k] = v
		}

		req := kusoApi.CreateAddonRequest{
			Name: args[1],
			Kind: addonExtKind,
		}
		if addonExtSecret != "" {
			req.External = &kusoApi.AddonExternalRequest{
				SecretName: addonExtSecret,
				SecretKeys: addonExtKeys,
			}
		} else {
			req.ExternalCredentials = creds
		}
		resp, err := api.AddAddon(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("connect external addon: %w", err)
		}
		if addonExtSecret != "" {
			fmt.Printf("addon %s/%s connected to existing secret %q\n", args[0], args[1], addonExtSecret)
		} else {
			fmt.Printf("addon %s/%s connected — created secret %q from %d key(s)\n",
				args[0], args[1], args[0]+"-"+args[1]+"-external", len(creds))
		}
		return nil
	},
}

var addonResyncCreds []string

var addonResyncExternalCmd = &cobra.Command{
	Use:   "resync-external <project> <name>",
	Short: "Re-mirror an external addon's source Secret into its <name>-conn; --set rotates credentials first",
	Long: `Re-mirror an external addon's credentials into its <name>-conn secret.

Plain (no flags): re-copies whatever the source Secret holds now. Use this
after you updated a Secret you own (one adopted with --secret).

--set KEY=VALUE: merge rotated values into the source Secret first, then
re-mirror. Only works on a Secret kuso created (connect-external --set); a
Secret you adopted is yours to edit. Keys not mentioned are kept, so a
password rotation is just the two keys that changed:

  kuso project addon resync-external shop psdb \
    --set DATABASE_URL='postgres://user:NEWPW@host/db?sslmode=require' \
    --set POSTGRES_PASSWORD=NEWPW

Running pods keep the old value until they restart; kuso rolls subscribed
services after the mirror updates.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		creds := map[string]string{}
		for _, kv := range addonResyncCreds {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("--set %q is not KEY=VALUE", kv)
			}
			creds[k] = v
		}
		var (
			resp *resty.Response
			err  error
		)
		if len(creds) > 0 {
			resp, err = api.ResyncExternalAddonWith(args[0], args[1], creds)
		} else {
			resp, err = api.ResyncExternalAddon(args[0], args[1])
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("resync: %w", err)
		}
		if len(creds) > 0 {
			fmt.Printf("addon %s/%s: %d credential key(s) rotated, conn secret refreshed\n", args[0], args[1], len(creds))
		} else {
			fmt.Printf("addon %s/%s conn secret refreshed\n", args[0], args[1])
		}
		return nil
	},
}

var addonPodsCmd = &cobra.Command{
	Use:   "pods <project> <name>",
	Short: "List the pods backing an addon and why any of them isn't serving",
	Long: `Show the pods an addon renders — the datastore itself and any sidecar
such as the PgBouncer pooler — with phase, readiness, restarts and, for a pod
that isn't serving, the scheduler's or kubelet's own reason.

Zero pods is a real answer: it means the chart rendered a workload that has
no running pod, which is exactly the state behind "the Service resolves but
refuses connections".`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.AddonPods(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("addon pods: %w", err)
		}
		var data struct {
			Namespace string `json:"namespace"`
			Pods      []struct {
				Name      string `json:"name"`
				Ready     bool   `json:"ready"`
				Phase     string `json:"phase"`
				Component string `json:"component"`
				Restarts  int32  `json:"restarts"`
				Message   string `json:"message"`
			} `json:"pods"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(data)
		}
		if len(data.Pods) == 0 {
			fmt.Printf("addon %s/%s: no pods — the chart rendered a workload nothing is running\n", args[0], args[1])
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"POD", "COMPONENT", "PHASE", "READY", "RESTARTS", "PROBLEM"})
		for _, p := range data.Pods {
			ready := "no"
			if p.Ready {
				ready = "yes"
			}
			t.Append([]string{p.Name, p.Component, p.Phase, ready, fmt.Sprint(p.Restarts), p.Message})
		}
		t.Render()
		return nil
	},
}

// ---------------- project addon connect-instance / resync-instance ----------------

var (
	addonInstName string
)

var addonConnectInstanceCmd = &cobra.Command{
	Use:   "connect-instance <project> <name>",
	Short: "Provision a per-project database on an instance-shared server (admin must register the server via instance secrets first)",
	Long: `connect-instance creates an isolated database for this project on a
shared database server registered cluster-wide.

Setup (admin, once):
  kuso instance-secret set INSTANCE_ADDON_<UPPER>_DSN_ADMIN \
    'postgres://admin:pw@shared-pg.kuso.svc:5432/postgres?sslmode=disable'

Then any project can:
  kuso project addon connect-instance beacon pg --instance pg --kind postgres

The kuso server creates DATABASE "<project>_<addon>" + a matching
role on the shared server, then writes the per-project DSN into
<name>-conn. Only postgres is supported.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if addonInstName == "" {
			return fmt.Errorf("--instance is required (the registered shared-addon name)")
		}
		req := kusoApi.CreateAddonRequest{
			Name:             args[1],
			Kind:             addonExtKind,
			UseInstanceAddon: addonInstName,
		}
		if req.Kind == "" {
			req.Kind = "postgres"
		}
		resp, err := api.AddAddon(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("connect instance addon: %w", err)
		}
		fmt.Printf("addon %s/%s provisioned on instance addon %q\n", args[0], args[1], addonInstName)
		return nil
	},
}

var addonResyncInstanceCmd = &cobra.Command{
	Use:   "resync-instance <project> <name>",
	Short: "Re-provision the per-project DB on a shared instance addon and rotate the password",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ResyncInstanceAddon(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("resync: %w", err)
		}
		fmt.Printf("addon %s/%s re-provisioned\n", args[0], args[1])
		return nil
	},
}

var addonRepairPasswordCmd = &cobra.Command{
	Use:   "repair-password <project> <name>",
	Short: "Put back an addon's lost Secrets and make its datastore accept them",
	Long: `Works for every addon kind. A Secret that was deleted is put back with the
values it had, from the addon's last deployment or its running pod. If nothing
has them any more, a datastore that can be told a new password gets one;
mongodb, and mysql without its root credential, can't, and the command says so.

A postgres, mysql or rabbitmq that no longer accepts the password in its conn
secret ("password authentication failed") is set to it inside the pod. If a
rotate-password was cut off half-way, it is finished instead (kuso also does
that on its own every minute). External and instance-shared addons get their
conn secret written anew.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RepairAddonPassword(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("repair: %w", err)
		}
		var out struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(resp.Body(), &out)
		if out.Message == "" {
			out.Message = "password resynced"
		}
		fmt.Printf("addon %s/%s: %s\n", args[0], args[1], out.Message)
		return nil
	},
}

var addonRotatePasswordYes bool

var addonRotatePasswordCmd = &cobra.Command{
	Use:   "rotate-password <project> <name>",
	Short: "Give a postgres/mysql addon's app user a new password",
	Long: `Sets a new password on the database user apps connect as, writes it into
<addon>-conn and restarts the pooler and every service that reads it. The old
password stops working for new connections at once; sessions already open
stay until they close. A sandbox already running keeps the old password;
create a new one. Supports native (non-HA) postgres and mysql. On a mysql
addon created before separate root credentials, root moves to the new
password too, since it shared the old one.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonRotatePasswordYes, fmt.Sprintf(
			"Rotate the password of %s/%s? The old one stops working at once and every service that reads it restarts.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.RotateAddonPassword(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("rotate: %w", err)
		}
		var out struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		fmt.Println(out.Message)
		return nil
	},
}

// ---------------- env subcommand ----------------

var projectEnvCmd = &cobra.Command{
	Use:              "env",
	Short:            "Old name for 'kuso environment' (still works)",
	PersistentPreRun: printNewEnvironmentCommand,
}

var envDeleteYes bool

var envDeleteCmd = &cobra.Command{
	Use:     "delete <project> <env>",
	Aliases: []string{"rm"},
	Short:   "Delete a preview environment (production cannot be deleted)",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(envDeleteYes,
			fmt.Sprintf("Delete preview env %s/%s?", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DeleteEnvironment(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete env: %w", err)
		}
		fmt.Printf("env %s/%s deleted\n", args[0], args[1])
		return nil
	},
}

// ---------------- helpers ----------------

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// confirmDestructive gates a destructive action. It returns nil to
// proceed, error to abort.
//
//   - skip (--yes) → proceed. This is the explicit, machine-safe opt-out.
//   - TTY, no --yes → prompt for y/N on stderr.
//   - non-TTY (CI, scripts, ssh, agents), no --yes → ABORT.
//
// The non-TTY branch fails CLOSED on purpose. A piped caller can't
// answer a prompt, so if we proceeded here `kuso project delete prod`
// in CI would run unattended with no confirmation at all — the exact
// context where an accidental invocation is least recoverable. Callers
// that genuinely mean it pass --yes. (Historically this branch returned
// nil and proceeded, which made --yes decorative in automation.)
func confirmDestructive(skip bool, prompt string) error {
	if skip {
		return nil
	}
	if !stdinIsTTYFn() {
		return fmt.Errorf("refusing to run a destructive action non-interactively without confirmation — re-run with --yes to proceed")
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", prompt)
	var ans string
	if _, err := fmt.Fscanln(os.Stdin, &ans); err != nil {
		return fmt.Errorf("aborted")
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("aborted")
	}
}

// confirmTypedName is confirmDestructive for irreversible data loss:
// the user must type name back instead of answering y.
func confirmTypedName(skip bool, name, prompt string) error {
	if skip {
		return nil
	}
	if !stdinIsTTYFn() {
		return fmt.Errorf("refusing to run a destructive action non-interactively without confirmation — re-run with --yes to proceed")
	}
	fmt.Fprintf(os.Stderr, "%s\nType %q to confirm: ", prompt, name)
	var ans string
	if _, err := fmt.Fscanln(os.Stdin, &ans); err != nil || strings.TrimSpace(ans) != name {
		return fmt.Errorf("aborted")
	}
	return nil
}

// stdinIsTTY reports whether stdin is connected to a real terminal so
// destructive commands don't force a prompt a piped caller can't
// answer.
//
// We use golang.org/x/term.IsTerminal rather than checking
// os.ModeCharDevice — on macOS /dev/null is a character device too, so
// the os.FileMode check would treat `< /dev/null` as a terminal and
// fire the prompt anyway, which is exactly the failure mode we are
// trying to prevent.
func stdinIsTTY() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

// stdinIsTTYFn is the seam confirmDestructive calls, overridable in
// tests so the TTY/non-TTY branches can be exercised without a real
// terminal.
var stdinIsTTYFn = stdinIsTTY

func init() {
	rootCmd.AddCommand(projectCmd)

	projectCmd.AddCommand(projectCreateCmd)
	projectCreateCmd.Flags().StringVar(&projectCreateRepo, "repo", "", "git repo URL; leave out for a project of image services")
	projectCreateCmd.Flags().Int64Var(&projectCreateInstallationID, "github-installation", 0, "GitHub App installation id (use 'kuso github installations' to list)")
	projectCreateCmd.Flags().StringVar(&projectCreateBranch, "branch", "main", "default branch")
	projectCreateCmd.Flags().StringVar(&projectCreateDomain, "domain", "", "base domain (services get <name>.<this>)")
	projectCreateCmd.Flags().BoolVar(&projectCreatePreviews, "previews", false, "enable PR-based preview environments")
	projectCreateCmd.Flags().StringVar(&projectCreateNamespace, "namespace", "", "execution namespace for this project's child resources (default: kuso-<name>)")

	projectCmd.AddCommand(projectDeleteCmd)
	projectDeleteCmd.Flags().BoolVar(&deleteNow, "now", false, "delete right away instead of keeping it in the recycle bin")
	projectDeleteCmd.Flags().BoolVarP(&projectDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	projectDeleteCmd.Flags().BoolVar(&projectDeletePurgeData, "purge-data", false, "also delete every addon PVC labeled with this project (default keeps PVCs)")
	projectCmd.AddCommand(projectUpdateCmd)
	projectUpdateCmd.Flags().StringVar(&projectUpdateDescription, "description", "", "new description")
	projectUpdateCmd.Flags().StringVar(&projectUpdateDomain, "domain", "", "new base domain")
	projectUpdateCmd.Flags().StringVar(&projectUpdateRepo, "repo", "", "new default repo URL")
	projectUpdateCmd.Flags().StringVar(&projectUpdateBranch, "branch", "", "new default branch")
	projectUpdateCmd.Flags().Int64Var(&projectUpdateInstallation, "github-installation", 0, "set the bound GitHub App installation id")
	projectUpdateCmd.Flags().BoolVar(&projectUpdateInstallReset, "github-installation-clear", false, "detach the project from any GitHub App installation")
	projectUpdateCmd.Flags().StringVar(&projectUpdatePreviews, "previews", "", "enable/disable preview envs (on|off)")
	projectUpdateCmd.Flags().IntVar(&projectUpdatePreviewsTTL, "previews-ttl", 0, "preview env TTL in days")
	projectUpdateCmd.Flags().StringVar(&projectUpdatePreviewsAuth, "previews-auth-secret", "", "Secret in the project namespace with htpasswd lines under key \"users\"; every PR preview then asks for those credentials (\"\" = public)")
	projectUpdateCmd.Flags().StringVar(&projectUpdatePreviewsDrafts, "previews-skip-drafts", "", "draft pull requests get no preview until marked ready for review (on|off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdatePreviewsLabel, "previews-require-label", "", "only pull requests with this label get a preview; adding the label deploys one (\"\" = no label gate)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateBranchEnvs, "branch-envs", "", "give every push to a branch matching this pattern its own preview environment, no pull request needed, e.g. 'agent/*' (\"\" = off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateBranchEnvsTTL, "branch-envs-ttl", "", "how long a branch environment lives after its last push (default 72h)")
	projectUpdateCmd.Flags().IntVar(&projectUpdateBranchEnvsMax, "branch-envs-max", 0, "most branch environments running at once (default 10)")
	projectUpdateCmd.Flags().IntVar(&projectUpdateReclaimDays, "previews-reclaim-days", 0, "remove previews and branch environments after this many days without a push, with a notice a day before (default 7, 0 = keep them)")
	projectUpdateCmd.Flags().StringVar(&projectUpdatePreviewsDomain, "previews-domain", "", "base domain for preview hosts, e.g. example.com (previews become <svc>-pr-N.<domain>); needs wildcard DNS for *.<domain>")
	projectUpdateCmd.Flags().StringVar(&projectUpdateAlwaysOn, "always-on", "", "force every service to never scale to zero (on|off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateDeps, "deps", "", "automated dependency bump PRs for the project's services (on|off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateDepsAutomerge, "deps-automerge", "", "which dependency bumps merge themselves once checks pass (minor|all|off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateIncidentMon, "incident-monitoring", "", "let the incident-response agent watch this project (on|off)")
	projectUpdateCmd.Flags().StringVar(&projectUpdateRepoPath, "repo-path", "", "default monorepo subpath new services build from, e.g. apps/api")
	projectUpdateCmd.Flags().BoolVar(&projectUpdateRepoClear, "repo-clear", false, "remove the project's default repo")
	addRequestLimitFlags(projectUpdateCmd, "platform default of 1000", "none")
	addConfigAsCodeFlags(projectUpdateCmd)
	projectCmd.AddCommand(projectDescribeCmd)
	projectDescribeCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")

	projectCmd.AddCommand(projectServiceCmd)
	projectServiceCmd.AddCommand(serviceAddCmd)
	serviceAddCmd.Flags().StringVar(&serviceAddPath, "path", ".", "monorepo subpath")
	serviceAddCmd.Flags().StringVar(&serviceAddRepo, "repo", "", "source repo URL for this service (default: the project's repo); set it here so the first build clones the right repo")
	addRepoTokenFlags(serviceAddCmd)
	serviceAddCmd.Flags().StringVar(&serviceAddBranch, "branch", "", "git branch this service builds (default: the project's default branch)")
	serviceAddCmd.Flags().StringVar(&serviceAddRuntime, "runtime", "", "nixpacks|dockerfile|static|worker|image (default: detected from the repo — Dockerfile → dockerfile, else nixpacks); worker runs a headless argv (no Service/Ingress); image deploys an existing registry image without building")
	serviceAddCmd.Flags().StringVar(&serviceAddDockerfile, "dockerfile", "", "Dockerfile filename relative to --path (runtime=dockerfile only; default \"Dockerfile\"), e.g. apps/web/Dockerfile.dev")
	serviceAddCmd.Flags().IntVar(&serviceAddPort, "port", 8080, "container port")
	serviceAddCmd.Flags().StringVar(&serviceAddImageRepo, "image-repo", "", "(runtime=image, or runtime=worker for a headless process) registry image, e.g. ghcr.io/owner/app")
	serviceAddCmd.Flags().StringVar(&serviceAddImageTag, "image-tag", "", "(runtime=image or worker) tag — defaults to 'latest' server-side")
	serviceAddCmd.Flags().StringVar(&serviceAddFromService, "from-service", "", "(runtime=worker) sibling service whose image to reuse, e.g. api")
	serviceAddCmd.Flags().StringArrayVar(&serviceAddCommand, "command", nil, "(runtime=worker) container command: one command line, or repeated once per argv word")
	serviceAddCmd.Flags().BoolVar(&serviceSkipImageCheck, "skip-image-check", false, "don't ask the registry whether the image exists")
	serviceAddCmd.Flags().IntVar(&serviceAddMinReplicas, "replicas", 0, "minimum replica count (HPA min). Defaults to 1; set 2+ for rolling-update gap-free + node-drain survival.")
	serviceAddCmd.Flags().BoolVar(&serviceAddNoBuild, "no-build", false, "create the service without starting its first build (set env vars first, then kuso build trigger)")
	serviceAddCmd.Flags().BoolVar(&serviceAddWait, "wait", false, "block until the first build is deployed and serving (an image service: until it serves); non-zero exit if it fails")
	serviceAddCmd.Flags().DurationVar(&serviceAddWaitTimeout, "wait-timeout", 30*time.Minute, "with --wait, how long to wait")
	serviceAddCmd.Flags().IntVar(&serviceAddMaxReplicas, "max-replicas", 0, "maximum replica count (HPA max). Defaults to 5, or --replicas value if higher.")
	addServiceAddFieldFlags(serviceAddCmd)
	projectServiceCmd.AddCommand(serviceDeleteCmd)
	serviceDeleteCmd.Flags().BoolVar(&deleteNow, "now", false, "delete right away instead of keeping it in the recycle bin")
	serviceDeleteCmd.Flags().BoolVarP(&serviceDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	serviceDeleteCmd.Flags().BoolVar(&serviceDeleteWithEnvs, "with-environments", false, "also delete the service from its other environments (staging and the like), with the databases of an environment that has no service left")
	projectServiceCmd.AddCommand(serviceRenameCmd)
	serviceRenameCmd.Flags().BoolVarP(&serviceRenameYes, "yes", "y", false, "skip the confirmation prompt")
	addRolloutWait(serviceSetCmd, "env")
	projectServiceCmd.AddCommand(serviceSetCmd)
	serviceSetCmd.Flags().StringVar(&serviceSetDisplayName, "display-name", "", "free-form label shown on the canvas + overlay header")
	serviceSetCmd.Flags().Int32Var(&serviceSetPort, "port", 8080, "container port")
	serviceSetCmd.Flags().StringVar(&serviceSetRuntime, "runtime", "", "build runtime (dockerfile|nixpacks|static|worker|image)")
	serviceSetCmd.Flags().StringVar(&serviceSetDomains, "domains", "", "comma- or space-separated custom domains (replaces list; empty clears)")
	serviceSetCmd.Flags().StringVar(&serviceSetInternal, "internal", "", "skip public Ingress (on|off)")
	serviceSetCmd.Flags().StringVar(&serviceSetPrivateEgress, "private-egress", "", "deny public internet egress (on|off)")
	serviceSetCmd.Flags().StringVar(&serviceSetTCPLiveness, "tcp-liveness", "", "default TCP liveness probe (on|off); rolls the pods. A process that serves no port should be --runtime worker instead (no port checks at all)")
	serviceSetCmd.Flags().StringVar(&serviceSetPlatformAPIEgress, "platform-api-egress", "", "allow pods to call the kuso API over in-cluster DNS (on|off)")
	serviceSetCmd.Flags().StringVar(&serviceSetWaitForCI, "wait-for-ci", "", "hold push/PR builds until the commit's GitHub checks or GitLab jobs pass (on|off)")
	serviceSetCmd.Flags().StringVar(&serviceSetStrictBuildSecrets, "strict-build-secrets", "", strictBuildSecretsHelp)
	serviceSetCmd.Flags().StringVar(&serviceSetAutoDeploy, "auto-deploy", "", "build on GitHub pushes (on|off); off pauses push deploys, manual deploys still work")
	serviceSetCmd.Flags().BoolVar(&serviceSkipImageCheck, "skip-image-check", false, "don't ask the registry whether the image exists")
	serviceSetCmd.Flags().IntVar(&serviceSetMinReplicas, "replicas", 0, "set minimum replica count (HPA min), at least 1 and not above the maximum; going from 1 to 2+ or back replaces every pod, since spreading across nodes turns on or off (with a minimum of 1, pods added by autoscaling only prefer different nodes)")
	serviceSetCmd.Flags().IntVar(&serviceSetMaxReplicas, "max-replicas", 0, "set maximum replica count (HPA max), at least 1")
	serviceSetCmd.Flags().IntVar(&serviceSetScaleUpWindow, "scale-up-stabilization", 0, "seconds the autoscaler waits before adding pods (0-3600, default 120; -1 resets)")
	serviceSetCmd.Flags().IntVar(&serviceSetScaleUpPods, "scale-up-pods", 0, "pods the autoscaler may add per 60s (1-100, default 1; 0 resets)")
	serviceSetCmd.Flags().IntVar(&serviceSetScaleUpPercent, "scale-up-percent", 0, "also allow adding this % of current pods per 60s, whichever is more (1-1000; 0 removes)")
	serviceSetCmd.Flags().IntVar(&serviceSetScaleDownWindow, "scale-down-stabilization", 0, "seconds the autoscaler waits before removing pods (0-3600, default 300; -1 resets)")
	addRequestLimitFlags(serviceSetCmd, "project default", "project default")
	serviceSetCmd.Flags().StringVar(&serviceSetPath, "path", "", "monorepo subpath relative to repo root (e.g. apps/api)")
	serviceSetCmd.Flags().StringVar(&serviceSetBranch, "branch", "", "git branch override (empty = follow project default)")
	serviceSetCmd.Flags().StringVar(&serviceSetRepo, "repo", "", "re-point the service at a new source repo URL (github or gitlab)")
	serviceSetCmd.Flags().StringVar(&serviceSetProvider, "provider", "", "VCS provider: github|gitlab (optional; inferred from the repo URL when unset)")
	serviceSetCmd.Flags().StringVar(&serviceSetGitlabToken, "gitlab-token", "", "GitLab clone credential (deploy/project-access/personal token); stored server-side as a Secret, never returned. Or set KUSO_GITLAB_TOKEN / use --gitlab-token-stdin")
	serviceSetCmd.Flags().BoolVar(&serviceSetGitlabTokenStdin, "gitlab-token-stdin", false, "read the GitLab clone token from stdin instead of --gitlab-token (avoids the token landing in shell history)")
	addRepoTokenFlags(serviceSetCmd)
	serviceSetCmd.Flags().StringSliceVar(&serviceSetCapAdd, "cap-add", nil, "Linux capability to add back, without CAP_ (repeatable, e.g. --cap-add SETUID --cap-add SETGID)")
	serviceSetCmd.Flags().StringVar(&serviceSetAllowPrivEsc, "allow-privilege-escalation", "", "allow a process to gain more privileges than its parent (on|off)")
	serviceSetCmd.Flags().StringVar(&serviceSetUserNamespace, "user-namespace", "", "run the pods in a Kubernetes user namespace, so container root is not host root (on|off|default); rolls every env")
	serviceSetCmd.Flags().StringVar(&serviceSetWatchPaths, "watch-paths", "", "comma-separated repo-root globs; pushes build only when a changed file matches ('' clears them: build on every push)")
	serviceSetCmd.Flags().StringVar(&serviceSetImagePullSecret, "image-pull-secret", "", "registry credential (host or secret name from 'kuso registry list') for runtime=image pulls; '' clears")
	addServiceSetFieldFlags(serviceSetCmd)

	projectCmd.AddCommand(projectAddonCmd)
	addAddonWait(addonAddCmd)
	projectAddonCmd.AddCommand(addonAddCmd)
	projectAddonCmd.AddCommand(addonListCmd)
	addRolloutWait(addonSubscribeCmd, "")
	projectAddonCmd.AddCommand(addonSubscribeCmd)
	addRolloutWait(addonUnsubscribeCmd, "")
	projectAddonCmd.AddCommand(addonUnsubscribeCmd)
	addonAddCmd.Flags().StringVar(&addonAddKind, "kind", "", "addon kind (required: "+strings.Join(supportedAddonKinds, ", ")+")")
	addonAddCmd.Flags().StringVar(&addonAddVersion, "version", "", "engine version (default: the newest kuso supports, e.g. postgres 18)")
	addonAddCmd.Flags().StringVar(&addonAddSize, "size", "", "tiny|small|medium|large (default: tiny for postgres, redis, valkey, nats, mailpit and meilisearch, the only kinds tiny allows; small for the rest)")
	addonAddCmd.Flags().BoolVar(&addonAddHA, "ha", false, "use clustered chart variant where supported")
	addonAddCmd.Flags().StringVar(&addonAddStorageSize, "storage-size", "", "PVC size, e.g. 20Gi (default from --size; growing it later needs a storage class that can expand)")
	addonAddCmd.Flags().StringVar(&addonAddVariant, "variant", "", "postgres only: standard|pgvector|postgis (extension preinstalled; postgis needs an amd64 node; can't change later)")
	addonAddCmd.Flags().StringVar(&addonAddDatabase, "database", "", "default database name")
	addonAddCmd.Flags().BoolVar(&addonAddPooler, "pooler", false, "put a PgBouncer pooler in front (postgres only; reach it via ${{ <addon>.POOLER_URL }})")
	addonAddCmd.Flags().Int32Var(&addonAddPoolSize, "pool-size", 0, "pooler default_pool_size (with --pooler; 0 = default 25)")
	addonAddCmd.Flags().StringArrayVar(&addonAddLabels, "label", nil, "only run on nodes with this label, as key=value (repeatable; all must match)")
	addonAddCmd.Flags().StringArrayVar(&addonAddNodes, "node", nil, "only run on this node (repeatable; any of them)")
	addonAddCmd.Flags().StringVar(&addonAddSync, "sync-replication", "", "HA postgres: off|preferred|required (commits wait for a standby)")
	addonAddCmd.Flags().StringVar(&addonAddTLS, "tls", "", "in-cluster wire TLS for postgres: disable|require (conn secret advertises the matching sslmode)")
	_ = addonAddCmd.MarkFlagRequired("kind")
	projectAddonCmd.AddCommand(addonDeleteCmd)
	addonDeleteCmd.Flags().BoolVar(&deleteNow, "now", false, "delete right away instead of keeping it in the recycle bin")
	addonDeleteCmd.Flags().BoolVarP(&addonDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	addonDeleteCmd.Flags().BoolVar(&addonDeleteForce, "force", false, "delete it although variables still reference it")
	addonDeleteCmd.Flags().BoolVar(&addonDeletePurge, "purge-data", false, "also erase the addon's data volume and credentials (irreversible)")

	projectAddonCmd.AddCommand(addonConnectExternalCmd)
	projectAddonCmd.AddCommand(addonPodsCmd)
	// Both already branch on outputFormat but never registered -o.
	addonPodsCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	addonListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	addonResyncExternalCmd.Flags().StringArrayVar(&addonResyncCreds, "set", nil, "KEY=VALUE credential to rotate before re-mirroring; repeat per key (kuso-created Secrets only)")
	addonConnectExternalCmd.Flags().StringVar(&addonExtKind, "kind", "", "addon kind (required: postgres, redis, ...)")
	addonConnectExternalCmd.Flags().StringVar(&addonExtSecret, "secret", "", "name of an existing kube Secret to mirror as the addon's conn secret; it must be labelled kuso.sislelabs.com/addon=<project>-<name> (or use --set)")
	addonConnectExternalCmd.Flags().StringSliceVar(&addonExtKeys, "key", nil, "optional key allowlist; repeat or comma-separate. Empty = mirror every key")
	addonConnectExternalCmd.Flags().StringArrayVar(&addonExtCreds, "set", nil, "KEY=VALUE credential for a Secret kuso creates; repeat per key. Must include the kind's connection URL (DATABASE_URL, REDIS_URL, ...)")
	_ = addonConnectExternalCmd.MarkFlagRequired("kind")
	// --secret is no longer required on its own: --set is the other way to
	// supply credentials. RunE enforces that exactly one of them is given.

	projectAddonCmd.AddCommand(addonResyncExternalCmd)

	projectAddonCmd.AddCommand(addonConnectInstanceCmd)
	addonConnectInstanceCmd.Flags().StringVar(&addonInstName, "instance", "", "name of the registered shared addon (required, matches INSTANCE_ADDON_<UPPER>_DSN_ADMIN)")
	addonConnectInstanceCmd.Flags().StringVar(&addonExtKind, "kind", "postgres", "addon kind (only postgres is supported)")
	_ = addonConnectInstanceCmd.MarkFlagRequired("instance")

	projectAddonCmd.AddCommand(addonResyncInstanceCmd)
	projectAddonCmd.AddCommand(addonRepairPasswordCmd, addonRotatePasswordCmd)
	addonRotatePasswordCmd.Flags().BoolVarP(&addonRotatePasswordYes, "yes", "y", false, "skip the confirmation prompt")

	projectCmd.AddCommand(projectEnvCmd)
	projectEnvCmd.AddCommand(envDeleteCmd)
	envDeleteCmd.Flags().BoolVar(&deleteNow, "now", false, "delete right away instead of keeping it in the recycle bin")
	envDeleteCmd.Flags().BoolVarP(&envDeleteYes, "yes", "y", false, "skip the confirmation prompt")

	// Top-level alias: `kuso service add <project> <name>` → same as
	// `kuso project service add`. Flag vars (serviceAddPath, ...) are
	// shared globals so the same flags work on both forms.
	rootCmd.AddCommand(serviceCmd)
	serviceCmd.AddCommand(serviceAddTopCmd)
	serviceAddTopCmd.Flags().StringVar(&serviceAddPath, "path", ".", "monorepo subpath")
	serviceAddTopCmd.Flags().StringVar(&serviceAddRepo, "repo", "", "source repo URL for this service (default: the project's repo); set it here so the first build clones the right repo")
	addRepoTokenFlags(serviceAddTopCmd)
	serviceAddTopCmd.Flags().StringVar(&serviceAddBranch, "branch", "", "git branch this service builds (default: the project's default branch)")
	serviceAddTopCmd.Flags().StringVar(&serviceAddRuntime, "runtime", "", "nixpacks|dockerfile|static|worker|image (default: detected from the repo — Dockerfile → dockerfile, else nixpacks); worker runs a headless argv (no Service/Ingress); image deploys an existing registry image without building")
	serviceAddTopCmd.Flags().StringVar(&serviceAddDockerfile, "dockerfile", "", "Dockerfile filename relative to --path (runtime=dockerfile only; default \"Dockerfile\"), e.g. apps/web/Dockerfile.dev")
	serviceAddTopCmd.Flags().IntVar(&serviceAddPort, "port", 8080, "container port")
	serviceAddTopCmd.Flags().StringVar(&serviceAddImageRepo, "image-repo", "", "(runtime=image, or runtime=worker for a headless process) registry image, e.g. ghcr.io/owner/app")
	serviceAddTopCmd.Flags().StringVar(&serviceAddImageTag, "image-tag", "", "(runtime=image or worker) tag — defaults to 'latest' server-side")
	serviceAddTopCmd.Flags().StringVar(&serviceAddFromService, "from-service", "", "(runtime=worker) sibling service whose image to reuse, e.g. api")
	serviceAddTopCmd.Flags().StringArrayVar(&serviceAddCommand, "command", nil, "(runtime=worker) container command: one command line, or repeated once per argv word")
	serviceAddTopCmd.Flags().BoolVar(&serviceSkipImageCheck, "skip-image-check", false, "don't ask the registry whether the image exists")
	serviceAddTopCmd.Flags().IntVar(&serviceAddMinReplicas, "replicas", 0, "minimum replica count (HPA min). Defaults to 1; set 2+ for rolling-update gap-free + node-drain survival.")
	serviceAddTopCmd.Flags().BoolVar(&serviceAddNoBuild, "no-build", false, "create the service without starting its first build (set env vars first, then kuso build trigger)")
	serviceAddTopCmd.Flags().BoolVar(&serviceAddWait, "wait", false, "block until the first build is deployed and serving (an image service: until it serves); non-zero exit if it fails")
	serviceAddTopCmd.Flags().DurationVar(&serviceAddWaitTimeout, "wait-timeout", 30*time.Minute, "with --wait, how long to wait")
	serviceAddTopCmd.Flags().IntVar(&serviceAddMaxReplicas, "max-replicas", 0, "maximum replica count (HPA max). Defaults to 5, or --replicas value if higher.")
	addServiceAddFieldFlags(serviceAddTopCmd)
	// Top-level alias `kuso service set` mirrors the long form. Cobra
	// commands can't have two parents, so we mint a fresh shell and
	// dispatch to the same RunE + share the flag vars (already
	// package-level globals).
	addRolloutWait(serviceSetTopCmd, "env")
	serviceCmd.AddCommand(serviceSetTopCmd)
	serviceSetTopCmd.Flags().StringVar(&serviceSetDisplayName, "display-name", "", "free-form label shown on the canvas + overlay header")
	serviceSetTopCmd.Flags().Int32Var(&serviceSetPort, "port", 8080, "container port")
	serviceSetTopCmd.Flags().StringVar(&serviceSetRuntime, "runtime", "", "build runtime (dockerfile|nixpacks|static|worker|image)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetDomains, "domains", "", "comma- or space-separated custom domains (replaces list; empty clears)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetInternal, "internal", "", "skip public Ingress (on|off)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetPrivateEgress, "private-egress", "", "deny public internet egress (on|off)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetTCPLiveness, "tcp-liveness", "", "default TCP liveness probe (on|off); rolls the pods. A process that serves no port should be --runtime worker instead (no port checks at all)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetPlatformAPIEgress, "platform-api-egress", "", "allow pods to call the kuso API over in-cluster DNS (on|off)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetWaitForCI, "wait-for-ci", "", "hold push/PR builds until the commit's GitHub checks or GitLab jobs pass (on|off)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetStrictBuildSecrets, "strict-build-secrets", "", strictBuildSecretsHelp)
	serviceSetTopCmd.Flags().StringVar(&serviceSetAutoDeploy, "auto-deploy", "", "build on GitHub pushes (on|off); off pauses push deploys, manual deploys still work")
	serviceSetTopCmd.Flags().BoolVar(&serviceSkipImageCheck, "skip-image-check", false, "don't ask the registry whether the image exists")
	serviceSetTopCmd.Flags().IntVar(&serviceSetMinReplicas, "replicas", 0, "set minimum replica count (HPA min), at least 1 and not above the maximum; going from 1 to 2+ or back replaces every pod, since spreading across nodes turns on or off (with a minimum of 1, pods added by autoscaling only prefer different nodes)")
	serviceSetTopCmd.Flags().IntVar(&serviceSetMaxReplicas, "max-replicas", 0, "set maximum replica count (HPA max), at least 1")
	serviceSetTopCmd.Flags().IntVar(&serviceSetScaleUpWindow, "scale-up-stabilization", 0, "seconds the autoscaler waits before adding pods (0-3600, default 120; -1 resets)")
	serviceSetTopCmd.Flags().IntVar(&serviceSetScaleUpPods, "scale-up-pods", 0, "pods the autoscaler may add per 60s (1-100, default 1; 0 resets)")
	serviceSetTopCmd.Flags().IntVar(&serviceSetScaleUpPercent, "scale-up-percent", 0, "also allow adding this % of current pods per 60s, whichever is more (1-1000; 0 removes)")
	serviceSetTopCmd.Flags().IntVar(&serviceSetScaleDownWindow, "scale-down-stabilization", 0, "seconds the autoscaler waits before removing pods (0-3600, default 300; -1 resets)")
	addRequestLimitFlags(serviceSetTopCmd, "project default", "project default")
	serviceSetTopCmd.Flags().StringVar(&serviceSetPath, "path", "", "monorepo subpath relative to repo root (e.g. apps/api)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetBranch, "branch", "", "git branch override (empty = follow project default)")
	addRepoTokenFlags(serviceSetTopCmd)
	// These two mirror the project-scoped `service set` above. They were
	// missing from the alias, so the SAME RunE silently never saw the
	// flags as Changed() — `kuso service set … --cap-add SETUID` was a
	// no-op via the short form while working via the long form. Both must
	// register every flag the shared RunE reads.
	serviceSetTopCmd.Flags().StringSliceVar(&serviceSetCapAdd, "cap-add", nil, "Linux capability to add back, without CAP_ (repeatable, e.g. --cap-add SETUID --cap-add SETGID)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetAllowPrivEsc, "allow-privilege-escalation", "", "allow a process to gain more privileges than its parent (on|off)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetUserNamespace, "user-namespace", "", "run the pods in a Kubernetes user namespace, so container root is not host root (on|off|default); rolls every env")
	serviceSetTopCmd.Flags().StringVar(&serviceSetWatchPaths, "watch-paths", "", "comma-separated repo-root globs; pushes build only when a changed file matches ('' clears them: build on every push)")
	serviceSetTopCmd.Flags().StringVar(&serviceSetImagePullSecret, "image-pull-secret", "", "registry credential (host or secret name from 'kuso registry list') for runtime=image pulls; '' clears")
	addServiceSetFieldFlags(serviceSetTopCmd)
}

// serviceSetTopCmd is the top-level `kuso service set` shell. Same
// RunE as serviceSetCmd because the long form (`kuso project service
// set`) and the short form should behave identically — defining the
// dispatcher once in a shared closure keeps that promise enforced
// instead of relying on us remembering to keep two RunE's in sync.
var serviceSetTopCmd = &cobra.Command{
	Use:   "set <project> <service>",
	Short: "Edit a service's spec (alias for `kuso project service set`)",
	Args:  cobra.ExactArgs(2),
	RunE:  func(cmd *cobra.Command, args []string) error { return serviceSetCmd.RunE(cmd, args) },
}

const strictBuildSecretsHelp = "Dockerfile builds: pass credential-bearing build env (URLs with a password, *_PASS, webhook URLs) only as BuildKit secrets, not build-args (on|off)"
