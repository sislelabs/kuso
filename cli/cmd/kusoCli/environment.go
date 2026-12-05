// Environment lifecycle: create/delete a KusoEnvironment for a
// service. Distinct from `kuso env` which manages env VARIABLES
// (KusoService.spec.envVars). The naming gap is real but the wire
// resources are different — env vars are settings on a service;
// environments are independent deploy targets that mirror it.
//
// Usage:
//   kuso environment add <project> <service> <env-name> --branch <branch> [--host <host>]
//   kuso environment delete <project> <env-name>     # alias: rm
//   kuso environment list <project>                  # same data as `kuso get envs`
//
// Top-level command is `environment` (no `env` alias because `env`
// already means env-vars). Also mirrored as `kuso project env add` for
// consistency with `kuso project service add`.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"time"

	"kuso/pkg/kusoApi"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	environmentAddBranch      string
	environmentAddHost        string
	environmentAddShareAddons bool
	environmentAddSeedFrom    string
	environmentAddAddons      []string
	environmentAddS3RW        bool
)

// runEnvironmentAdd is shared by both the top-level `kuso environment
// add` and the project-scoped `kuso project env add` aliases.
var runEnvironmentAdd = func(cmd *cobra.Command, args []string) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	branch := environmentAddBranch
	if branch == "" {
		var err error
		if branch, err = imageServiceBranch(args[0], args[1]); err != nil {
			return err
		}
	}
	req := kusoApi.CreateEnvRequest{
		Name:         args[2],
		Branch:       branch,
		HostOverride: environmentAddHost,
		ShareAddons:  environmentAddShareAddons,
		SeedFrom:     environmentAddSeedFrom,
		Addons:       environmentAddAddons,
		S3ReadWrite:  environmentAddS3RW,
	}
	resp, err := api.AddEnvironment(args[0], args[1], req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("add environment: %w", err)
	}
	var data map[string]any
	_ = json.Unmarshal(resp.Body(), &data)
	host := ""
	if spec, ok := data["spec"].(map[string]any); ok {
		if h, ok := spec["host"].(string); ok {
			host = h
		}
	}
	image := asString(mapAt(data, "spec")["runtime"]) == "image"
	what := "branch=" + branch
	if image {
		what = "runs an image"
	}
	if host == "" {
		fmt.Printf("environment %s-%s-%s added (%s)\n", args[0], args[1], args[2], what)
	} else {
		fmt.Printf("environment %s-%s-%s added (%s, host=%s)\n", args[0], args[1], args[2], what, host)
	}
	if ws, ok := data["warnings"].([]any); ok && len(ws) > 0 {
		fmt.Println("WARNING: this env starts with production's secret values:")
		for _, w := range ws {
			fmt.Printf("  %v\n", w)
		}
	}
	if environmentAddSeedFrom != "" && !environmentAddShareAddons {
		if err := seedEnvAfterAdd(args[0], args[2], environmentAddSeedFrom); err != nil {
			return err
		}
	}
	if image {
		fmt.Printf("it starts on production's image; for another tag: kuso deploy image %s %s --tag <tag> --env %s --wait\n", args[0], args[1], args[2])
		return nil
	}
	fmt.Printf("trigger the first build with: kuso build trigger %s %s --env %s\n", args[0], args[1], args[2])
	return nil
}

// imageServiceBranch is the branch an environment of an image service is
// created with when --branch is left out: it builds nothing, but the server
// still wants one, so it gets the repo's default (main when it has none).
func imageServiceBranch(project, service string) (string, error) {
	resp, err := api.GetService(project, service)
	if err := checkRespErr(resp, err); err != nil {
		return "", fmt.Errorf("add environment: %w", err)
	}
	var svc map[string]any
	if err := json.Unmarshal(resp.Body(), &svc); err != nil {
		return "", fmt.Errorf("decode service: %w", err)
	}
	spec := mapAt(svc, "spec")
	if asString(spec["runtime"]) != "image" {
		return "", fmt.Errorf("--branch is required (which branch should this env build from?)")
	}
	if b := asString(mapAt(spec, "repo")["defaultBranch"]); b != "" {
		return b, nil
	}
	return "main", nil
}

