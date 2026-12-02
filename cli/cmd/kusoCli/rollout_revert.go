package kusoCli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

func describeServingRevert(p kusoApi.ServingRevert) []string {
	var out []string
	for _, c := range p.Changes {
		line := strings.TrimSpace(c.Action + " " + strings.TrimSpace(c.Field+" "+c.Name))
		if c.From != "" || c.To != "" {
			line += fmt.Sprintf(" (%s -> %s)", c.From, c.To)
		}
		if c.Scope == "service" && len(p.OtherEnvironments) > 0 {
			line += " [every environment]"
		}
		out = append(out, line)
	}
	return out
}

func init() {
	var env string
	var yes, dryRun bool
	revertCmd := &cobra.Command{
		Use:   "revert <project> <service>",
		Short: "Take a failing rollout back to the config that is still serving",
		Long: `Put an environment back to exactly what the version still serving runs:
image, port, start command, files, health check, scaling, size, volumes,
variables and their secret values. kuso reads that from the running
version, not from the list of past changes; when it can't tell, it says so
and changes nothing. A service setting changes for every environment the
service runs in. --dry-run prints the changes.

'revision undo' takes back the newest change only, whether it served or not.`,
		Example: `  kuso rollout revert shop web --dry-run
  kuso rollout revert shop web --yes --wait
  kuso rollout revert shop web --env staging --yes`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			project, service := args[0], args[1]
			group := env
			if group == "" {
				group = "production"
			}
			resp, err := api.PreviewServingRevert(project, service, group)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("preview revert: %w", err)
			}
			var plan kusoApi.ServingRevert
			if err := json.Unmarshal(resp.Body(), &plan); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			jsonResult = plan
			if !plan.Available {
				return fmt.Errorf("nothing to revert: %s", plan.Reason)
			}
			for _, line := range describeServingRevert(plan) {
				fmt.Println("  " + line)
			}
			for _, k := range plan.Kept {
				fmt.Println("  stays: " + k)
			}
			if dryRun {
				return nil
			}
			prompt := fmt.Sprintf("%s/%s (%s): go back to what is serving?", project, displayService(service), group)
			if len(plan.OtherEnvironments) > 0 {
				prompt += fmt.Sprintf(" This also rolls %s.", strings.Join(plan.OtherEnvironments, ", "))
			}
			if err := confirmDestructive(yes, prompt); err != nil {
				return err
			}
			resp, err = api.ApplyServingRevert(project, service, group, plan.Token)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("revert: %w", err)
			}
			fmt.Printf("%s/%s (%s) is being taken back to the serving config; it is done when 'kuso rollout wait %s %s --env %s' says so\n", project, displayService(service), group, project, displayService(service), group)
			return nil
		},
	}
	revertCmd.Flags().StringVar(&env, "env", "", "environment to revert (default production)")
	revertCmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt")
	revertCmd.Flags().BoolVar(&dryRun, "dry-run", false, "print what would change and change nothing")
	addRolloutWait(revertCmd, "env")
	for _, c := range rootCmd.Commands() {
		if c.Name() == "rollout" {
			c.AddCommand(revertCmd)
		}
	}
}
