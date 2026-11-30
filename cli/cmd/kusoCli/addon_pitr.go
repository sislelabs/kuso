package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	pitrStatusOutput  string
	pitrRestoreOutput string
	pitrDisableYes    bool
	pitrPurgeYes      bool
	pitrPurgeOutput   string
	pitrRestoreTo     string
	pitrRestoreInto   string
	pitrRestoreWait   bool
	pitrTimeout       time.Duration
)

type pitrWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type pitrRestoreResult struct {
	Phase         string `json:"phase"`
	SourceAddon   string `json:"sourceAddon"`
	TargetTime    string `json:"targetTime"`
	RecoveredTo   string `json:"recoveredTo"`
	ReplayedToEnd bool   `json:"replayedToEnd"`
	Message       string `json:"message"`
}

type pitrStatus struct {
	Enabled          bool               `json:"enabled"`
	Supported        bool               `json:"supported"`
	Reason           string             `json:"reason"`
	State            string             `json:"state"`
	Detail           string             `json:"detail"`
	LastArchivedAt   string             `json:"lastArchivedAt"`
	LastBaseBackupAt string             `json:"lastBaseBackupAt"`
	Windows          []pitrWindow       `json:"windows"`
	Restore          *pitrRestoreResult `json:"restore"`
}

func renderPITRStatus(w io.Writer, st pitrStatus) {
	if r := st.Restore; r != nil {
		fmt.Fprintf(w, "restored from:     %s to %s (%s)\n", r.SourceAddon, r.TargetTime, r.Phase)
		if r.Phase == "done" {
			fmt.Fprintf(w, "last transaction:  %s\n", orDash(r.RecoveredTo))
		}
		if r.Message != "" {
			fmt.Fprintf(w, "                   %s\n", r.Message)
		}
	}
	if !st.Supported {
		fmt.Fprintf(w, "state:             %s\n", st.Reason)
		return
	}
	fmt.Fprintf(w, "state:             %s\n", st.State)
	if st.Detail != "" {
		fmt.Fprintf(w, "                   %s\n", st.Detail)
	}
	if st.Enabled {
		fmt.Fprintf(w, "archived up to:    %s\n", orDash(st.LastArchivedAt))
		fmt.Fprintf(w, "last base backup:  %s\n", orDash(st.LastBaseBackupAt))
	}
	if len(st.Windows) == 0 {
		fmt.Fprintln(w, "restorable:        nothing yet")
		return
	}
	for _, win := range st.Windows {
		fmt.Fprintf(w, "restorable:        %s  to  %s\n", win.Start, win.End)
	}
}

func fetchPITR(project, addon string) (pitrStatus, error) {
	var st pitrStatus
	resp, err := api.GetAddonPITR(project, addon)
	if err := checkRespErr(resp, err); err != nil {
		return st, err
	}
	if err := json.Unmarshal(resp.Body(), &st); err != nil {
		return st, fmt.Errorf("decode: %w", err)
	}
	return st, nil
}

var addonPITRCmd = &cobra.Command{
	Use:   "pitr",
	Short: "Point-in-time recovery for a Postgres addon",
	Long: `Continuous WAL archiving to the backup bucket, so a database can be
restored to any second of its recovery window. Single-node Postgres 16-18
addons that kuso runs. Scheduled dumps are separate and keep running.`,
}

var addonPITREnableCmd = &cobra.Command{
	Use:   "enable <project> <addon>",
	Short: "Start archiving WAL (does not restart the database)",
	Long: `Starts a small archiver next to the addon. The database is not restarted.
Costs one extra pod, a 2Gi spool volume, and bucket space for daily base
backups plus WAL, kept for the addon's backup retention. The first restorable
time is when the first base backup finishes.`,
	Example: "  kuso addon-backup pitr enable myproj db",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.SetAddonPITR(args[0], args[1], true)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("point-in-time recovery on for %s/%s; see 'kuso addon-backup pitr status %s %s'\n", args[0], args[1], args[0], args[1])
		return nil
	},
}

