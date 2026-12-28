package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso cron` — schedule recurring jobs against a service's image.

// currentProjectCronRepo fetches the named project-scoped cron and
// returns its current spec.image.repository. Used by `cron edit` to
// preserve the repository when only --image-tag is bumped (the server
// replaces spec.image wholesale, so we must resend the repository).
// Returns "" (no error) when the cron exists but carries no image.
func currentProjectCronImage(project, name string) (*kusoApi.CronImage, error) {
	resp, err := api.ListCrons(project)
	if err := checkRespErr(resp, err); err != nil {
		return nil, err
	}
	var items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Image *kusoApi.CronImage `json:"image"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(resp.Body(), &items); err != nil {
		return nil, fmt.Errorf("decode crons: %w", err)
	}
	for _, c := range items {
		// The list carries CR names (<project>-<name>); users pass the short one.
		if c.Metadata.Name == name || c.Metadata.Name == project+"-"+name {
			if c.Spec.Image != nil {
				return c.Spec.Image, nil
			}
			return &kusoApi.CronImage{}, nil
		}
	}
	return nil, fmt.Errorf("cron %q not found in project %q", name, project)
}

var cronCmd = &cobra.Command{
	Use:     "cron",
	Aliases: []string{"crons"},
	Short:   "Schedule recurring jobs against a service",
}

var (
	cronAddName              string
	cronAddSchedule          string
	cronAddCmdString         string
	cronAddSuspend           bool
	cronAddPinImage          bool
	cronAddConcurrencyPolicy string
	cronAddTimeout           int
	cronAddStartingDeadline  int
)

// serviceOfCron is the service a cron named name is attached to, "" when
// none is or the list can't be read.
func serviceOfCron(project, name string) string {
	resp, err := api.ListCrons(project)
	if checkRespErr(resp, err) != nil {
		return ""
	}
	var items []map[string]any
	if json.Unmarshal(resp.Body(), &items) != nil {
		return ""
	}
	for _, c := range items {
		svc := asString(mapAt(c, "spec")["service"])
		if svc != "" && cronShortName(project, svc, asString(mapAt(c, "metadata")["name"])) == name {
			return stripPrefix(svc, project+"-")
		}
	}
	return ""
}

// cronShortName is the name the cron commands take.
func cronShortName(project, service, name string) string {
	name = stripPrefix(name, project+"-")
	if service != "" {
		name = stripPrefix(name, stripPrefix(service, project+"-")+"-")
	}
	return name
}

var cronListCmd = &cobra.Command{
	Use:   "list <project> [service]",
	Short: "List crons in a project (optionally filtered by service)",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var r *resty.Response
		var err error
		if len(args) == 2 {
			r, err = api.ListCronsForService(args[0], args[1])
		} else {
			r, err = api.ListCrons(args[0])
		}
		if err := checkRespErr(r, err); err != nil {
			return err
		}
		var items []map[string]any
		if err := json.Unmarshal(r.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"NAME", "SERVICE", "SCHEDULE", "SUSPEND", "COMMAND"})
			for _, c := range items {
				spec, _ := c["spec"].(map[string]any)
				meta, _ := c["metadata"].(map[string]any)
				cmdParts, _ := spec["command"].([]any)
				cmdStrs := make([]string, 0, len(cmdParts))
				for _, p := range cmdParts {
					if s, ok := p.(string); ok {
						cmdStrs = append(cmdStrs, s)
					}
				}
				t.Append([]string{
					cronShortName(args[0], asString(spec["service"]), asString(meta["name"])),
					stripPrefix(asString(spec["service"]), args[0]+"-"),
					asString(spec["schedule"]),
					strconv.FormatBool(spec["suspend"] == true),
					strings.Join(cmdStrs, " "),
				})
			}
			t.Render()
			return nil
		}
	},
}

