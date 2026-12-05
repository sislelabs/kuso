package kusoCli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	backupAdoptEnv string
	backupAdoptYes bool
)

var addonBackupAdoptCmd = &cobra.Command{
	Use:   "adopt <project> <addon>",
	Short: "Give an addon the backups an earlier addon of the same name left (instance admin)",
	Long: `After a reinstall, or when a project reuses a deleted project's name, the
backups the earlier addon stored stay hidden from the new one. adopt hands
them to the addon that lives under that name now, so 'kuso addon-backup list'
and restore see them again. With --env it does the same for a service
environment's volume backups (then <addon> is ignored; pass -). Instance
admin only; audited.`,
	Example: `  kuso addon-backup adopt shop db --yes
  kuso addon-backup adopt shop - --env shop-web-production --yes`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project := args[0]
		body := map[string]string{"project": project}
		what := ""
		if backupAdoptEnv != "" {
			body["environment"] = backupAdoptEnv
			what = "environment " + backupAdoptEnv
			body["confirm"] = project + "/" + backupAdoptEnv
		} else {
			addon := project + "-" + strings.TrimPrefix(args[1], project+"-")
			body["addon"] = addon
			what = "addon " + addon
			body["confirm"] = project + "/" + addon
		}
		if err := confirmDestructive(backupAdoptYes, fmt.Sprintf("Give %s every backup stored under its name, including ones an earlier owner left?", what)); err != nil {
			return err
		}
		raw, _ := json.Marshal(body)
		resp, err := api.RawPost("/api/admin/backups/adopt", raw, "application/json")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("adopt backups: %w", err)
		}
		var out struct {
			Prefix      string `json:"prefix"`
			PreviousUID string `json:"previousUID"`
		}
		_ = json.Unmarshal(resp.Body(), &out)
		fmt.Printf("%s now owns the backups under %s", what, out.Prefix)
		if out.PreviousUID != "" {
			fmt.Printf(" (they belonged to %s)", out.PreviousUID)
		}
		fmt.Println()
		return nil
	},
}

var nodeConsumersCmd = &cobra.Command{
	Use:   "consumers <node>",
	Short: "What uses a node's CPU, memory and disk right now (instance admin)",
	Long: `Rank the services, addons, crons and builds by what they use on one node,
from the node's own stats, and list the volumes pinned to it. Run it before
'kuso node remove' to see what moves.`,
	Example: `  kuso node consumers worker-2
  kuso node consumers worker-2 -o json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RawGet("/api/kubernetes/nodes/" + url.PathEscape(args[0]) + "/consumers")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("node consumers: %w", err)
		}
		type consumer struct {
			Kind    string `json:"kind"`
			Project string `json:"project"`
			Name    string `json:"name"`
			Pods    int    `json:"pods"`
			Value   uint64 `json:"value"`
		}
		type resource struct {
			Used         uint64     `json:"used"`
			Consumers    []consumer `json:"consumers"`
			Unattributed uint64     `json:"unattributed"`
		}
		var out struct {
			Consumers struct {
				CPU    resource `json:"cpu"`
				Memory resource `json:"memory"`
				Disk   resource `json:"disk"`
			} `json:"consumers"`
			Volumes []struct {
				Kind    string `json:"kind"`
				Project string `json:"project"`
				Owner   string `json:"owner"`
				Size    string `json:"size"`
			} `json:"volumes"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			_, err := fmt.Fprintln(os.Stdout, string(resp.Body()))
			return err
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"RESOURCE", "KIND", "PROJECT", "NAME", "PODS", "USE"})
		for _, r := range []struct {
			name string
			res  resource
			unit func(uint64) string
		}{
			{"cpu", out.Consumers.CPU, func(v uint64) string { return fmt.Sprintf("%dm", v) }},
			{"memory", out.Consumers.Memory, func(v uint64) string { return humanBytes(int64(v)) }},
			{"disk", out.Consumers.Disk, func(v uint64) string { return humanBytes(int64(v)) }},
		} {
			for i, c := range r.res.Consumers {
				if i == 5 {
					break
				}
				t.Append([]string{r.name, c.Kind, c.Project, c.Name, fmt.Sprint(c.Pods), r.unit(c.Value)})
			}
			t.Append([]string{r.name, "", "", "(not in a pod)", "", r.unit(r.res.Unattributed)})
		}
		t.Render()
		if len(out.Volumes) > 0 {
			fmt.Println("\nvolumes pinned to this node:")
			for _, v := range out.Volumes {
				fmt.Printf("  %s %s/%s %s\n", v.Kind, v.Project, v.Owner, v.Size)
			}
		}
		return nil
	},
}

func init() {
	addonBackupCmd.AddCommand(addonBackupAdoptCmd)
	addonBackupAdoptCmd.Flags().StringVar(&backupAdoptEnv, "env", "", "adopt a service environment's volume backups instead (its full name, e.g. shop-web-production)")
	addonBackupAdoptCmd.Flags().BoolVarP(&backupAdoptYes, "yes", "y", false, "skip the confirmation prompt")
	nodeCmd.AddCommand(nodeConsumersCmd)
	nodeConsumersCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
}
