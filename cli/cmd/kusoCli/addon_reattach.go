package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

type retainedAddon struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Version      string   `json:"version"`
	DeletedAt    string   `json:"deletedAt"`
	Volumes      []string `json:"volumes"`
	NeedsAdmin   bool     `json:"needsAdmin"`
	NeedsVersion bool     `json:"needsVersion"`
	NeedsKind    bool     `json:"needsKind,omitempty"`
}

func (r retainedAddon) note() string {
	switch {
	case r.NeedsKind:
		return "instance admin, with --kind and --version (its connection Secret is gone)"
	case r.NeedsVersion:
		return "instance admin, with --version"
	case r.NeedsAdmin:
		return "instance admin"
	}
	return "project admin"
}

var addonRetainedOutput string

var addonRetainedCmd = &cobra.Command{
	Use:     "retained <project>",
	Aliases: []string{"deleted"},
	Short:   "List deleted addons whose data was kept",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListRetainedAddons(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var items []retainedAddon
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if addonRetainedOutput == "json" {
			return jsonOut(items)
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"NAME", "KIND", "VERSION", "DELETED", "VOLUMES", "REATTACH NEEDS"})
		for _, r := range items {
			t.Append([]string{r.Name, r.Kind, r.Version, r.DeletedAt, strings.Join(r.Volumes, " "), r.note()})
		}
		t.Render()
		return nil
	},
}

var addonReattachReq kusoApi.ReattachAddonRequest

var addonReattachCmd = &cobra.Command{
	Use:   "reattach <project> <name>",
	Short: "Bring a deleted addon back over the data its delete kept",
	Long: `Bring a deleted addon back: same settings, same data volume, same password and
backup key. Services are not re-subscribed; do that with
'kuso project addon subscribe'.

The settings come from what kuso recorded at delete time. An addon deleted
before kuso recorded them needs --version (the engine version that wrote the
data) and an instance admin. The same goes for data left by an earlier project
of the same name. Public TCP stays off.

Its older backups are listed again once an instance admin adopts them:

  kuso api POST admin/backups/adopt -f project=<project> -f addon=<project>-<name> -f confirm=<project>/<project>-<name>`,
	Example: `  kuso project addon retained shop
  kuso project addon reattach shop db --confirm db`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if addonReattachReq.Confirm != args[1] {
			return fmt.Errorf("this mounts the kept data of %q again; re-run with --confirm %s", args[1], args[1])
		}
		resp, err := api.ReattachAddon(args[0], args[1], addonReattachReq)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("reattach addon: %w", err)
		}
		fmt.Printf("addon %s/%s is back over its kept data\n", args[0], args[1])
		if warn := resp.Header().Get("X-Kuso-Warning"); warn != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+warn)
		}
		printAddonMounts(cmd.OutOrStdout(), args[0], strings.TrimPrefix(args[1], args[0]+"-"))
		return waitAddonIfAsked(args[0], args[1])
	},
}

func init() {
	projectAddonCmd.AddCommand(addonRetainedCmd, addonReattachCmd)
	addonRetainedCmd.Flags().StringVarP(&addonRetainedOutput, "output", "o", "table", "output format [table, json]")
	addAddonWait(addonReattachCmd)
	addonReattachCmd.Flags().StringVar(&addonReattachReq.Confirm, "confirm", "", "repeat the addon's name")
	addonReattachCmd.Flags().StringVar(&addonReattachReq.Kind, "kind", "", "addon kind, when it wasn't recorded")
	addonReattachCmd.Flags().StringVar(&addonReattachReq.Version, "version", "", "engine version that wrote the data, when it wasn't recorded")
	addonReattachCmd.Flags().StringVar(&addonReattachReq.Database, "database", "", "database name, when it wasn't recorded")
}
