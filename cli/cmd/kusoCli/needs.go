// kuso needs — the "Needs you" list: what to act on across every project
// you can see, most urgent first, each with the command that fixes it.
// kuso fix — run one of those fixes. kuso cost — the monthly estimate.
// kuso capacity — when disks and memory run out at today's growth.

package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	needsProject string
	needsAll     bool
	needsFor     string
)

var needsCmd = &cobra.Command{
	Use:   "needs [project]",
	Short: "What needs you now, most urgent first, with the fix for each",
	Long: `List the things to act on across every project you can see: services
that are down or can't start a new version, failed builds, failing or
missing backups, certificates about to fail, disks and memory filling up,
open alerts, and (for admins) kuso's own state. Each item says what is
wrong, why it matters and the command that fixes it; many have a one-click
fix you can run with 'kuso fix'.

Items close themselves when the problem clears. Hide one with
'kuso needs dismiss <id>' (until it starts over) or snooze it with
--for 1d.`,
	Example: `  kuso needs
  kuso needs shop -o json
  kuso needs dismiss crashing:shop:web:staging --for 1d`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project := needsProject
		if len(args) == 1 {
			if err := refuseSubcommandWord(cmd, args[0]); err != nil {
				return err
			}
			if project != "" && project != args[0] {
				return fmt.Errorf("name the project either as an argument or with --project, not both")
			}
			project = args[0]
		}
		resp, err := api.GetNeeds(project, needsAll)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("needs: %w", err)
		}
		var v kusoApi.NeedsView
		if err := json.Unmarshal(resp.Body(), &v); err != nil {
			return fmt.Errorf("decode needs: %w", err)
		}
		if outputFormat == "json" {
			if v.Items == nil {
				v.Items = []kusoApi.NeedItem{}
			}
			return jsonOut(v)
		}
		renderNeeds(os.Stdout, v)
		return nil
	},
}

func renderNeeds(out io.Writer, v kusoApi.NeedsView) {
	if len(v.Partial) > 0 {
		fmt.Fprintf(out, "note: could not check %s; the list may be missing items\n", strings.Join(v.Partial, ", "))
	}
	if len(v.Items) == 0 {
		fmt.Fprint(out, "nothing needs you")
		if v.Hidden > 0 {
			fmt.Fprintf(out, " (%d dismissed; --all shows them)", v.Hidden)
		}
		fmt.Fprintln(out)
		return
	}
	for i, it := range v.Items {
		if i > 0 {
			fmt.Fprintln(out)
		}
		where := it.Project
		if where == "" {
			where = "kuso"
		}
		hidden := ""
		if it.Hidden != nil {
			hidden = " (dismissed)"
		}
		fmt.Fprintf(out, "%s  %s  [%s]%s\n", strings.ToUpper(it.Severity), it.Title, where, hidden)
		if it.Cause != "" {
			fmt.Fprintf(out, "  why:    %s\n", it.Cause)
		}
		if it.Impact != "" {
			fmt.Fprintf(out, "  impact: %s\n", it.Impact)
		}
		for _, f := range it.Fixes {
			switch {
			case f.CLI != "":
				fmt.Fprintf(out, "  fix:    %s  — %s\n", f.CLI, f.Label)
			case f.Link != "":
				fmt.Fprintf(out, "  fix:    %s (in the web UI: %s)\n", f.Label, f.Link)
			default:
				fmt.Fprintf(out, "  fix:    %s\n", f.Label)
			}
			if f.Note != "" {
				fmt.Fprintf(out, "          %s\n", f.Note)
			}
		}
		fmt.Fprintf(out, "  id:     %s\n", it.ID)
	}
	if v.Total > len(v.Items) {
		fmt.Fprintf(out, "\n%d more not shown\n", v.Total-len(v.Items))
	}
	if v.Hidden > 0 && !needsAll {
		fmt.Fprintf(out, "\n%d dismissed; --all shows them\n", v.Hidden)
	}
}

var needsDismissCmd = &cobra.Command{
	Use:   "dismiss <id>",
	Short: "Hide an item until it starts over, or snooze it with --for",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.DismissNeed(args[0], needsFor)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("dismiss: %w", err)
		}
		if needsFor != "" {
			fmt.Printf("snoozed %s for %s\n", args[0], needsFor)
		} else {
			fmt.Printf("dismissed %s; it comes back if the problem starts over\n", args[0])
		}
		return nil
	},
}

var needsRestoreCmd = &cobra.Command{
	Use:   "restore <id>",
	Short: "Show a dismissed or snoozed item again",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RestoreNeed(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("restore: %w", err)
		}
		fmt.Printf("restored %s\n", args[0])
		return nil
	},
}