var cronAddCommand = &cobra.Command{
	Use:   "add <project> <service>",
	Short: "Schedule a new cron",
	Long: `Schedule a new cron that runs on the service's image.

--schedule is a standard 5-field cron expression (minute hour
day-of-month month day-of-week) with *, a-b ranges, a,b lists and */n
steps; month and day-of-week also take names (JAN-DEC, SUN-SAT, any
case, e.g. '0 9 * * MON-FRI'). The macros @yearly, @annually, @monthly,
@weekly, @daily, @midnight and @hourly are accepted. Not accepted:
@every/@reboot, the Quartz '?', a seconds field, reversed ranges (5-1)
and a step without a base ('/5').`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso cron add myproj api --name daily-cleanup --schedule '0 3 * * *' --cmd 'rails runner Cleanup.run'
  kuso cron add myproj api --name every-15min --schedule '*/15 * * * *' --cmd 'sh -c "echo tick"'
  kuso cron add myproj api --name report --schedule '@daily' --cmd './bin/report' --timeout 1800 --starting-deadline 600`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if cronAddName == "" || cronAddSchedule == "" || cronAddCmdString == "" {
			return fmt.Errorf("--name, --schedule, and --cmd are required")
		}
		if err := checkCronDeadlines(cronAddTimeout, cronAddStartingDeadline); err != nil {
			return err
		}
		argv, err := parseCommand("--cmd", cronAddCmdString)
		if err != nil {
			return err
		}
		req := kusoApi.CreateCronRequest{
			Name:                    cronAddName,
			Schedule:                cronAddSchedule,
			Command:                 argv,
			Suspend:                 cronAddSuspend,
			PinImage:                cronAddPinImage,
			ConcurrencyPolicy:       cronAddConcurrencyPolicy,
			ActiveDeadlineSeconds:   cronAddTimeout,
			StartingDeadlineSeconds: cronAddStartingDeadline,
		}
		resp, err := api.AddCron(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s created\n  command: %s\n", args[1], cronAddName, shellArgv(argv))
		return nil
	},
}

var cronDeleteYes bool

var cronDeleteCmd = &cobra.Command{
	Use:     "delete <project> <service> <name>",
	Aliases: []string{"rm", "delete-service", "rm-service"},
	Short:   "Delete a cron",
	Long: "Delete a cron.\n\n" +
		"Its schedule stops immediately and the cron spec is not recoverable\n" +
		"from kuso — re-add it from your own records. To pause it instead,\n" +
		"suspend it with 'kuso cron edit-service ... --suspend'.",
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) == 2 {
			return fmt.Errorf("a service's cron takes <project> <service> <name>; for a project cron run 'kuso cron delete-project %s %s'", args[0], args[1])
		}
		if err := cobra.ExactArgs(3)(cmd, args); err != nil {
			return err
		}
		return nonEmptyArgs(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(cronDeleteYes,
			fmt.Sprintf("Delete cron %s/%s? Its schedule stops immediately and the spec is not recoverable.", args[1], args[2])); err != nil {
			return err
		}
		resp, err := api.DeleteCron(args[0], args[1], args[2])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s deleted\n", args[1], args[2])
		return nil
	},
}

var cronSyncCmd = &cobra.Command{
	Use:   "sync <project> <service> <name>",
	Short: "Re-resolve image + envFromSecrets from the production env",
	Args:  cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.SyncCron(args[0], args[1], args[2])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s synced\n", args[1], args[2])
		return nil
	},
}

// cronEditServiceCmd edits a SERVICE-ATTACHED cron (kind=service).
// `cron edit` only covers the project-scoped kinds (http/command), so
// without this there was no way to change a service cron's schedule,
// suspend state or pinImage from the CLI at all — the flag existed but
// was unreachable for the exact cron type it matters most for.
var (
	cronSetSchedule         string
	cronSetSuspend          bool
	cronSetPinImage         bool
	cronSetCmdString        string
	cronSetConcurrency      string
	cronSetDisplayName      string
	cronSetTimeout          int
	cronSetStartingDeadline int
)

var cronEditServiceCmd = &cobra.Command{
	Use:     "edit-service <project> <service> <name>",
	Aliases: []string{"set"},
	Short:   "Edit a service-attached cron (schedule, command, suspend, deadlines, ...)",
	Long: `Edit a cron that runs a parent service's image (kind=service).

--pin-image freezes the cron on its current build instead of following
the service's deploys. Following is the default and is usually what you
want: a pinned cron stops moving while its service keeps building, and
only stays workable because the image sweep treats cron-referenced tags
as in-use. Pin when the job must run a known-good build.

Use ` + "`kuso cron edit`" + ` for project-scoped (http / command) crons.`,
	Example: `  kuso cron edit-service shop internal-system daily-sweeps --pin-image
  kuso cron edit-service shop internal-system daily-sweeps --schedule '0 4 * * *'
  kuso cron edit-service myproj api report --cmd './bin/report --full' --concurrency Replace
  kuso cron edit-service myproj api report --display-name "Nightly report" --timeout 3600 --starting-deadline 600`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.UpdateCronRequest{}
		if cmd.Flags().Changed("schedule") {
			v := cronSetSchedule
			req.Schedule = &v
		}
		if cmd.Flags().Changed("suspend") {
			v := cronSetSuspend
			req.Suspend = &v
		}
		if cmd.Flags().Changed("pin-image") {
			v := cronSetPinImage
			req.PinImage = &v
		}
		if cmd.Flags().Changed("cmd") {
			argv, err := parseCommand("--cmd", cronSetCmdString)
			if err != nil {
				return err
			}
			req.Command = argv
		}
		if cmd.Flags().Changed("concurrency") {
			v := cronSetConcurrency
			req.ConcurrencyPolicy = &v
		}
		if cmd.Flags().Changed("display-name") {
			v := cronSetDisplayName
			req.DisplayName = &v
		}
		if err := checkCronDeadlines(cronSetTimeout, cronSetStartingDeadline); err != nil {
			return err
		}
		if cmd.Flags().Changed("timeout") {
			v := cronSetTimeout
			req.ActiveDeadlineSeconds = &v
		}
		if cmd.Flags().Changed("starting-deadline") {
			v := cronSetStartingDeadline
			req.StartingDeadlineSeconds = &v
		}
		resp, err := api.UpdateCron(args[0], args[1], args[2], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s updated\n", args[1], args[2])
		if req.Command != nil {
			fmt.Printf("  command: %s\n", shellArgv(req.Command))
		}
		return nil
	},
}

// Project-scoped cron flags. Shared between `cron add-http`,
// `cron add-command`, and `cron edit`.
var (
	pCronName              string
	pCronPinImage          bool
	pCronDisplayName       string
	pCronSchedule          string
	pCronURL               string
	pCronImage             string
	pCronImageTag          string
	pCronCmdString         string
	pCronSuspend           bool
	pCronConcurrencyPolicy string
	pCronTimeout           int
	pCronStartingDeadline  int
	pCronOnFailureWebhook  string
	pCronOnFailureSecret   string // "name:key"
	pCronOnFailureClear    bool
	pCronPullPolicy        string
	pCronPullSecret        string
)

var cronAddHTTPCmd = &cobra.Command{
	Use:   "add-http <project>",
	Short: "Schedule a recurring HTTP probe (curl <url>; fail on non-2xx)",
	Args:  cobra.ExactArgs(1),
	Example: `  kuso cron add-http myproj --name healthcheck --schedule '*/5 * * * *' --url https://api.example.com/healthz
  kuso cron add-http myproj --name warm --schedule '*/10 * * * *' --url https://x.example.com --timeout 60 \
    --on-failure-webhook https://hooks.example.com/kuso --on-failure-secret myproj-db-conn:WEBHOOK_KEY`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if pCronName == "" || pCronSchedule == "" || pCronURL == "" {
			return fmt.Errorf("--name, --schedule, --url are required")
		}
		req := kusoApi.CreateProjectCronRequest{
			Name:              pCronName,
			DisplayName:       pCronDisplayName,
			Kind:              "http",
			Schedule:          pCronSchedule,
			URL:               pCronURL,
			Suspend:           pCronSuspend,
			PinImage:          pCronPinImage,
			ConcurrencyPolicy: pCronConcurrencyPolicy,
		}
		if err := applyProjectCronCreateFlags(cmd, &req); err != nil {
			return err
		}
		resp, err := api.AddProjectCron(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s (http) created\n", args[0], pCronName)
		return nil
	},
}

