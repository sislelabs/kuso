package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

// `kuso revision` — list, show, and revert resource revisions.
//
//   kuso revision list <project> <kind> <name>      # service|environment|addon|cron
//   kuso revision show <project> <id>
//   kuso revision revert <project> <id> [--env <env>]
//   kuso revision undo <project> <service> [--dry-run]
//
// Revisions are stored every time a server-side update path writes a
// CR; the History tab in the UI renders the same data.

var revisionCmd = &cobra.Command{
	Use:     "revision",
	Aliases: []string{"revisions", "rev"},
	Short:   "List and replay stored snapshots of a resource",
}

var revisionListCmd = &cobra.Command{
	Use:     "list <project> <kind> <name>",
	Aliases: []string{"ls"},
	Short:   "List recent revisions for a resource (newest first)",
	Long: "kind ∈ {service, environment, addon, cron}. name is the resource's " +
		"short name within the project (e.g. for a service: just `web`, not " +
		"`<project>-web`).",
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListRevisions(args[0], args[1], args[2])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list revisions: %w", err)
		}
		var items []revisionRow
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if len(items) == 0 {
			if err := requireRevisionTarget(args[0], args[1], args[2]); err != nil {
				return err
			}
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			if len(items) == 0 {
				emptyList(os.Stdout, "no revisions yet")
				return nil
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"ID", "ACTOR", "REASON", "CHANGED", "AGE"})
			for _, r := range items {
				t.Append([]string{r.ID, r.Actor, truncate(r.Summary, 50), revisionChangedText(r), relativeAge(r.CreatedAt)})
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// requireRevisionTarget tells a resource without revisions from one that
// doesn't exist.
func requireRevisionTarget(project, kind, name string) error {
	list, ok := map[string]func(string) (*resty.Response, error){
		"service": api.GetServices, "environment": api.GetEnvironments, "addon": api.GetAddonsForProject, "cron": api.ListCrons,
	}[kind]
	if !ok {
		return nil
	}
	resp, err := list(project)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("list %ss: %w", kind, err)
	}
	var items []map[string]any
	if err := json.Unmarshal(resp.Body(), &items); err != nil {
		return fmt.Errorf("decode %ss: %w", kind, err)
	}
	for _, it := range items {
		if short(resourceName(it), project) == short(name, project) {
			return nil
		}
	}
	return fmt.Errorf("project %s has no %s %q", project, kind, name)
}

var revisionShowCmd = &cobra.Command{
	Use:   "show <project> <id>",
	Short: "Show a revision's full snapshot",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetRevision(args[0], args[1])
		if err != nil {
			return fmt.Errorf("get revision: %w", err)
		}
		if resp.StatusCode() == 404 {
			return fmt.Errorf("revision %s not found", args[1])
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		// Just dump the JSON body — the snapshot field is the most
		// useful thing here and it's already structured. Honour
		// --output for consistency, but the default is also JSON
		// because there's no useful table layout for an arbitrary
		// resource snapshot.
		var pretty any
		if err := json.Unmarshal(resp.Body(), &pretty); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		return jsonOut(pretty)
	},
}

var (
	revisionRevertYes bool
	revisionRevertEnv string
)

var revisionRevertCmd = &cobra.Command{
	Use:   "revert <project> <id>",
	Short: "Replay a revision's snapshot back through the matching update path",
	Long: "Server-side this re-runs the patch against the live CR. A fresh " +
		"revision is recorded with reason=\"revert: <original id>\" so the " +
		"history stays linear (you can revert the revert to roll forward).\n\n" +
		"This reverts configuration (service/env/addon/cron spec), not code. To put a " +
		"previous build's image back live, use kuso build rollback.\n\n" +
		"--env replays an image-only service revision onto that one environment " +
		"(an env-scoped rollback); every other revision is service-wide.\n\n" +
		"The live spec is overwritten and pods may roll, so it asks for " +
		"confirmation; pass --yes to skip it.",
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		scope := args[0]
		if revisionRevertEnv != "" {
			scope += " [env=" + revisionRevertEnv + "]"
		}
		if err := confirmDestructive(revisionRevertYes, fmt.Sprintf(
			"Revert %s to revision %s? The live spec is overwritten and pods may roll.", scope, args[1])); err != nil {
			return err
		}
		resp, err := api.RevertRevisionInEnv(args[0], args[1], revisionRevertEnv)
		if err != nil {
			return fmt.Errorf("revert revision: %w", err)
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		fmt.Printf("revision %s reverted\n", args[1])
		return nil
	},
}

func init() {
	rootCmd.AddCommand(revisionCmd)
	revisionCmd.AddCommand(revisionListCmd)
	revisionListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	revisionCmd.AddCommand(revisionShowCmd)
	revisionShowCmd.Flags().StringVarP(&outputFormatJSONOnly, "output", "o", "json", "output format [json]")
	revisionCmd.AddCommand(revisionRevertCmd)
	revisionRevertCmd.Flags().BoolVarP(&revisionRevertYes, "yes", "y", false, "skip the confirmation prompt")
	revisionRevertCmd.Flags().StringVar(&revisionRevertEnv, "env", "", "roll only this environment back to the revision's image (image-only revisions)")
}
