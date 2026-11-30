package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	backupStateFile      string
	backupStateKeyFile   string
	backupStateDryRun    bool
	backupStateOverwrite []string
	backupStateYes       bool
)

var backupStateCmd = &cobra.Command{
	Use:   "state",
	Short: "Download or restore the cluster state: CRs and Secrets (admin)",
	Long: `The control-plane database dump holds no kube objects. The cluster state
archive does: every project, service, environment, addon and cron, and the
Secrets behind them (the GitHub App, instance DSNs, env values, database
passwords, backup keys). It is sealed with the control-plane backup key.

When the control-plane backup is configured, kuso uploads one a day next to the
dump, under <prefix>/state/.`,
}

var backupStateDownloadCmd = &cobra.Command{
	Use:   "download",
	Short: "Download the sealed cluster state archive",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RawGet("/api/admin/backup/state")
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		out := backupStateFile
		if out == "" {
			out = fmt.Sprintf("kuso-state-%s.json.gz.enc", time.Now().UTC().Format("20060102T150405Z"))
		}
		if err := os.WriteFile(out, resp.Body(), 0o600); err != nil {
			return err
		}
		fmt.Printf("wrote %d bytes to %s (sealed with the control-plane backup key)\n", len(resp.Body()), out)
		return nil
	},
}

type stateReport struct {
	DryRun      bool     `json:"dryRun"`
	Created     []string `json:"created"`
	Unchanged   []string `json:"unchanged"`
	Kept        []string `json:"kept"`
	Overwritten []string `json:"overwritten"`
	Failed      []string `json:"failed"`
}

var backupStateRestoreCmd = &cobra.Command{
	Use:   "restore <file>",
	Short: "Re-create the CRs and Secrets of an archive that are missing here",
	Long: `Re-create what is missing. Nothing that exists is changed: Secrets and CRs with
other content are listed as kept. --overwrite replaces the Secrets it names.

On a rebuilt cluster run this before restoring addon data, and before adding
any addon by hand: the addons come up with their old passwords and backup keys.`,
	Example: `  kuso backup state restore state.json.gz.enc --key-file cp-key --dry-run
  kuso backup state restore state.json.gz.enc --key-file cp-key --overwrite kuso/kuso-instance-shared`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		body, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		if !backupStateDryRun {
			if err := confirmDestructive(backupStateYes, fmt.Sprintf("Create the projects, addons and Secrets of %s that are missing here?", args[0])); err != nil {
				return err
			}
		}
		headers := map[string]string{}
		if backupStateKeyFile != "" {
			k, err := os.ReadFile(backupStateKeyFile)
			if err != nil {
				return fmt.Errorf("read %s: %w", backupStateKeyFile, err)
			}
			headers["X-Kuso-Backup-Key"] = strings.TrimSpace(string(k))
		}
		q := url.Values{}
		if backupStateDryRun {
			q.Set("dryRun", "true")
		}
		if len(backupStateOverwrite) > 0 {
			q.Set("overwrite", strings.Join(backupStateOverwrite, ","))
		}
		path := "/api/admin/restore/state"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		resp, err := api.RawPostWithHeaders(path, body, "application/octet-stream", headers)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var rep stateReport
		if err := json.Unmarshal(resp.Body(), &rep); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		verb := "created"
		if rep.DryRun {
			verb = "would create"
		}
		for _, l := range []struct {
			what  string
			items []string
		}{{verb, rep.Created}, {"overwritten", rep.Overwritten}, {"kept (exists, differs)", rep.Kept}, {"FAILED", rep.Failed}} {
			for _, i := range l.items {
				fmt.Printf("%s: %s\n", l.what, i)
			}
		}
		fmt.Printf("%d %s, %d overwritten, %d unchanged, %d kept, %d failed\n", len(rep.Created), verb, len(rep.Overwritten), len(rep.Unchanged), len(rep.Kept), len(rep.Failed))
		if len(rep.Failed) > 0 {
			return fmt.Errorf("%d object(s) could not be restored; run it again after fixing the cause", len(rep.Failed))
		}
		return nil
	},
}

func init() {
	backupCmd.AddCommand(backupStateCmd)
	backupStateCmd.AddCommand(backupStateDownloadCmd, backupStateRestoreCmd)
	backupStateDownloadCmd.Flags().StringVar(&backupStateFile, "file", "", "destination file")
	backupStateRestoreCmd.Flags().StringVar(&backupStateKeyFile, "key-file", "", "file holding the control-plane backup key the archive was sealed with (default: this cluster's)")
	backupStateRestoreCmd.Flags().BoolVar(&backupStateDryRun, "dry-run", false, "only report what would be created")
	backupStateRestoreCmd.Flags().StringSliceVar(&backupStateOverwrite, "overwrite", nil, "existing Secrets to replace, <namespace>/<name>")
	backupStateRestoreCmd.Flags().BoolVarP(&backupStateYes, "yes", "y", false, "skip the confirmation prompt")
}