var cronAddCommandCmd = &cobra.Command{
	Use:   "add-command <project>",
	Short: "Schedule a recurring command run (user-supplied image + argv)",
	Args:  cobra.ExactArgs(1),
	Example: `  kuso cron add-command myproj --name nightly-prune --schedule '0 4 * * *' --image alpine:3.21 --cmd 'sh -c "rm -rf /tmp/*"'
  kuso cron add-command myproj --name sync --schedule '@hourly' --image ghcr.io/acme/sync --image-tag v3 --pull-policy Always \
    --cmd './sync' --timeout 900 --starting-deadline 300`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if pCronName == "" || pCronSchedule == "" || pCronImage == "" || pCronCmdString == "" {
			return fmt.Errorf("--name, --schedule, --image, --cmd are required")
		}
		argv, err := parseCommand("--cmd", pCronCmdString)
		if err != nil {
			return err
		}
		req := kusoApi.CreateProjectCronRequest{
			Name:              pCronName,
			DisplayName:       pCronDisplayName,
			Kind:              "command",
			Schedule:          pCronSchedule,
			Image:             &kusoApi.CronImage{Repository: pCronImage, Tag: pCronImageTag, PullPolicy: pCronPullPolicy, PullSecret: pCronPullSecret},
			Command:           argv,
			Suspend:           pCronSuspend,
			PinImage:          pCronPinImage,
			ConcurrencyPolicy: pCronConcurrencyPolicy,
		}
		if err := applyProjectCronCreateFlags(cmd, &req); err != nil {
			return err
		}
		resp, err := api.AddProjectCron(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s (command) created\n  command: %s\n", args[0], pCronName, shellArgv(argv))
		return nil
	},
}

