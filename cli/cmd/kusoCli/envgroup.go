// `kuso env-group` — manage env groups (clone every service + addon in a
// project into a new named environment set, e.g. staging / client-demo).
//
// Distinct from:
//   - `kuso environment` — a single service's extra env (one KusoEnvironment)
//   - `kuso env`         — env VARIABLES on a service
//
// The server CRUD (/api/projects/{p}/env-groups) shipped without any CLI;
// this closes that gap so env groups are scriptable / agent-drivable.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"kuso/pkg/kusoApi"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	envGroupAddonShare []string
	envGroupNoShared   bool
	envGroupS3RW       bool
	envGroupDeleteYes  bool
)

var envGroupCmd = &cobra.Command{
	Use:     "env-group",
	Aliases: []string{"env-groups", "envgroup"},
	Short:   "Old name for 'kuso environment' (still works)",
	Long: `Old name for 'kuso environment': env-group create/get/list/delete/set-branch
run 'kuso environment create/get/list/delete/set-branch'. Scripts that use it
keep working; each run prints the new command on stderr, except under -o json.`,
	Hidden:           true,
	PersistentPreRun: printNewEnvironmentCommand,
}

// printNewEnvironmentCommand tells a user of an old environment spelling
// the command it is now, on stderr so output stays parseable. Under
// -o json stderr is where a JSON error goes, so nothing may precede it.
func printNewEnvironmentCommand(cmd *cobra.Command, args []string) {
	if f := cmd.Flags().Lookup("output"); f != nil && f.Value.String() == "json" {
		return
	}
	fmt.Fprintln(os.Stderr, "note: this is now 'kuso environment "+strings.Join(append([]string{cmd.Name()}, args...), " ")+"'")
}

var envGroupListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List env groups in a project",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListEnvGroups(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list env-groups: %w", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		sort.Slice(items, func(i, j int) bool {
			return asString(items[i]["name"]) < asString(items[j]["name"])
		})
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "KIND", "SERVICES", "ADDONS"})
			for _, e := range items {
				t.Append([]string{
					asString(e["name"]),
					asString(e["kind"]),
					joinAny(e["services"]),
					joinAny(e["addons"]),
				})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

var envGroupGetCmd = &cobra.Command{
	Use:   "get <project> <name>",
	Short: "Show an environment's services and databases",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetEnvGroup(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get env-group: %w", err)
		}
		var e map[string]any
		if err := json.Unmarshal(resp.Body(), &e); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(e)
		}
		fmt.Printf("environment %s/%s (kind=%s)\n", args[0], asString(e["name"]), asString(e["kind"]))
		fmt.Printf("  services: %s\n", joinAny(e["services"]))
		fmt.Printf("  addons:   %s\n", joinAny(e["addons"]))
		seeds, err := envSeedsOf(resp.Body())
		if err != nil {
			return err
		}
		for _, s := range seeds {
			fmt.Printf("  %s\n", envSeedLine(s))
		}
		return nil
	},
}

var envGroupCreateCmd = &cobra.Command{
	Use:   "create <project> <name>",
	Short: "Create an environment for every service, with its own databases",
	Args:  cobra.ExactArgs(2),
	Example: `  kuso environment create shop staging
  kuso environment create shop staging --share-addon redis   # reuse prod redis, fresh DB
  kuso environment create shop qa --no-shared-keys           # no production shared secrets`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		policy := map[string]string{}
		for _, a := range envGroupAddonShare {
			a = strings.TrimSpace(a)
			if a != "" {
				policy[a] = "shared"
			}
		}
		req := kusoApi.CreateEnvGroupRequest{Name: args[1], AddonPolicy: policy, S3ReadWrite: envGroupS3RW}
		if envGroupNoShared {
			req.SharedKeys = "none"
		}
		resp, err := api.CreateEnvGroup(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("create env-group: %w", err)
		}
		body := resp.Body()
		if resp.StatusCode() == http.StatusAccepted {
			if body, err = waitEnvGroup(args[0], args[1], body); err != nil {
				return fmt.Errorf("create env-group: %w", err)
			}
		}
		msg, err := envGroupCreateMsg(args[0], args[1], body)
		if err != nil {
			return err
		}
		fmt.Print(msg)
		return nil
	},
}

var envGroupPoll = 2 * time.Second

// waitEnvGroup follows the operation a 202 answered with until it is over and
// returns the group then; nil when it is gone, as a delete leaves it.
func waitEnvGroup(project, name string, body []byte) ([]byte, error) {
	for deadline := time.Now().Add(15 * time.Minute); ; time.Sleep(envGroupPoll) {
		var g struct {
			Operation *struct {
				Kind, State, Error string
				Done, Total        int
			}
		}
		if err := json.Unmarshal(body, &g); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
		op := g.Operation
		switch {
		case op == nil || op.State == "succeeded":
			return body, nil
		case op.State == "failed":
			return nil, fmt.Errorf("%s", op.Error)
		case time.Now().After(deadline):
			return nil, fmt.Errorf("the %s is still running on the server; follow it with 'kuso environment get %s %s -o json'", op.Kind, project, name)
		}
		fmt.Fprintf(os.Stderr, "%s of %s/%s: %d of %d services\n", op.Kind, project, name, op.Done, op.Total)
		resp, err := api.GetEnvGroup(project, name)
		if err != nil {
			continue // the operation doesn't depend on this connection
		}
		switch resp.StatusCode() {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusOK:
			body = resp.Body()
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, checkRespErr(resp, nil)
		}
	}
}