// Top-level command: `kuso environment ...`. The plain `env` alias is
// deliberately not added — it collides with the env-vars command.

var environmentCmd = &cobra.Command{
	Use:     "environment",
	Aliases: []string{"environments"},
	Short:   "Create and manage environments (staging, qa, a client demo)",
	Long: `An environment is another running copy of your app next to production:
staging, qa, a client demo. Production exists from the first service on.

  kuso environment create shop staging            every service, with its own empty databases
  kuso environment add shop web qa --branch dev   one service only
  kuso environment list shop
  kuso environment set-branch shop staging web feat/x
  kuso environment delete shop staging

Once it exists, every command takes --env:
  kuso build trigger shop web --env staging --follow
  kuso logs shop web --env staging
  kuso promote shop web --from staging

A new environment gets its own databases, caches and buckets, so it never
touches production data. create --share-addon <name> and add --share-addons
share production's instead; add --seed-from <env> copies a database.

'kuso env' is different: it sets variables. The older spellings
'kuso env-group ...' and 'kuso project env ...' still work and print the new
command.`,
}

var environmentAddCmd = &cobra.Command{
	Use:   "add <project> <service> <name>",
	Short: "Create a new environment for a service (e.g. staging)",
	Args:  cobra.ExactArgs(3),
	Example: `  kuso environment add shop api staging --branch staging
  kuso environment add shop api staging --branch staging --seed-from production --wait
  kuso environment add shop api staging --branch staging --share-addons
  kuso environment add shop frontend qa --branch develop --host qa.example.com
  kuso environment add shop proxy staging    # an image service needs no --branch`,
	RunE: runEnvironmentAdd,
}

var environmentDeleteYes bool