var cronEditCmd = &cobra.Command{
	Use:     "edit <project> <name>",
	Aliases: []string{"edit-project"},
	Short:   "Edit a project-scoped cron (kind=http or kind=command)",
	Long: `Patch fields on an existing project-scoped cron in place.
Service-attached crons (kind=service) use 'kuso cron edit-service'.`,
	Example: `  kuso cron edit myproj healthcheck --schedule '*/2 * * * *'
  kuso cron edit myproj sync --image-tag v4 --pull-policy IfNotPresent
  kuso cron edit myproj sync --timeout 600 --starting-deadline 120
  kuso cron edit myproj healthcheck --on-failure-webhook https://hooks.example.com/kuso --on-failure-secret myproj-db-conn:WEBHOOK_KEY
  kuso cron edit myproj healthcheck --on-failure-clear`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.UpdateProjectCronRequest{}
		if cmd.Flags().Changed("display-name") {
			v := pCronDisplayName
			req.DisplayName = &v
		}
		if cmd.Flags().Changed("schedule") {
			v := pCronSchedule
			req.Schedule = &v
		}
		if cmd.Flags().Changed("suspend") {
			v := pCronSuspend
			req.Suspend = &v
		}
		if cmd.Flags().Changed("url") {
			v := pCronURL
			req.URL = &v
		}
		if cmd.Flags().Changed("image") || cmd.Flags().Changed("image-tag") || cmd.Flags().Changed("pull-policy") || cmd.Flags().Changed("pull-secret") {
			// The server replaces spec.image whole, so every sub-field the
			// user didn't pass is carried over from the live cron: a
			// tag-only bump must keep the repository (else ":v2", an
			// InvalidImageName), a repo change must keep the tag (the flag
			// defaults to "latest"), and the pull policy and pull secret
			// must survive (losing the secret is ImagePullBackOff on the
			// next run of a private image).
			cur, cerr := currentProjectCronImage(args[0], args[1])
			if !cmd.Flags().Changed("image") {
				if cerr != nil {
					return fmt.Errorf("--image-tag needs the current image; %w (pass --image to set it explicitly)", cerr)
				}
				if cur.Repository == "" {
					return fmt.Errorf("--image-tag / --pull-policy / --pull-secret require an existing image on cron %q — none found; pass --image too", args[1])
				}
			}
			img := kusoApi.CronImage{Repository: pCronImage, Tag: pCronImageTag, PullPolicy: pCronPullPolicy, PullSecret: pCronPullSecret}
			if cerr == nil {
				if !cmd.Flags().Changed("image") {
					img.Repository = cur.Repository
				}
				if !cmd.Flags().Changed("image-tag") && cur.Tag != "" {
					img.Tag = cur.Tag
				}
				if !cmd.Flags().Changed("pull-policy") {
					img.PullPolicy = cur.PullPolicy
				}
				if !cmd.Flags().Changed("pull-secret") {
					img.PullSecret = cur.PullSecret
				}
			}
			req.Image = &img
		}
		if cmd.Flags().Changed("pin-image") {
			v := pCronPinImage
			req.PinImage = &v
		}
		if cmd.Flags().Changed("cmd") {
			argv, err := parseCommand("--cmd", pCronCmdString)
			if err != nil {
				return err
			}
			req.Command = argv
		}
		if cmd.Flags().Changed("concurrency") {
			v := pCronConcurrencyPolicy
			req.ConcurrencyPolicy = &v
		}
		if err := checkCronDeadlines(pCronTimeout, pCronStartingDeadline); err != nil {
			return err
		}
		if cmd.Flags().Changed("timeout") {
			v := pCronTimeout
			req.ActiveDeadlineSeconds = &v
		}
		if cmd.Flags().Changed("starting-deadline") {
			v := pCronStartingDeadline
			req.StartingDeadlineSeconds = &v
		}
		of, err := cronOnFailureUpdate(cmd)
		if err != nil {
			return err
		}
		req.OnFailure = of
		resp, err := api.UpdateProjectCron(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			if resp != nil && resp.StatusCode() == http.StatusNotFound {
				if svc := serviceOfCron(args[0], args[1]); svc != "" {
					return fmt.Errorf("cron %s belongs to service %s, and kuso cron edit changes project crons only; use kuso cron edit-service %s %s %s with the same flags", args[1], svc, args[0], svc, args[1])
				}
			}
			return err
		}
		fmt.Printf("cron %s/%s updated\n", args[0], args[1])
		if req.Command != nil {
			fmt.Printf("  command: %s\n", shellArgv(req.Command))
		}
		return nil
	},
}