// envGroupCreateMsg renders the create response: the literals the server
// retargeted from a sibling's production URL to its clone, and the
// project-domain URLs it couldn't map (which may still reach production).
func envGroupCreateMsg(project, name string, body []byte) (string, error) {
	var resp struct {
		RewrittenEnvVars []string `json:"rewrittenEnvVars"`
		Warnings         []string `json:"warnings"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &resp); err != nil {
			return "", fmt.Errorf("decode response: %w", err)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "environment %s/%s created with its own databases (--share-addon reuses production's)\n", project, name)
	fmt.Fprintf(&b, "it runs production's current image and follows production's branch, so a push there deploys both; give it its own branch with: kuso environment set-branch %s %s <service> <branch>, then kuso build trigger %s <service> --env %s --follow\n", project, name, project, name)
	if len(resp.RewrittenEnvVars) > 0 {
		b.WriteString("variables pointed at this environment's services instead of production's:\n")
		for _, k := range resp.RewrittenEnvVars {
			fmt.Fprintf(&b, "  %s\n", k)
		}
	}
	if len(resp.Warnings) > 0 {
		b.WriteString("WARNING: review these before using this environment:\n")
		for _, w := range resp.Warnings {
			fmt.Fprintf(&b, "  %s\n", w)
		}
	}
	return b.String(), nil
}

var envGroupDeleteCmd = &cobra.Command{
	Use:     "delete <project> <name>",
	Aliases: []string{"rm"},
	Short:   "Delete an environment from every service (production cannot be deleted)",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		return deleteEnvGroup(args[0], args[1], envGroupDeleteYes)
	},
}

func deleteEnvGroup(project, name string, yes bool) error {
	if err := confirmDestructive(yes,
		fmt.Sprintf("Delete environment %s/%s from every service, with the databases made for it?", project, name)); err != nil {
		return err
	}
	resp, err := api.DeleteEnvGroup(project, name)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("delete environment: %w", err)
	}
	if resp.StatusCode() == http.StatusAccepted {
		if _, err := waitEnvGroup(project, name, resp.Body()); err != nil {
			return fmt.Errorf("delete environment: %w", err)
		}
	}
	var bin struct {
		InBin   bool   `json:"inBin"`
		Message string `json:"message"`
	}
	if resp.StatusCode() == http.StatusOK && json.Unmarshal(resp.Body(), &bin) == nil && bin.InBin {
		fmt.Println(bin.Message)
		return nil
	}
	fmt.Printf("environment %s/%s deleted\n", project, name)
	return nil
}

var envGroupSetBranchCmd = &cobra.Command{
	Use:   "set-branch <project> <group> <service> <branch>",
	Short: "Build one service of an environment from another branch",
	Long: `Change the git branch one service builds from in an environment other
than production (try a feature branch of api in staging while the other
services stay on theirs). For production use
'kuso service set <project> <service> --branch'. The new branch deploys on the
next build: kuso build trigger <project> <service> --env <environment> --follow`,
	Example: `  kuso environment set-branch shop staging api feat/new-checkout
  kuso environment set-branch shop qa web main`,
	Args: cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, group, branch := args[0], args[1], args[3]
		// The route takes the short service name; accept the CR form too.
		service := strings.TrimPrefix(args[2], project+"-")
		resp, err := api.SetEnvGroupServiceBranch(project, group, service, branch)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("set branch: %w", err)
		}
		fmt.Printf("%s/%s (%s) now builds from branch %s; deploy it with: kuso build trigger %s %s --env %s --follow\n", project, service, group, branch, project, service, group)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(envGroupCmd)
	envGroupCmd.AddCommand(envGroupSetBranchCmd)
	envGroupCmd.AddCommand(envGroupListCmd)
	envGroupCmd.AddCommand(envGroupGetCmd)
	envGroupCmd.AddCommand(envGroupCreateCmd)
	envGroupCmd.AddCommand(envGroupDeleteCmd)
	envGroupListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format: table|json")
	envGroupGetCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format: table|json")
	envGroupCreateCmd.Flags().BoolVar(&envGroupNoShared, "no-shared-keys", false, "don't inherit production's project shared secrets (STRIPE_KEY, ...); set the group's own with 'kuso secret set'")
	envGroupCreateCmd.Flags().StringSliceVar(&envGroupAddonShare, "share-addon", nil, "addon short-name(s) to share with production instead of cloning fresh (repeatable)")
	envGroupCreateCmd.Flags().BoolVar(&envGroupS3RW, "s3-read-write", false, "let the group write the production buckets of s3 addons it shares (default: read-only)")
	envGroupDeleteCmd.Flags().BoolVarP(&envGroupDeleteYes, "yes", "y", false, "skip the confirmation prompt")
}