var addonPITRDisableCmd = &cobra.Command{
	Use:   "disable <project> <addon>",
	Short: "Stop archiving WAL (already archived times stay restorable)",
	Long: `Stops the archiver and removes its replication role and slot from the
database. Retention stops with it: what is already archived stays in the
bucket until 'pitr purge' deletes it or a later 'pitr enable' prunes it.
Asks for confirmation; pass --yes to skip it.`,
	Example: "  kuso addon-backup pitr disable myproj db",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(pitrDisableYes, fmt.Sprintf(
			"Stop point-in-time recovery of %s/%s? Changes from now on can't be recovered to a point in time.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.SetAddonPITR(args[0], args[1], false)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("point-in-time recovery off for %s/%s\n", args[0], args[1])
		return nil
	},
}

var addonPITRPurgeCmd = &cobra.Command{
	Use:   "purge <project> <addon>",
	Short: "Delete the archive left behind after 'pitr disable'",
	Long: `Deletes every base backup and WAL segment archived for the addon. Refused
while archiving is on or a restore still reads the archive. Scheduled dumps
are not touched. Project admins only. Asks you to type the addon's name; pass
--yes to skip that.`,
	Example: "  kuso addon-backup pitr purge myproj db",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmTypedName(pitrPurgeYes, args[1], fmt.Sprintf(
			"Delete the whole recovery archive of %s/%s? It can't be restored to a point in time after this.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.PurgeAddonPITR(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var out struct {
			Objects int   `json:"objects"`
			Bytes   int64 `json:"bytes"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if pitrPurgeOutput == "json" {
			return jsonOut(out)
		}
		fmt.Printf("deleted %d objects (%.1f MB) of %s/%s\n", out.Objects, float64(out.Bytes)/1e6, args[0], args[1])
		return nil
	},
}

var addonPITRStatusCmd = &cobra.Command{
	Use:     "status <project> <addon>",
	Short:   "Show archiving state and the restorable times",
	Example: "  kuso addon-backup pitr status myproj db",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		st, err := fetchPITR(args[0], args[1])
		if err != nil {
			return err
		}
		if pitrStatusOutput == "json" {
			return jsonOut(st)
		}
		renderPITRStatus(os.Stdout, st)
		return nil
	},
}

// pitrRestoreOutcome turns an ended restore into the command's result.
func pitrRestoreOutcome(project, into string, r pitrRestoreResult) (string, error) {
	if r.Phase == "failed" {
		return "", fmt.Errorf("restore into %s/%s FAILED: %s", project, into, orDash(r.Message))
	}
	at := r.RecoveredTo
	if at == "" {
		at = "the base backup (no later transaction)"
	}
	return fmt.Sprintf("restored %s to %s as %s/%s; last transaction in the copy: %s. Nothing uses it until you subscribe a service.",
		r.SourceAddon, r.TargetTime, project, into, at), nil
}

var addonPITRRestoreCmd = &cobra.Command{
	Use:   "restore <project> <addon> --to <time> --into <new-addon>",
	Short: "Create a new addon with the data as it was at a time",
	Long: `Creates a NEW addon holding the source's data as of --to (RFC 3339). The
source is never touched, and no service is subscribed to the copy. The copy
has the same version, size, storage and database name, its own password, and
point-in-time recovery off. --wait blocks until the restore has ended and the
new addon accepts connections.`,
	Example: `  kuso addon-backup pitr restore myproj db --to 2026-11-30T14:32:07Z --into db-restored --wait
  kuso addon-backup pitr restore myproj db --to 2026-11-30T16:32:07+02:00 --into db-restored`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if pitrRestoreTo == "" || pitrRestoreInto == "" {
			return fmt.Errorf("--to and --into are required")
		}
		if _, err := time.Parse(time.RFC3339, pitrRestoreTo); err != nil {
			return fmt.Errorf("--to must be RFC 3339 with a zone, e.g. 2026-11-30T14:32:07Z")
		}
		resp, err := api.RestoreAddonPITR(args[0], args[1], kusoApi.PITRRestoreRequest{TargetTime: pitrRestoreTo, Into: pitrRestoreInto})
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var started struct {
			Addon      string `json:"addon"`
			TargetTime string `json:"targetTime"`
			Phase      string `json:"phase"`
		}
		if err := json.Unmarshal(resp.Body(), &started); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if !pitrRestoreWait {
			if pitrRestoreOutput == "json" {
				return jsonOut(started)
			}
			fmt.Printf("restoring %s/%s to %s into new addon %s; follow it with 'kuso addon-backup pitr status %s %s'\n",
				args[0], args[1], started.TargetTime, started.Addon, args[0], started.Addon)
			return nil
		}
		deadline := time.Now().Add(pitrTimeout)
		last := ""
		for {
			st, err := fetchPITR(args[0], started.Addon)
			if err != nil {
				return fmt.Errorf("restore status: %w", err)
			}
			if st.Restore == nil {
				return fmt.Errorf("%s/%s is not a restored addon", args[0], started.Addon)
			}
			if st.Restore.Phase != "running" {
				msg, err := pitrRestoreOutcome(args[0], started.Addon, *st.Restore)
				if err != nil {
					return err
				}
				// The restored database restarts once more as a normal addon.
				if err := waitAddonLive(args[0], started.Addon, 10*time.Minute); err != nil {
					return fmt.Errorf("restored, but the new addon is not up: %w", err)
				}
				if pitrRestoreOutput == "json" {
					return jsonOut(st.Restore)
				}
				fmt.Println(msg)
				return nil
			}
			if st.Restore.Message != last {
				last = st.Restore.Message
				if last != "" && pitrRestoreOutput != "json" {
					fmt.Println(last)
				}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("restore still running after %s; check 'kuso addon-backup pitr status %s %s'", pitrTimeout, args[0], started.Addon)
			}
			time.Sleep(5 * time.Second)
		}
	},
}

func init() {
	addonBackupCmd.AddCommand(addonPITRCmd)
	addonPITRCmd.AddCommand(addonPITREnableCmd, addonPITRDisableCmd, addonPITRStatusCmd, addonPITRRestoreCmd, addonPITRPurgeCmd)
	addonPITRDisableCmd.Flags().BoolVarP(&pitrDisableYes, "yes", "y", false, "skip the confirmation prompt")
	addonPITRPurgeCmd.Flags().BoolVarP(&pitrPurgeYes, "yes", "y", false, "skip the confirmation prompt")
	addonPITRPurgeCmd.Flags().StringVarP(&pitrPurgeOutput, "output", "o", "table", "output format [table, json]")
	addonPITRStatusCmd.Flags().StringVarP(&pitrStatusOutput, "output", "o", "table", "output format [table, json]")
	addonPITRRestoreCmd.Flags().StringVar(&pitrRestoreTo, "to", "", "time to restore to, RFC 3339 (e.g. 2026-11-30T14:32:07Z)")
	addonPITRRestoreCmd.Flags().StringVar(&pitrRestoreInto, "into", "", "name of the new addon to create")
	addonPITRRestoreCmd.Flags().BoolVar(&pitrRestoreWait, "wait", false, "block until the restore finishes")
	addonPITRRestoreCmd.Flags().DurationVar(&pitrTimeout, "timeout", 6*time.Hour, "how long --wait waits")
	addonPITRRestoreCmd.Flags().StringVarP(&pitrRestoreOutput, "output", "o", "table", "output format [table, json]")
}