var (
	fixEnv, fixHost, fixKey, fixValue, fixSize string
	fixDryRun, fixYes                          bool
)

var fixCmd = &cobra.Command{
	Use:   "fix <fix> <project> <service|addon>",
	Short: "Run a one-click fix: restart, roll back, undo a config change, grow a disk, …",
	Long: `Run one of kuso's fixes. Each is the API call it stands for, made with
your own access, so it can do exactly what you could do by hand. --dry-run
says what it would do and changes nothing. 'kuso fix list' names them all;
'kuso needs' suggests the right one for each problem.

  restart          replace a service's pods one at a time (safe)
  wake             start a sleeping environment now (safe)
  rollback         put the previous good build back in front of users
  revert-config    undo the newest config change of a service
  add-missing-var  set a variable the app needs (--key, --value; - reads stdin)
  reissue-cert     request a new certificate for a failing domain (--host)
  grow-disk        make an addon's disk bigger (--size, default half again)
  rerun-backup     back an addon up now (safe)`,
	Example: `  kuso fix rollback shop web --dry-run
  kuso fix restart shop web --env staging
  kuso fix grow-disk shop db --size 20Gi --yes
  printf %s "$TOKEN" | kuso fix add-missing-var shop web --key API_TOKEN --value -`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		value := fixValue
		if value == "-" {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if err != nil {
				return fmt.Errorf("read value: %w", err)
			}
			value = strings.TrimRight(string(b), "\r\n")
		}
		req := kusoApi.FixRequest{Target: args[2], Env: fixEnv, Host: fixHost, Key: fixKey, Value: value, Size: fixSize, DryRun: true}
		resp, err := api.RunFix(args[1], args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fix %s: %w", args[0], err)
		}
		var plan kusoApi.FixResult
		if err := json.Unmarshal(resp.Body(), &plan); err != nil {
			return fmt.Errorf("decode fix: %w", err)
		}
		if fixDryRun {
			if outputFormat == "json" {
				fmt.Println(string(resp.Body()))
				return nil
			}
			fmt.Printf("would: %s\n  calls %s %s\n", plan.Plan, plan.Call.Method, plan.Call.Path)
			return nil
		}
		if !plan.Safe {
			if err := confirmDestructive(fixYes, plan.Plan+" Go ahead?"); err != nil {
				return err
			}
		}
		req.DryRun = false
		req.PlanID = plan.PlanID
		resp, err = api.RunFix(args[1], args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fix %s: %w", args[0], err)
		}
		if outputFormat == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		fmt.Printf("done: %s\n", plan.Plan)
		return nil
	},
}

var fixListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the fixes kuso can run",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListFixes()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("fix list: %w", err)
		}
		if outputFormat == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		var list []kusoApi.Playbook
		if err := json.Unmarshal(resp.Body(), &list); err != nil {
			return fmt.Errorf("decode fixes: %w", err)
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"FIX", "ON", "SAFE", "NEEDS", "WHAT IT DOES"})
		t.SetAutoWrapText(false)
		for _, p := range list {
			safe := "no"
			if p.Safe {
				safe = "yes"
			}
			t.Append([]string{p.ID, p.On, safe, strings.Join(p.Needs, ", "), p.What})
		}
		t.Render()
		return nil
	},
}

