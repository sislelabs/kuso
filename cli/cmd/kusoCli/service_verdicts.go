package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	serviceVerdictsEnv   string
	serviceVerdictsLimit int
)

func newServiceVerdictsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "verdicts <project> <service>",
		Short: "Deploy check verdicts of a service's recent deploys",
		Long: `After a new version serves, kuso watches it for a window (2m unless
'kuso service set --verify-window' says otherwise) and gives a verdict:
healthy, regressed (new errors, more 5xx, slower p95, restarts, pods not
ready, or a failed check from --verify-check), or inconclusive (too little
traffic to tell, or a server restarted meanwhile). GUARD says what kuso
did: went back (reverted), or why it didn't (held). 'rollout wait' and
'build trigger --follow' wait for it.`,
		Example: `  kuso service verdicts shop web
  kuso service verdicts shop web --env staging -o json`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			resp, err := api.ListDeployChecks(args[0], args[1], serviceVerdictsEnv, serviceVerdictsLimit)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("list deploy checks: %w", err)
			}
			var rows []kusoApi.DeployCheck
			if err := json.Unmarshal(resp.Body(), &rows); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			if outputFormat == "json" {
				return jsonOut(rows)
			}
			if len(rows) == 0 {
				emptyList(os.Stderr, fmt.Sprintf("no deploy checks for %s/%s yet", args[0], args[1]))
				return nil
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"ENV", "BUILD", "SERVING SINCE", "VERDICT", "GUARD", "SUMMARY"})
			for _, r := range rows {
				t.Append([]string{r.Environment, r.Build, verdictTime(r.ServingSince), r.State, r.Guard, truncate(oneLine(r.Summary), 90)})
			}
			t.Render()
			return nil
		},
	}
	c.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	c.Flags().StringVar(&serviceVerdictsEnv, "env", "", "only this environment (production, staging, preview-pr-N); default: every env")
	c.Flags().IntVar(&serviceVerdictsLimit, "limit", 0, "how many (1-100, server default 20)")
	return c
}

func verdictTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04")
}

func init() {
	projectServiceCmd.AddCommand(newServiceVerdictsCmd())
	serviceCmd.AddCommand(newServiceVerdictsCmd())
}
