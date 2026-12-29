package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	addonUpgradeTo       string
	addonUpgradeInto     string
	addonUpgradeVariant  string
	addonUpgradeSize     string
	addonUpgradeStorage  string
	addonUpgradeHA       bool
	addonUpgradeWait     bool
	addonUpgradeYes      bool
	addonUpgradeTimeout  time.Duration
	addonUpgradeReplace  kusoApi.AddonReplace
	addonUpgradeOutput   string
	addonUpgradeStOutput string
	addonUpgradeSwOutput string
	addonUpgradeRbOutput string
)

type addonUpgrade struct {
	Phase          string   `json:"phase"`
	SourceAddon    string   `json:"sourceAddon"`
	TargetAddon    string   `json:"targetAddon"`
	SourceVersion  string   `json:"sourceVersion"`
	TargetVersion  string   `json:"targetVersion"`
	TargetHA       bool     `json:"targetHA,omitempty"`
	Busy           bool     `json:"busy"`
	SourceReadOnly bool     `json:"sourceReadOnly,omitempty"`
	Since          string   `json:"since"`
	Job            string   `json:"job,omitempty"`
	Message        string   `json:"message,omitempty"`
	Tables         *int64   `json:"tables,omitempty"`
	Rows           *int64   `json:"rows,omitempty"`
	Drift          bool     `json:"drift,omitempty"`
	Services       []string `json:"services,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
	Blockers       []string `json:"blockers"`
	HoldsData      bool     `json:"holdsData,omitempty"`
	Snapshot       string   `json:"snapshot,omitempty"`
}

func renderAddonUpgrade(w io.Writer, project string, u addonUpgrade) {
	kind := "Postgres"
	if u.TargetHA {
		kind = "HA Postgres"
	}
	fmt.Fprintf(w, "upgrade:   %s (Postgres %s) → %s (%s %s)\n", u.SourceAddon, orDash(u.SourceVersion), u.TargetAddon, kind, u.TargetVersion)
	fmt.Fprintf(w, "state:     %s\n", u.Phase)
	if u.Message != "" {
		fmt.Fprintf(w, "           %s\n", u.Message)
	}
	if u.Tables != nil && u.Rows != nil {
		how := "every table, sequence and object count matches"
		if u.Drift {
			how = "the old database changed while it was copied; the switch copies again"
		}
		fmt.Fprintf(w, "copied:    %d tables, %d rows (%s)\n", *u.Tables, *u.Rows, how)
	}
	if len(u.Services) > 0 {
		fmt.Fprintf(w, "services:  %s\n", strings.Join(u.Services, ", "))
	}
	if u.Snapshot != "" {
		fmt.Fprintf(w, "waiting:   for the backup of what %s holds (Job %s)\n", u.TargetAddon, u.Snapshot)
	}
	for _, m := range u.Warnings {
		fmt.Fprintf(w, "note:      %s\n", m)
	}
	for _, b := range u.Blockers {
		fmt.Fprintf(w, "blocked:   %s\n", b)
	}
	switch u.Phase {
	case "copied":
		if len(u.Blockers) == 0 {
			fmt.Fprintf(w, "next:      kuso project addon upgrade switch %s %s\n", project, u.SourceAddon)
		}
	case "failed":
		fmt.Fprintf(w, "next:      fix the cause, then run the same 'kuso project addon upgrade' again, or delete %s\n", u.TargetAddon)
	case "switch-failed":
		if u.SourceReadOnly {
			fmt.Fprintf(w, "next:      nothing moved, but %s still refuses writes; kuso makes it writable on its own, usually within seconds\n", u.SourceAddon)
			break
		}
		fmt.Fprintf(w, "next:      nothing moved and %s is writable; fix the cause and run the switch again\n", u.SourceAddon)
	case "rolled-back":
		fmt.Fprintf(w, "next:      %s still holds what was written to it since the switch. Copying or switching again erases that and needs --confirm-replace %s.\n", u.TargetAddon, u.TargetAddon)
	case "switched":
		fmt.Fprintf(w, "next:      check the app. %s is kept, read-only: 'kuso project addon upgrade rollback %s %s' goes back, deleting it ends the upgrade. Change kuso.yml to %s too.\n", u.SourceAddon, project, u.SourceAddon, u.TargetAddon)
	}
}

func decodeAddonUpgrade(resp *resty.Response, err error) (addonUpgrade, error) {
	var u addonUpgrade
	if err := checkRespErr(resp, err); err != nil {
		return u, err
	}
	if err := json.Unmarshal(resp.Body(), &u); err != nil {
		return u, fmt.Errorf("decode: %w", err)
	}
	return u, nil
}

// addonUpgradeFailed: the phase is an end state a script must not read as
// success.
func addonUpgradeFailed(phase string) bool { return phase == "failed" || phase == "switch-failed" }

// finishAddonUpgrade prints u, after waiting for it with --wait. A failed
// end state is the command's error.
func finishAddonUpgrade(project string, u addonUpgrade, output string) error {
	if addonUpgradeWait && u.Busy {
		last := ""
		err := newPoller(5*time.Second, addonUpgradeTimeout, 12).run("addon upgrade", func() (*resty.Response, error) {
			return api.GetAddonUpgrade(project, u.TargetAddon)
		}, func(body []byte) (bool, error) {
			var next addonUpgrade
			if err := json.Unmarshal(body, &next); err != nil {
				return false, fmt.Errorf("decode: %w", err)
			}
			u = next
			if line := strings.TrimSpace(u.Phase + " " + u.Message); line != last && output != "json" {
				last = line
				fmt.Println(line)
			}
			return !u.Busy, nil
		})
		if err != nil {
			return err
		}
	}
	if output == "json" {
		if err := jsonOut(u); err != nil {
			return err
		}
	} else {
		renderAddonUpgrade(os.Stdout, project, u)
	}
	if addonUpgradeFailed(u.Phase) {
		return fmt.Errorf("upgrade %s: %s", u.Phase, orDash(u.Message))
	}
	return nil
}

var addonUpgradeCmd = &cobra.Command{
	Use:   "upgrade <project> <addon> --into <new-addon>",
	Short: "Copy a Postgres addon into a new one (newer major, bigger disk, other variant, HA)",
	Long: `Creates a NEW addon with the same settings and copies the database into it,
then compares the two: exact row counts of every table, every sequence, and
counts of constraints, triggers, functions and large objects. The old addon
keeps serving and is not touched. Nothing is switched.

'upgrade switch' then makes the old database read-only, copies it once more,
compares again, and moves every service and cron to the new addon. Writes
fail from the start of the switch until services have restarted on the new
addon; the first copy shows how long that takes. If the final copy fails or
does not match, the old database is made writable again and nothing moves.
'upgrade rollback' goes back afterwards.

--ha makes the new addon an HA cluster (see docs/ADDON_HA.md); it is ready to
switch to once all its instances are up.

--to defaults to the version it runs, for moving to a bigger disk, another
variant or HA. Not copied: extra roles and grants, database settings, point-in-time
recovery and the public TCP endpoint. Single-node Postgres that kuso runs.

Run it again with the same --into to copy again. After a rollback the new
addon holds what services wrote to it; copying or switching again erases that,
so both need --confirm-replace <new-addon> and back the data up first.`,
	Example: `  kuso project addon upgrade myproj db --to 17 --into db17 --wait
  kuso project addon upgrade myproj db --into db-big --storage-size 100Gi
  kuso project addon upgrade switch myproj db --wait
  kuso project addon upgrade rollback myproj db --wait`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if addonUpgradeInto == "" {
			return fmt.Errorf("--into <new-addon> is required")
		}
		req := kusoApi.AddonUpgradeRequest{To: addonUpgradeTo, Into: addonUpgradeInto, AddonReplace: addonUpgradeReplace}
		for flag, set := range map[string]func(){
			"variant":      func() { req.Variant = &addonUpgradeVariant },
			"size":         func() { req.Size = &addonUpgradeSize },
			"storage-size": func() { req.StorageSize = &addonUpgradeStorage },
			"ha":           func() { req.HA = addonUpgradeHA },
		} {
			if cmd.Flags().Changed(flag) {
				set()
			}
		}
		u, err := decodeAddonUpgrade(api.StartAddonUpgrade(args[0], args[1], req))
		if err != nil {
			return fmt.Errorf("addon upgrade: %w", err)
		}
		return finishAddonUpgrade(args[0], u, addonUpgradeOutput)
	},
}

var addonUpgradeStatusCmd = &cobra.Command{
	Use:   "status <project> <addon>",
	Short: "Show an addon's upgrade (either addon's name)",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		u, err := decodeAddonUpgrade(api.GetAddonUpgrade(args[0], args[1]))
		if err != nil {
			return fmt.Errorf("addon upgrade: %w", err)
		}
		return finishAddonUpgrade(args[0], u, addonUpgradeStOutput)
	},
}

var addonUpgradeSwitchCmd = &cobra.Command{
	Use:   "switch <project> <addon>",
	Short: "Move every service to the upgraded addon (brief write outage)",
	Long: `Makes the old database read-only, copies it once more, compares, and moves
every service and cron of the project to the new addon. Asks for
confirmation; pass --yes to skip it. After a rollback the new addon holds what
services wrote to it; switching again erases that, so it also needs
--confirm-replace <new-addon> and backs the data up first.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonUpgradeYes, fmt.Sprintf(
			"Switch %s/%s? Writes fail until the final copy is done and services have restarted.", args[0], args[1])); err != nil {
			return err
		}
		u, err := decodeAddonUpgrade(api.SwitchAddonUpgrade(args[0], args[1], addonUpgradeReplace))
		if err != nil {
			return fmt.Errorf("addon upgrade switch: %w", err)
		}
		return finishAddonUpgrade(args[0], u, addonUpgradeSwOutput)
	},
}