// environmentDeleteCmd is the discoverable top-level mirror of
// `kuso project env delete`. Both share the DeleteEnvironment API. Env
// names are the full CR name (e.g. shop-api-staging) — the same form
// `kuso environment list` / `kuso get envs` print.
var environmentDeleteCmd = &cobra.Command{
	Use:     "delete <project> <env>",
	Aliases: []string{"rm"},
	Short:   "Delete an environment (production cannot be deleted)",
	Long: `Delete an environment. A name like staging deletes it from every service
(with the databases made for it); a name from 'kuso environment list' like
shop-api-staging deletes that one service's environment.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso environment delete shop staging
  kuso environment rm shop shop-api-staging --yes`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if args[1] == "production" {
			return fmt.Errorf("production can't be deleted; delete a service with 'kuso service delete %s <service>' or the project with 'kuso project delete %s'", args[0], args[0])
		}
		if resp, err := api.GetEnvGroup(args[0], args[1]); err == nil && resp.StatusCode() == http.StatusOK {
			return deleteEnvGroup(args[0], args[1], environmentDeleteYes)
		}
		if err := confirmDestructive(environmentDeleteYes,
			fmt.Sprintf("Delete environment %s/%s?", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DeleteEnvironment(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete env: %w", err)
		}
		fmt.Printf("environment %s/%s deleted\n", args[0], args[1])
		return nil
	},
}

// environmentListCmd is the discoverable mirror of `kuso get envs`. Same
// data, same -o json support, rendered here so a user who found
// `kuso environment add` doesn't have to know about the `get` tree.
var environmentListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List environments in a project",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetEnvironments(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fetch environments: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return resourceName(items[i]) < resourceName(items[j])
		})
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "SERVICE", "GROUP", "BRANCH", "HOST", "ACCESS"})
			for _, e := range items {
				spec := mapAt(e, "spec")
				name, svc := envRow(e, args[0])
				t.Append([]string{
					name,
					svc,
					envGroupOf(e),
					asString(spec["branch"]),
					asString(spec["host"]),
					envAccessLabel(spec),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// envRow is the NAME and SERVICE a table shows for env e. An env group's
// copy is listed by its group, which `environment delete` takes, and by the
// service it copies: not as "<project>-web-staging-production".
func envRow(e map[string]any, project string) (name, service string) {
	if src := asString(mapAt(mapAt(e, "metadata"), "annotations")[annGroupSource]); src != "" {
		return envGroupOf(e), short(src, project)
	}
	return resourceName(e), stripPrefix(asString(mapAt(e, "spec")["service"]), project+"-")
}

// Mirrored under `kuso project env add` for parallelism with
// `kuso project service add`. Cobra requires a distinct *cobra.Command
// per parent, so this is a thin shell sharing the RunE closure.
// (`delete`/`list` are registered directly on environmentCmd in init();
// `kuso project env delete` remains as the project-scoped mirror.)
var projectEnvAddCmd = &cobra.Command{
	Use:   "add <project> <service> <name>",
	Short: "Create a new environment for a service (alias for `kuso environment add`)",
	Args:  cobra.ExactArgs(3),
	RunE:  runEnvironmentAdd,
}

func init() {
	rootCmd.AddCommand(environmentCmd)
	environmentCmd.AddCommand(environmentAddCmd)
	environmentCmd.AddCommand(environmentDeleteCmd)
	environmentCmd.AddCommand(environmentListCmd)
	environmentCmd.AddCommand(aliasOf(envGroupCreateCmd), aliasOf(envGroupGetCmd), aliasOf(envGroupSetBranchCmd))
	environmentDeleteCmd.Flags().BoolVar(&deleteNow, "now", false, "delete right away instead of keeping it in the recycle bin")
	environmentDeleteCmd.Flags().BoolVarP(&environmentDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	environmentListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format: table|json")
	environmentAddCmd.Flags().StringVar(&environmentAddBranch, "branch", "", "git branch this env builds from (required unless the service runs an image)")
	environmentAddCmd.Flags().StringVar(&environmentAddHost, "host", "", "override the auto-generated host (default: <service>-<env>.<baseDomain>, or <env>.<baseDomain> when the service is named after the project; without a project baseDomain: <service>-<env>.<project>.<instance-domain>)")
	environmentAddCmd.Flags().BoolVar(&environmentAddShareAddons, "share-addons", false, "share the project's addons with production instead of giving this env its own DB/redis/s3 (legacy behavior)")
	environmentAddCmd.Flags().StringVar(&environmentAddSeedFrom, "seed-from", "", "seed this env's postgres DB from the named source env (default: empty DB); the copy runs in the background")
	environmentAddCmd.Flags().BoolVar(&environmentAddWait, "wait", false, "with --seed-from, block until the data copy has landed or failed")
	environmentAddCmd.Flags().DurationVar(&environmentAddWaitTimeout, "wait-timeout", 30*time.Minute, "with --wait, how long to wait")
	environmentAddCmd.Flags().StringSliceVar(&environmentAddAddons, "addons", nil, "stateful addon kinds to provision per-env (default: all the project has — postgres,redis,s3)")
	environmentAddCmd.Flags().BoolVar(&environmentAddS3RW, "s3-read-write", false, "with --share-addons: let this env write production s3 buckets (default: read-only)")

	// Project-scoped alias. projectEnvCmd is already registered in
	// project.go; we just hang `add` off of it. Delete is already
	// registered there too.
	projectEnvCmd.AddCommand(projectEnvAddCmd)
	projectEnvAddCmd.Flags().StringVar(&environmentAddBranch, "branch", "", "git branch this env builds from (required unless the service runs an image)")
	projectEnvAddCmd.Flags().StringVar(&environmentAddHost, "host", "", "override the auto-generated host")
	projectEnvAddCmd.Flags().BoolVar(&environmentAddShareAddons, "share-addons", false, "share the project's addons instead of giving this env its own DB/redis/s3")
	projectEnvAddCmd.Flags().StringVar(&environmentAddSeedFrom, "seed-from", "", "seed this env's postgres DB from the named source env (default: empty DB)")
	projectEnvAddCmd.Flags().BoolVar(&environmentAddWait, "wait", false, "with --seed-from, block until the data copy has landed or failed")
	projectEnvAddCmd.Flags().DurationVar(&environmentAddWaitTimeout, "wait-timeout", 30*time.Minute, "with --wait, how long to wait")
	projectEnvAddCmd.Flags().StringSliceVar(&environmentAddAddons, "addons", nil, "stateful addon kinds to provision per-env (default: all the project has)")
	projectEnvAddCmd.Flags().BoolVar(&environmentAddS3RW, "s3-read-write", false, "with --share-addons: let this env write production s3 buckets (default: read-only)")
}
