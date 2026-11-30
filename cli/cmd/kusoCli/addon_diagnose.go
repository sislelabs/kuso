package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	addonLogsTail   int
	addonLogsOut    string
	addonEventsOut  string
	addonRestartYes bool
)

var addonLogsCmd = &cobra.Command{
	Use:   "logs <project> <name>",
	Short: "Show an addon's recent log lines, including the run before a restart",
	Long: `Show the last lines each of the addon's containers logged: why a database
won't boot. Values of the addon's own connection secret are masked. Needs
editor access on the project.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.AddonLogs(args[0], args[1], addonLogsTail)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("addon logs: %w", err)
		}
		var data struct {
			Logs []struct {
				Pod       string   `json:"pod"`
				Container string   `json:"container"`
				Previous  bool     `json:"previous,omitempty"`
				Lines     []string `json:"lines"`
				Error     string   `json:"error,omitempty"`
			} `json:"logs"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if addonLogsOut == "json" {
			return jsonOut(data.Logs)
		}
		if len(data.Logs) == 0 {
			fmt.Printf("addon %s/%s: no pods, so no logs\n", args[0], args[1])
			return nil
		}
		for _, l := range data.Logs {
			run := ""
			if l.Previous {
				run = " (before its last restart)"
			}
			fmt.Printf("==> %s %s%s\n", l.Pod, l.Container, run)
			if l.Error != "" {
				fmt.Println(l.Error)
			}
			for _, line := range l.Lines {
				fmt.Println(line)
			}
		}
		return nil
	},
}

var addonEventsCmd = &cobra.Command{
	Use:   "events <project> <name>",
	Short: "List recent kube events for an addon's pods, workload and volume",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.AddonEvents(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("addon events: %w", err)
		}
		var data struct {
			Events []struct {
				Type      string `json:"type"`
				Reason    string `json:"reason"`
				Message   string `json:"message"`
				Summary   string `json:"summary,omitempty"`
				Object    string `json:"object"`
				Count     int32  `json:"count"`
				FirstSeen string `json:"firstSeen,omitempty"`
				LastSeen  string `json:"lastSeen,omitempty"`
			} `json:"events"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if addonEventsOut == "json" {
			return jsonOut(data.Events)
		}
		if len(data.Events) == 0 {
			fmt.Println("no recent events")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"AGE", "TYPE", "REASON", "OBJECT", "COUNT", "MESSAGE"})
		for _, e := range data.Events {
			msg := e.Summary
			if msg == "" {
				msg = e.Message
			}
			t.Append([]string{relativeAge(e.LastSeen), e.Type, e.Reason, e.Object, fmt.Sprint(e.Count), msg})
		}
		t.Render()
		return nil
	},
}

var addonRestartCmd = &cobra.Command{
	Use:   "restart <project> <name>",
	Short: "Restart an addon's pods; its data stays",
	Long: `Replace the addon's pods that aren't ready, or roll the whole addon when
every pod is. Clients reconnect; a single-pod addon is unavailable until its
pod is back. The data volume is kept.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonRestartYes, fmt.Sprintf("Restart addon %s/%s? Clients lose their connections until its pods are back.", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.RestartAddon(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("restart addon: %w", err)
		}
		var data struct {
			Restarted []string `json:"restarted"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		fmt.Printf("restarting %s; follow it with 'kuso project addon pods %s %s'\n", strings.Join(data.Restarted, ", "), args[0], args[1])
		return nil
	},
}

func init() {
	projectAddonCmd.AddCommand(addonLogsCmd, addonEventsCmd, addonRestartCmd)
	addonLogsCmd.Flags().IntVar(&addonLogsTail, "tail", 100, "lines per container (max 1000)")
	addonLogsCmd.Flags().StringVarP(&addonLogsOut, "output", "o", "text", "output format [text, json]")
	addonEventsCmd.Flags().StringVarP(&addonEventsOut, "output", "o", "table", "output format [table, json]")
	addonRestartCmd.Flags().BoolVarP(&addonRestartYes, "yes", "y", false, "skip the confirmation prompt")
}