var cronProjectDeleteYes bool

var cronProjectDeleteCmd = &cobra.Command{
	Use:     "delete-project <project> <name>",
	Aliases: []string{"rm-project"},
	Short:   "Delete a project-scoped cron",
	Long: "Delete a project-scoped cron.\n\n" +
		"Its schedule stops immediately and the cron spec is not recoverable\n" +
		"from kuso — re-add it from your own records.",
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(cronProjectDeleteYes,
			fmt.Sprintf("Delete cron %s/%s? Its schedule stops immediately and the spec is not recoverable.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DeleteProjectCron(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("cron %s/%s deleted\n", args[0], args[1])
		return nil
	},
}

func init() {
	rootCmd.AddCommand(cronCmd)
	cronCmd.AddCommand(cronListCmd)
	cronListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	cronCmd.AddCommand(cronAddCommand)
	cronAddCommand.Flags().StringVar(&cronAddName, "name", "", "cron name (required)")
	cronAddCommand.Flags().StringVar(&cronAddSchedule, "schedule", "", "5-field cron or @daily-style macro, e.g. '*/15 * * * *', '0 9 * * MON-FRI' (required; see 'kuso cron add --help')")
	cronAddCommand.Flags().StringVar(&cronAddCmdString, "cmd", "", "command to run; shell syntax (pipes, &&, $VAR) is stored as sh -c '...' (required)")
	cronAddCommand.Flags().BoolVar(&cronAddSuspend, "suspend", false, "create suspended")
	cronAddCommand.Flags().BoolVar(&cronAddPinImage, "pin-image", false, "freeze the image instead of following the service's builds")
	cronAddCommand.Flags().StringVar(&cronAddConcurrencyPolicy, "concurrency", "Forbid", "Allow|Forbid|Replace")
	cronAddCommand.Flags().IntVar(&cronAddTimeout, "timeout", 0, "kill a run after this many seconds (0 or left out = one schedule interval, 10m to 24h)")
	cronAddCommand.Flags().IntVar(&cronAddStartingDeadline, "starting-deadline", 0, "skip a missed run once it's this many seconds late (default 300)")
	cronDeleteCmd.Flags().BoolVarP(&cronDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	cronCmd.AddCommand(cronDeleteCmd)
	cronCmd.AddCommand(cronSyncCmd)
	cronEditServiceCmd.Flags().StringVar(&cronSetSchedule, "schedule", "", "5-field cron or @daily-style macro, e.g. '*/15 * * * *', '0 9 * * MON-FRI' (see 'kuso cron add --help')")
	cronEditServiceCmd.Flags().BoolVar(&cronSetSuspend, "suspend", false, "pause the cron (schedule stays saved)")
	cronEditServiceCmd.Flags().BoolVar(&cronSetPinImage, "pin-image", false, "freeze the image instead of following the service's builds")
	cronEditServiceCmd.Flags().StringVar(&cronSetCmdString, "cmd", "", "replace the command; shell syntax (pipes, &&, $VAR) is stored as sh -c '...'")
	cronEditServiceCmd.Flags().StringVar(&cronSetConcurrency, "concurrency", "", "Allow|Forbid|Replace")
	cronEditServiceCmd.Flags().StringVar(&cronSetDisplayName, "display-name", "", "free-form label shown in the UI")
	cronEditServiceCmd.Flags().IntVar(&cronSetTimeout, "timeout", 0, "kill a run after this many seconds (0 = no limit)")
	cronEditServiceCmd.Flags().IntVar(&cronSetStartingDeadline, "starting-deadline", 0, "skip a missed run once it's this many seconds late")
	cronCmd.AddCommand(cronEditServiceCmd)

	// Project-scoped commands.
	for _, c := range []*cobra.Command{cronAddHTTPCmd, cronAddCommandCmd, cronEditCmd} {
		// --name only on the ADD commands. `cron edit` takes the cron
		// name positionally and cannot rename: the CR name is immutable
		// and UpdateProjectCronRequest has no Name field, so the flag
		// was registered, silently ignored, and the command still
		// printed "updated". Use --display-name to change the label.
		if c != cronEditCmd {
			c.Flags().StringVar(&pCronName, "name", "", "cron name")
		}
		c.Flags().StringVar(&pCronDisplayName, "display-name", "", "free-form label shown in canvas")
		// Default false = the cron FOLLOWS its service's builds. Pin only
		// when a job must run a known-good image rather than whatever
		// shipped that day; a pinned tag stays safe because the image
		// sweep treats cron-referenced images as in-use.
		c.Flags().BoolVar(&pCronPinImage, "pin-image", false, "freeze the image instead of following the service's builds")
		c.Flags().StringVar(&pCronSchedule, "schedule", "", "5-field cron or @daily-style macro, e.g. '*/15 * * * *', '0 9 * * MON-FRI' (see 'kuso cron add --help')")
		c.Flags().StringVar(&pCronURL, "url", "", "target URL (kind=http only)")
		c.Flags().StringVar(&pCronImage, "image", "", "container image repo (kind=command only)")
		c.Flags().StringVar(&pCronImageTag, "image-tag", "latest", "container image tag")
		c.Flags().StringVar(&pCronCmdString, "cmd", "", "command to run; shell syntax (pipes, &&, $VAR) is stored as sh -c '...'")
		c.Flags().BoolVar(&pCronSuspend, "suspend", false, "create / set suspended")
		c.Flags().StringVar(&pCronConcurrencyPolicy, "concurrency", "Forbid", "Allow|Forbid|Replace")
		timeoutDefault := "0 or left out = one schedule interval, 10m to 24h"
		if c == cronEditCmd {
			timeoutDefault = "0 = no limit"
		}
		c.Flags().IntVar(&pCronTimeout, "timeout", 0, "kill a run after this many seconds ("+timeoutDefault+")")
		c.Flags().IntVar(&pCronStartingDeadline, "starting-deadline", 0, "skip a missed run once it's this many seconds late (default 300)")
		c.Flags().StringVar(&pCronOnFailureWebhook, "on-failure-webhook", "", "URL to POST to when a run fails")
		c.Flags().StringVar(&pCronOnFailureSecret, "on-failure-secret", "", "addon conn Secret key that signs the failure webhook, as <secret>:<key> (e.g. myproj-db-conn:POSTGRES_PASSWORD)")
		c.Flags().StringVar(&pCronPullPolicy, "pull-policy", "", "image pull policy (kind=command): Always|IfNotPresent|Never")
		c.Flags().StringVar(&pCronPullSecret, "pull-secret", "", "registry credential (host or secret name from 'kuso registry list') for a private image (kind=command)")
	}
	cronEditCmd.Flags().BoolVar(&pCronOnFailureClear, "on-failure-clear", false, "remove the failure webhook")
	cronCmd.AddCommand(cronAddHTTPCmd)
	cronCmd.AddCommand(cronAddCommandCmd)
	cronCmd.AddCommand(cronEditCmd)
	cronProjectDeleteCmd.Flags().BoolVarP(&cronProjectDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	cronCmd.AddCommand(cronProjectDeleteCmd)
}
