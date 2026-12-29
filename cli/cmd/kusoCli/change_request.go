package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	proposeChange      bool
	proposeReason      string
	deleteNow          bool
	crProject, crState string
	crMine             bool
	crNote             string
	trashPurgeYes      bool
	trashPurgeForce    bool
)

var processStdout = os.Stdout

// deferredQuery is what --propose and --now add to a request.
func deferredQuery(method string) map[string]string {
	q := map[string]string{}
	if proposeChange && method != http.MethodGet && method != http.MethodHead {
		q["propose"] = "1"
		if proposeReason != "" {
			q["proposeReason"] = proposeReason
		}
	}
	if deleteNow && method == http.MethodDelete {
		q["now"] = "true"
	}
	return q
}

// printDeferred ends the command on an answer that recorded a change
// request or moved something to the recycle bin: the command's own
// success line would say it was done.
func printDeferred(body []byte) {
	var v struct {
		Message string `json:"message"`
		InBin   bool   `json:"inBin"`
	}
	_ = json.Unmarshal(body, &v)
	if wantsJSON(nil, os.Args[1:]) {
		out := commandResult{OK: true, Message: v.Message, Deferred: "change_request", Result: json.RawMessage(body)}
		if v.InBin {
			out.Deferred = "recycle_bin"
		}
		if cmd, _, err := rootCmd.Find(os.Args[1:]); err == nil {
			out.Command = cmd.CommandPath()
		}
		// runAsJSON has a pipe in place of os.Stdout, and nothing reads it
		// after the exit below.
		os.Stdout = processStdout
		_ = jsonOut(out)
		os.Exit(0)
	}
	fmt.Println(v.Message)
	os.Exit(0)
}

var changeRequestCmd = &cobra.Command{
	Use:     "request",
	Aliases: []string{"change-request", "cr"},
	Short:   "Production changes waiting for a project admin",
	Long: `When the production rule refuses a change (it needs a project admin),
add --propose to the command to send it to the project's admins instead:

  kuso env set shop web LOG_LEVEL=debug --propose --propose-reason "chasing a bug"

An admin sees it in 'kuso request list', and 'kuso request approve' makes
the change as that admin, with every check run again. A request whose
service, environment or addon changed since is out of date and is not
applied. Requests expire after 7 days. A change that sets a secret value
can't be proposed: a request never stores one.

Not the same as 'kuso requests', which shows the HTTP requests a service served.`,
}

var changeRequestListCmd = &cobra.Command{
	Use:   "list",
	Short: "List your requests and those you can decide",
	Example: `  kuso request list
  kuso request list --project shop --status pending
  kuso request list --mine`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		resp, err := api.ListChangeRequests(crProject, crState, crMine)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list change requests: %w", err)
		}
		var list []kusoApi.ChangeRequest
		if err := json.Unmarshal(resp.Body(), &list); err != nil {
			return fmt.Errorf("decode change requests: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(list)
		}
		if len(list) == 0 {
			fmt.Println("No change requests.")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"ID", "PROJECT", "CHANGE", "ASKED BY", "STATUS", "AGE"})
		for _, c := range list {
			t.Append([]string{c.ID, c.Project, c.Summary, c.RequesterName, c.Status, time.Since(c.CreatedAt).Round(time.Minute).String()})
		}
		t.Render()
		return nil
	},
}

var changeRequestShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show a request: what it changes, who asked and why",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		resp, err := api.GetChangeRequest(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("show change request: %w", err)
		}
		var d kusoApi.ChangeRequestDetail
		if err := json.Unmarshal(resp.Body(), &d); err != nil {
			return fmt.Errorf("decode change request: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(d)
		}
		c := d.ChangeRequest
		fmt.Printf("%s: %s in %s\n", c.ID, c.Summary, c.Project)
		fmt.Printf("  asked by   %s, %s\n", c.RequesterName, c.CreatedAt.Local().Format(time.RFC3339))
		if c.Reason != "" {
			fmt.Printf("  because    %s\n", c.Reason)
		}
		fmt.Printf("  status     %s\n", c.Status)
		target := c.Path
		if c.Query != "" {
			target += "?" + c.Query
		}
		fmt.Printf("  request    %s %s\n", c.Method, target)
		if strings.TrimSpace(c.Body) != "" {
			fmt.Printf("  body       %s\n", c.Body)
		}
		if c.DeciderName != "" {
			fmt.Printf("  decided by %s %s\n", c.DeciderName, c.Note)
		}
		if c.ResultMessage != "" {
			fmt.Printf("  result     %d %s\n", c.ResultStatus, c.ResultMessage)
		}
		if d.StaleBecause != "" {
			fmt.Printf("  out of date: %s\n", d.StaleBecause)
		}
		if c.Status == "pending" {
			fmt.Printf("  expires    %s\n", c.ExpiresAt.Local().Format(time.RFC3339))
			if d.MayDecide {
				fmt.Printf("\nApprove: kuso request approve %s\nReject:  kuso request reject %s\n", c.ID, c.ID)
			}
		}
		return nil
	},
}