var addonUpgradeRollbackCmd = &cobra.Command{
	Use:   "rollback <project> <addon>",
	Short: "Move every service back to the old addon",
	Long: `Makes the old database writable and moves every service back to it. What
services wrote to the new addon since the switch is NOT copied back; it stays
in the new addon. Asks for confirmation; pass --yes to skip it.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonUpgradeYes, fmt.Sprintf(
			"Put every service of %s back on the old addon? Data written since the switch stays behind in the new one.", args[0])); err != nil {
			return err
		}
		u, err := decodeAddonUpgrade(api.RollbackAddonUpgrade(args[0], args[1]))
		if err != nil {
			return fmt.Errorf("addon upgrade rollback: %w", err)
		}
		return finishAddonUpgrade(args[0], u, addonUpgradeRbOutput)
	},
}

func init() {
	projectAddonCmd.AddCommand(addonUpgradeCmd)
	addonUpgradeCmd.AddCommand(addonUpgradeStatusCmd, addonUpgradeSwitchCmd, addonUpgradeRollbackCmd)
	f := addonUpgradeCmd.Flags()
	f.BoolVar(&addonUpgradeHA, "ha", false, "make the new addon an HA cluster: three servers with automatic failover")
	f.StringVar(&addonUpgradeTo, "to", "", "Postgres major to move to: 16, 17 or 18 (default: the one it runs)")
	f.StringVar(&addonUpgradeInto, "into", "", "name of the new addon")
	f.StringVar(&addonUpgradeVariant, "variant", "", "standard|pgvector|postgis (default: the same)")
	f.StringVar(&addonUpgradeSize, "size", "", "tiny|small|medium|large (default: the same)")
	f.StringVar(&addonUpgradeStorage, "storage-size", "", "disk of the new addon, e.g. 100Gi (default: the same)")
	for cmd, out := range map[*cobra.Command]*string{
		addonUpgradeCmd: &addonUpgradeOutput, addonUpgradeStatusCmd: &addonUpgradeStOutput,
		addonUpgradeSwitchCmd: &addonUpgradeSwOutput, addonUpgradeRollbackCmd: &addonUpgradeRbOutput,
	} {
		cmd.Flags().StringVarP(out, "output", "o", "table", "output format [table, json]")
		cmd.Flags().BoolVar(&addonUpgradeWait, "wait", false, "block until the server is done; exit non-zero if it failed")
		cmd.Flags().DurationVar(&addonUpgradeTimeout, "timeout", 6*time.Hour, "how long --wait waits")
	}
	for _, cmd := range []*cobra.Command{addonUpgradeCmd, addonUpgradeSwitchCmd} {
		cmd.Flags().StringVar(&addonUpgradeReplace.ConfirmReplace, "confirm-replace", "", "the new addon's name: erase the data services wrote to it after an earlier switch")
		cmd.Flags().BoolVar(&addonUpgradeReplace.SkipSnapshot, "skip-snapshot", false, "don't back that data up first")
	}
	for _, cmd := range []*cobra.Command{addonUpgradeSwitchCmd, addonUpgradeRollbackCmd} {
		cmd.Flags().BoolVarP(&addonUpgradeYes, "yes", "y", false, "skip the confirmation prompt")
	}
}