var costCmd = &cobra.Command{
	Use:   "cost [project]",
	Short: "Monthly cost estimate per project, or per service and addon of one",
	Long: `Estimate what projects cost per month from the CPU, memory and disk each
service and addon reserves, at the rates set with 'kuso cost rates' (or in
Settings → Usage). Without rates it shows the resource amounts. A sleeping
or stopped service costs less than shown.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if len(args) == 0 {
			resp, err := api.GetFleetCost()
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("cost: %w", err)
			}
			if outputFormat == "json" {
				fmt.Println(string(resp.Body()))
				return nil
			}
			var c kusoApi.FleetCost
			if err := json.Unmarshal(resp.Body(), &c); err != nil {
				return fmt.Errorf("decode cost: %w", err)
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"PROJECT", "PER MONTH"})
			for _, p := range c.Projects {
				t.Append([]string{p.Project, p.Text})
			}
			t.Render()
			fmt.Println(c.Note)
			return nil
		}
		resp, err := api.GetProjectCost(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("cost: %w", err)
		}
		if outputFormat == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		var c kusoApi.ProjectCost
		if err := json.Unmarshal(resp.Body(), &c); err != nil {
			return fmt.Errorf("decode cost: %w", err)
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"WHAT", "ENVIRONMENT", "PER MONTH"})
		for _, s := range c.Services {
			for _, e := range s.Envs {
				t.Append([]string{"service " + s.Service, e.Env, e.Text})
			}
		}
		for _, a := range c.Addons {
			t.Append([]string{"addon " + a.Addon, "", a.Text})
		}
		t.SetFooter([]string{"total", "", c.Total.Text})
		t.Render()
		fmt.Println(c.Note)
		return nil
	},
}

var (
	ratesCPU, ratesMem, ratesDisk float64
	ratesCurrency                 string
)

var costRatesCmd = &cobra.Command{
	Use:   "rates",
	Short: "Show or set the prices cost estimates use",
	Long: `Show the instance's prices, or set them (instance admins). Prices are per
month: one vCPU, one GiB of memory, one GiB of disk. 0 everywhere shows
resource amounts instead of money.`,
	Example: `  kuso cost rates
  kuso cost rates --cpu-per-month 12 --memory-per-month 4 --disk-per-month 0.1 --currency EUR`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetInstanceConfig()
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("cost rates: %w", err)
		}
		var cfg struct {
			Settings map[string]any `json:"settings"`
		}
		if err := json.Unmarshal(resp.Body(), &cfg); err != nil {
			return fmt.Errorf("decode config: %w", err)
		}
		if cfg.Settings == nil {
			cfg.Settings = map[string]any{}
		}
		cur, _ := cfg.Settings["cost"].(map[string]any)
		if cur == nil {
			cur = map[string]any{}
		}
		flags := cmd.Flags()
		if !flags.Changed("cpu-per-month") && !flags.Changed("memory-per-month") && !flags.Changed("disk-per-month") && !flags.Changed("currency") {
			if outputFormat == "json" {
				return jsonOut(cur)
			}
			num := func(k string) any {
				if v, ok := cur[k]; ok {
					return v
				}
				return 0
			}
			fmt.Printf("per vCPU-month:       %v\nper GiB-month memory: %v\nper GiB-month disk:   %v\ncurrency:             %v\n",
				num("cpuPerMonth"), num("memGBPerMonth"), num("diskGBPerMonth"), orDefault(cur["currency"], "USD"))
			if _, ok := cur["cpuPerHour"]; ok && cur["cpuPerMonth"] == nil {
				fmt.Println("(an hourly CPU rate is set; estimates use it × 730 until a monthly one is)")
			}
			return nil
		}
		set := func(name, key string, v float64) error {
			if !flags.Changed(name) {
				return nil
			}
			if v < 0 {
				return fmt.Errorf("--%s can't be negative", name)
			}
			cur[key] = v
			// Keep the usage page's hourly rates in step with the monthly ones.
			switch key {
			case "cpuPerMonth":
				cur["cpuPerHour"] = v / 730
			case "memGBPerMonth":
				cur["memGBPerHour"] = v / 730
			}
			return nil
		}
		for _, f := range []struct {
			name, key string
			v         float64
		}{{"cpu-per-month", "cpuPerMonth", ratesCPU}, {"memory-per-month", "memGBPerMonth", ratesMem}, {"disk-per-month", "diskGBPerMonth", ratesDisk}} {
			if err := set(f.name, f.key, f.v); err != nil {
				return err
			}
		}
		if flags.Changed("currency") {
			c := strings.ToUpper(strings.TrimSpace(ratesCurrency))
			if len(c) != 3 {
				return fmt.Errorf("--currency must be a three-letter code like EUR")
			}
			cur["currency"] = c
		}
		cfg.Settings["cost"] = cur
		resp, err = api.SetInstanceConfig(cfg.Settings)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("set cost rates: %w", err)
		}
		fmt.Println("cost rates saved")
		return nil
	},
}

func orDefault(v any, d string) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return d
}

var capacityProject string

var capacityCmd = &cobra.Command{
	Use:   "capacity",
	Short: "When database disks and servers fill up at the current growth",
	Long: `Forecast, from the last 7 days of readings, when each database disk (and,
for admins, each server's memory) is full at its current rate of
growth. Flat or shrinking use shows no date. kuso alerts a week ahead.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetCapacity(capacityProject)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("capacity: %w", err)
		}
		if outputFormat == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		var c kusoApi.Capacity
		if err := json.Unmarshal(resp.Body(), &c); err != nil {
			return fmt.Errorf("decode capacity: %w", err)
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"WHAT", "USED", "FORECAST"})
		for _, v := range c.Volumes {
			what := "kuso's own database"
			if v.Addon != "" {
				what = v.Project + "/" + v.Addon
			}
			t.Append([]string{what, fillText(v.CapacityResult), forecastText(v.CapacityResult, v.Text)})
		}
		requested := map[string]kusoApi.NodeSummary{}
		if len(c.Nodes) > 0 {
			requested = nodesByName()
		}
		for _, n := range c.Nodes {
			t.Append([]string{"server " + n.Node + " disk", fillText(n.Disk), "unused images are cleaned up from 85%"})
			t.Append([]string{"server " + n.Node + " memory", fillText(n.Memory), forecastText(n.Memory, "")})
			if s, ok := requested[n.Node]; ok && s.MemAllocatableBytes > 0 {
				left := max(s.MemAllocatableBytes-s.MemRequestedBytes, 0)
				t.Append([]string{"server " + n.Node + " memory requested", memRequestedText(s),
					"new pods can request " + humanBytes(left)})
				if s.CPUAllocatableMilli > 0 {
					t.Append([]string{"server " + n.Node + " CPU requested", cpuRequestedText(s),
						"new pods can request " + formatMilliCPU(max(s.CPUAllocatableMilli-s.CPURequestedMilli, 0))})
				}
			}
		}
		t.Render()
		fmt.Println(c.Note)
		return nil
	},
}