var (
	changeRequestApproveCmd = &cobra.Command{Use: "approve <id>", Short: "Make the requested change, as you", Args: cobra.ExactArgs(1)}
	changeRequestRejectCmd  = &cobra.Command{Use: "reject <id>", Short: "Turn a request down (or withdraw your own)", Args: cobra.ExactArgs(1)}
)

func decide(c *cobra.Command, verb string, call func(id, note string) (*resty.Response, error)) *cobra.Command {
	use := c.Name()
	c.RunE = func(cmd *cobra.Command, args []string) error {
		resp, err := call(args[0], crNote)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("%s change request: %w", use, err)
		}
		var d struct {
			ChangeRequest kusoApi.ChangeRequest `json:"changeRequest"`
		}
		if err := json.Unmarshal(resp.Body(), &d); err != nil {
			return fmt.Errorf("decode change request: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(d.ChangeRequest)
		}
		fmt.Printf("%s %s: %s\n", verb, d.ChangeRequest.ID, d.ChangeRequest.Status)
		return nil
	}
	return c
}

var trashCmd = &cobra.Command{
	Use:     "trash",
	Aliases: []string{"bin"},
	Short:   "Deleted services, environments, addons and projects, kept for a while",
	Long: `A deleted service, environment, addon or project goes to the project's
recycle bin first: it stops (nothing runs, nothing is billed) and its data
stays. 'kuso trash restore' brings it back as it was. After the bin's time
(48 hours unless the server sets KUSO_TRASH_RETENTION) it is deleted for
good, data too if the delete asked for that. A pull request's preview is
never kept. Delete with --now to skip the bin.

Restoring or purging what production runs needs a project admin.`,
}

var trashListCmd = &cobra.Command{
	Use:   "list [project]",
	Short: "List what is in the recycle bin",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		project := ""
		if len(args) == 1 {
			project = args[0]
		}
		resp, err := api.ListTrash(project)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list the recycle bin: %w", err)
		}
		var list []kusoApi.TrashItem
		if err := json.Unmarshal(resp.Body(), &list); err != nil {
			return fmt.Errorf("decode the recycle bin: %w", err)
		}
		// Items in environments outside the caller's limit are left out.
		hidden := ""
		if n, _ := strconv.Atoi(resp.Header().Get("X-Kuso-Hidden")); n > 0 {
			hidden = fmt.Sprintf("%d more item(s) in environments you can't see", n)
		}
		if outputFormat == "json" {
			if hidden != "" {
				fmt.Fprintln(os.Stderr, hidden)
			}
			return jsonOut(list)
		}
		if len(list) == 0 {
			if hidden != "" {
				fmt.Println("Nothing you can see is in the recycle bin; " + hidden + ".")
				return nil
			}
			fmt.Println("The recycle bin is empty.")
			return nil
		}
		defer func() {
			if hidden != "" {
				fmt.Println(hidden + ".")
			}
		}()
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"PROJECT", "WHAT", "DELETED BY", "GONE IN", "DATA TOO", "RESTORE"})
		for _, it := range list {
			left := time.Until(it.PurgeAt).Round(time.Minute).String()
			if it.LastError != "" {
				left += " (purge failed: " + it.LastError + ")"
			}
			by := it.DeletedByName
			if by == "" {
				by = it.DeletedBy
			}
			t.Append([]string{it.Project, trashWhat(it), by, left, trashData(it), it.Restore})
		}
		t.Render()
		return nil
	},
}

// trashData is the DATA TOO column. A named environment has databases of its
// own, which go with the last service in it whatever the delete asked for.
func trashData(it kusoApi.TrashItem) string {
	switch {
	case it.PurgeData:
		return "yes"
	case it.Kind == "environment" || it.Kind == "envgroup":
		return "its own databases"
	case len(it.Environments) > 0:
		return "only " + strings.Join(it.Environments, ", ") + "'s databases"
	}
	return "no"
}

