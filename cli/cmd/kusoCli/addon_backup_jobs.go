package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	addonBackupRunWait        bool
	addonBackupRestoreWait    bool
	addonBackupWaitTimeout    time.Duration
	addonBackupRunOutput      string
	addonBackupRestoreOutput  string
	addonBackupStatusOutput   string
	addonBackupRestoreTimeout time.Duration
)

// waitAddonJob blocks until a backup or restore job of the addon ends and
// returns its final state.
func waitAddonJob(project, addon, job string, timeout time.Duration) (jobRun, error) {
	var run jobRun
	said := ""
	err := newPoller(3*time.Second, timeout, 20).run("job "+job, func() (*resty.Response, error) {
		return api.AddonBackupJob(project, addon, job)
	}, func(body []byte) (bool, error) {
		run = jobRun{}
		if err := json.Unmarshal(body, &run); err != nil {
			return false, fmt.Errorf("decode: %w", err)
		}
		// Why the pod hasn't started (no node fits it, an image that won't pull).
		if run.Phase == "Running" && run.Message != "" && run.Message != said {
			said = run.Message
			fmt.Fprintf(os.Stderr, "job %s is waiting: %s\n", job, said)
		}
		return run.Phase != "Running", nil
	})
	if err != nil {
		return run, fmt.Errorf("%w (check it with 'kuso addon-backup status %s %s %s')", err, project, addon, job)
	}
	return run, nil
}

// restoreJSON prints the server's answer plus, with --wait, how it ended.
func restoreJSON(project string, body []byte, dest, job string) error {
	out := map[string]any{}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	out["addon"] = dest
	out["phase"] = "Running"
	var failed error
	if addonBackupRestoreWait {
		run, err := waitAddonJob(project, dest, job, addonBackupRestoreTimeout)
		if err != nil {
			return err
		}
		out["phase"], failed = run.Phase, run.failure("restore job")
		if run.Message != "" {
			out["message"] = run.Message
		}
	}
	if err := jsonOut(out); err != nil {
		return err
	}
	return failed
}

var addonBackupStatusCmd = &cobra.Command{
	Use:   "status <project> <addon> [job]",
	Short: "Show an addon's recent backup, restore and drill jobs, or one of them",
	Long: `Without a job: every backup, restore and drill job the cluster still keeps,
newest first. With one: its phase and, when it failed, the reason from its
log (needs the editor role). A restore into a sibling addon is listed under
the sibling.`,
	Example: `  kuso addon-backup status myproj db
  kuso addon-backup status myproj db myproj-db-restore-1764500000`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if len(args) == 3 {
			resp, err := api.AddonBackupJob(args[0], args[1], args[2])
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			var run jobRun
			if err := json.Unmarshal(resp.Body(), &run); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			if addonBackupStatusOutput == "json" {
				return jsonOut(run)
			}
			fmt.Printf("%s %s: %s\n  started:  %s\n  finished: %s\n", run.Kind, run.Name, run.Phase, orDash(run.StartedAt), orDash(run.FinishedAt))
			if run.Message != "" {
				fmt.Printf("  reason:   %s\n", run.Message)
			}
			return nil
		}
		resp, err := api.ListAddonBackupJobs(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var out struct {
			Jobs []jobRun `json:"jobs"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if addonBackupStatusOutput == "json" {
			return jsonOut(out.Jobs)
		}
		if len(out.Jobs) == 0 {
			fmt.Println("No recent backup, restore or drill jobs.")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"JOB", "KIND", "TRIGGER", "PHASE", "STARTED", "FINISHED"})
		t.SetAutoWrapText(false)
		for _, r := range out.Jobs {
			t.Append([]string{r.Name, r.Kind, r.Trigger, r.Phase, orDash(r.StartedAt), orDash(r.FinishedAt)})
		}
		t.Render()
		for _, r := range out.Jobs {
			if r.Phase == "Running" && r.Message != "" {
				fmt.Printf("%s is waiting: %s\n", r.Name, r.Message)
			}
		}
		return nil
	},
}

func init() {
	addonBackupCmd.AddCommand(addonBackupStatusCmd)
	addonBackupStatusCmd.Flags().StringVarP(&addonBackupStatusOutput, "output", "o", "table", "output format [table, json]")
	addonBackupRunCmd.Flags().BoolVar(&addonBackupRunWait, "wait", false, "block until the backup ends; exit non-zero on failure")
	addonBackupRunCmd.Flags().DurationVar(&addonBackupWaitTimeout, "timeout", 2*time.Hour, "how long --wait waits")
	addonBackupRunCmd.Flags().StringVarP(&addonBackupRunOutput, "output", "o", "table", "output format [table, json]")
	addonBackupRestoreCmd.Flags().BoolVar(&addonBackupRestoreWait, "wait", false, "block until the restore ends; exit non-zero on failure")
	addonBackupRestoreCmd.Flags().DurationVar(&addonBackupRestoreTimeout, "timeout", 8*time.Hour, "how long --wait waits")
	addonBackupRestoreCmd.Flags().StringVarP(&addonBackupRestoreOutput, "output", "o", "table", "output format [table, json]")
}