// nodesByName is the node list keyed by name; empty when it can't be read.
func nodesByName() map[string]kusoApi.NodeSummary {
	out := map[string]kusoApi.NodeSummary{}
	resp, err := api.ListNodes()
	if checkRespErr(resp, err) != nil {
		return out
	}
	var nodes []kusoApi.NodeSummary
	if json.Unmarshal(resp.Body(), &nodes) != nil {
		return out
	}
	for _, n := range nodes {
		out[n.Name] = n
	}
	return out
}

func fillText(r kusoApi.CapacityResult) string {
	if r.Capacity <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f%% of %.1f GiB", r.Used/r.Capacity*100, r.Capacity/(1<<30))
}

func forecastText(r kusoApi.CapacityResult, text string) string {
	switch {
	case !r.Enough:
		return "not enough readings yet"
	case r.FullAt == "":
		return "not filling up"
	case text != "":
		return text
	}
	at, err := time.Parse(time.RFC3339, r.FullAt)
	if err != nil {
		return fmt.Sprintf("full in ~%d days", r.Days)
	}
	return fmt.Sprintf("full in ~%d days (%s)", r.Days, at.Format("Jan 2"))
}

func init() {
	needsCmd.Flags().StringVar(&needsProject, "project", "", "only this project")
	needsCmd.Flags().BoolVar(&needsAll, "all", false, "include dismissed and snoozed items")
	needsCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	needsDismissCmd.Flags().StringVar(&needsFor, "for", "", "snooze for this long (1h, 1d, 7d) instead of until it starts over")
	needsCmd.AddCommand(needsDismissCmd, needsRestoreCmd)
	rootCmd.AddCommand(needsCmd)

	fixCmd.Flags().StringVar(&fixEnv, "env", "", "environment (default production)")
	fixCmd.Flags().StringVar(&fixHost, "host", "", "domain, for reissue-cert")
	fixCmd.Flags().StringVar(&fixKey, "key", "", "variable name, for add-missing-var")
	fixCmd.Flags().StringVar(&fixValue, "value", "", "variable value, for add-missing-var; - reads it from stdin")
	fixCmd.Flags().StringVar(&fixSize, "size", "", "new disk size, for grow-disk (e.g. 20Gi)")
	fixCmd.Flags().BoolVar(&fixDryRun, "dry-run", false, "say what it would do; change nothing")
	fixCmd.Flags().BoolVarP(&fixYes, "yes", "y", false, "don't ask for confirmation")
	fixCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	fixListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	fixCmd.AddCommand(fixListCmd)
	rootCmd.AddCommand(fixCmd)

	costCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	costRatesCmd.Flags().Float64Var(&ratesCPU, "cpu-per-month", 0, "price of one vCPU for a month")
	costRatesCmd.Flags().Float64Var(&ratesMem, "memory-per-month", 0, "price of one GiB of memory for a month")
	costRatesCmd.Flags().Float64Var(&ratesDisk, "disk-per-month", 0, "price of one GiB of disk for a month")
	costRatesCmd.Flags().StringVar(&ratesCurrency, "currency", "", "three-letter currency code (default USD)")
	costRatesCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	costCmd.AddCommand(costRatesCmd)
	rootCmd.AddCommand(costCmd)

	capacityCmd.Flags().StringVar(&capacityProject, "project", "", "only this project's disks")
	capacityCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	rootCmd.AddCommand(capacityCmd)
}