// trashWhat is the WHAT column: what a person calls the item. RESTORE
// keeps the kind/name the commands take.
func trashWhat(it kusoApi.TrashItem) string {
	switch {
	case it.Kind == "envgroup":
		return "environment " + it.Name + " (every service)"
	case it.Label != "":
		return it.Kind + " " + it.Label
	}
	return it.Kind + "/" + it.Name
}

// trashRef sends "<kind>/<name>" as "<kind>:<name>": an escaped slash
// would not reach the server as one path segment.
func trashRef(ref string) string { return strings.Replace(ref, "/", ":", 1) }

var trashRestoreCmd = &cobra.Command{
	Use:     "restore <project> <kind/name | id>",
	Short:   "Bring something back from the recycle bin",
	Example: "  kuso trash restore shop service/web\n  kuso trash restore shop addon/db\n  kuso trash restore shop project/shop",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		resp, err := api.RestoreTrash(args[0], trashRef(args[1]))
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("restore: %w", err)
		}
		var it kusoApi.TrashItem
		_ = json.Unmarshal(resp.Body(), &it)
		if outputFormat == "json" {
			return jsonOut(it)
		}
		if it.Kind == "project" {
			fmt.Printf("restored project %s\n", it.Project)
			return nil
		}
		fmt.Printf("restored %s %s in %s\n", it.Kind, it.Name, it.Project)
		return nil
	},
}

var trashPurgeCmd = &cobra.Command{
	Use:   "purge <project> <kind/name | id>",
	Short: "Delete something in the recycle bin for good, now",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		ref := trashRef(args[1])
		name := ref
		if _, n, ok := strings.Cut(ref, ":"); ok {
			name = n
		} else {
			resp, err := api.ListTrash(args[0])
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("list the recycle bin: %w", err)
			}
			var list []kusoApi.TrashItem
			_ = json.Unmarshal(resp.Body(), &list)
			for _, it := range list {
				if it.ID == ref {
					name = it.Name
				}
			}
		}
		if err := confirmTypedName(trashPurgeYes, name, fmt.Sprintf("Delete %s in %s for good? This can't be undone.", args[1], args[0])); err != nil {
			return err
		}
		resp, err := api.PurgeTrash(args[0], ref, name, trashPurgeForce)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("purge: %w", err)
		}
		fmt.Printf("purged %s from the recycle bin of %s\n", args[1], args[0])
		return nil
	},
}

func init() {
	rootCmd.PersistentFlags().BoolVar(&proposeChange, "propose", false, "if production needs a project admin for this change, send it to them as a change request")
	rootCmd.PersistentFlags().StringVar(&proposeReason, "propose-reason", "", "why you ask for the change (with --propose)")

	changeRequestCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	changeRequestListCmd.Flags().StringVar(&crProject, "project", "", "only this project")
	changeRequestListCmd.Flags().StringVar(&crState, "status", "", "only this status: pending, applied, failed, rejected, withdrawn, expired, stale")
	changeRequestListCmd.Flags().BoolVar(&crMine, "mine", false, "only the requests you made")
	approve := decide(changeRequestApproveCmd, "approved", func(id, note string) (*resty.Response, error) { return api.ApproveChangeRequest(id, note) })
	reject := decide(changeRequestRejectCmd, "rejected", func(id, note string) (*resty.Response, error) { return api.RejectChangeRequest(id, note) })
	for _, c := range []*cobra.Command{approve, reject} {
		c.Flags().StringVar(&crNote, "note", "", "a note for the requester")
		// Approving never prompts (the request is the confirmation); --yes
		// is accepted because agents add it to every mutating command.
		c.Flags().BoolP("yes", "y", false, "accepted for symmetry; this command doesn't prompt")
		_ = c.Flags().MarkHidden("yes")
	}
	changeRequestCmd.AddCommand(changeRequestListCmd, changeRequestShowCmd, approve, reject)
	rootCmd.AddCommand(changeRequestCmd)

	trashCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	trashPurgeCmd.Flags().BoolVar(&trashPurgeForce, "force", false, "purge an addon that variables still reference")
	trashPurgeCmd.Flags().BoolVarP(&trashPurgeYes, "yes", "y", false, "skip the typed confirmation")
	trashCmd.AddCommand(trashListCmd, trashRestoreCmd, trashPurgeCmd)
	rootCmd.AddCommand(trashCmd)
}
