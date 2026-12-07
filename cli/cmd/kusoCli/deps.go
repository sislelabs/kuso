// kuso deps — Renovate dependency bumps: list open bump PRs, queue a run,
// and the instance on/off switch.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var depsCmd = &cobra.Command{
	Use:   "deps",
	Short: "Dependency bump PRs opened by Renovate",
}

var depsListFailing bool

var depsListCmd = &cobra.Command{
	Use:   "list [project]",
	Short: "List open dependency bump PRs and where their checks stand",
	Long: `List open Renovate PRs in the repos of every project you can see, or of
one project.

STATE is green (every check passed), red (a check or kuso's preview build
or deploy check failed), waiting (checks still running, or the preview
deployed but not yet judged) or unchecked (no CI and no preview ran, so
nothing tested the bump). Green bumps merge on the next run when the
project allows automerge for that kind of bump.`,
	Example: `  kuso deps list
  kuso deps list shop --failing -o json`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project := ""
		if len(args) == 1 {
			project = args[0]
		}
		resp, err := api.ListDepsPRs(project, depsListFailing)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("deps list: %w", err)
		}
		var out kusoApi.DepsPRList
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode deps list: %w", err)
		}
		if out.PRs == nil {
			out.PRs = []kusoApi.BumpPR{}
		}
		if out.Errors == nil {
			out.Errors = []kusoApi.DepsRepoError{}
		}
		if outputFormat == "json" {
			return jsonOut(out)
		}
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "warning: %s (%s): %s\n", e.Repo, e.Project, e.Error)
		}
		if len(out.PRs) == 0 {
			fmt.Println("no open bump PRs")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"PROJECT", "REPO", "PR", "BUMP", "STATE", "AGE"})
		for _, p := range out.PRs {
			bump := "minor"
			if p.Major {
				bump = "major"
			}
			t.Append([]string{p.Project, p.Repo, "#" + strconv.Itoa(p.Number), bump, p.State, relativeAge(p.OpenedAt)})
		}
		t.Render()
		return nil
	},
}

var depsRunCmd = &cobra.Command{
	Use:   "run [project] [service]",
	Short: "Bump dependencies now: every project, one project, or one service",
	Long: `Queue a Renovate run now instead of waiting for the daily one. With no
arguments it covers every repo kuso deploys; with a project, that
project's repos; with a project and a service, only the repo that
service builds from.

Green bumps then merge on their own; see 'kuso deps list'. Repos whose
installation already has a run in progress are skipped. Needs instance
admin and the instance switch on (kuso deps settings --enable).`,
	Args: cobra.MaximumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var project, service string
		if len(args) > 0 {
			project = args[0]
		}
		if len(args) > 1 {
			service = args[1]
		}
		resp, err := api.RunDeps(project, service)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("deps run: %w", err)
		}
		fmt.Println("Queued; the run starts within a minute.")
		return nil
	},
}

var (
	depsSettingsEnable  bool
	depsSettingsDisable bool
	depsSettingsHour    int
)

const depsDefaultHourUTC = 3

var depsSettingsCmd = &cobra.Command{
	Use:   "settings",
	Short: "Show or change the instance switch and the daily run hour",
	Long: `Show or change the instance-wide dependency update settings. With no
flags, print them. Changing them needs instance admin.`,
	Example: `  kuso deps settings
  kuso deps settings --enable --hour 4`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		block, err := depsSettingsBlock()
		if err != nil {
			return err
		}
		changed := cmd.Flags().Changed
		if !changed("enable") && !changed("disable") && !changed("hour") {
			printDepsSettings(block)
			return nil
		}
		if changed("hour") {
			if depsSettingsHour < 0 || depsSettingsHour > 23 {
				return fmt.Errorf("--hour must be 0-23 (UTC), got %d", depsSettingsHour)
			}
			block["hourUTC"] = depsSettingsHour
		}
		if changed("enable") {
			block["enabled"] = depsSettingsEnable
		}
		if changed("disable") {
			block["enabled"] = !depsSettingsDisable
		}
		// The server merges top-level settings keys, so sending only this
		// one leaves the rest of the instance config alone.
		resp, err := api.SetInstanceConfig(map[string]any{"dependencyUpdates": block})
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("deps settings: %w", err)
		}
		printDepsSettings(block)
		return nil
	},
}

func depsSettingsBlock() (map[string]any, error) {
	resp, err := api.GetInstanceConfig()
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("read instance config: %w", err)
	}
	var cfg struct {
		Settings struct {
			DependencyUpdates map[string]any `json:"dependencyUpdates"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(resp.Body(), &cfg); err != nil {
		return nil, fmt.Errorf("decode instance config: %w", err)
	}
	if cfg.Settings.DependencyUpdates == nil {
		return map[string]any{}, nil
	}
	return cfg.Settings.DependencyUpdates, nil
}

func printDepsSettings(block map[string]any) {
	enabled, _ := block["enabled"].(bool)
	hour := depsDefaultHourUTC
	switch h := block["hourUTC"].(type) {
	case float64:
		hour = int(h)
	case int:
		hour = h
	}
	state := "off"
	if enabled {
		state = "on"
	}
	fmt.Printf("dependency updates: %s\ndaily run: %02d:00 UTC\n", state, hour)
}

func init() {
	rootCmd.AddCommand(depsCmd)
	depsCmd.AddCommand(depsListCmd, depsRunCmd, depsSettingsCmd)
	depsListCmd.Flags().BoolVar(&depsListFailing, "failing", false, "only red PRs")
	depsListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	depsSettingsCmd.Flags().BoolVar(&depsSettingsEnable, "enable", false, "turn dependency updates on for the instance")
	depsSettingsCmd.Flags().BoolVar(&depsSettingsDisable, "disable", false, "turn dependency updates off for the instance")
	depsSettingsCmd.Flags().IntVar(&depsSettingsHour, "hour", depsDefaultHourUTC, "UTC hour (0-23) of the daily run")
	depsSettingsCmd.MarkFlagsMutuallyExclusive("enable", "disable")
}
