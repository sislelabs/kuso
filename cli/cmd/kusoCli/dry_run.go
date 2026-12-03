package kusoCli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// --dry-run on the commands that write through the server's two preview
// paths (POST .../changes and PATCH addon): the server runs every check the
// write runs and answers what would change; nothing is written.
var (
	envSetDryRun      bool
	envUnsetDryRun    bool
	serviceSetDryRun  bool
	addonUpdateDryRun bool
)

const dryRunUsage = "check the change and show what it would do; change nothing"

func previewServiceChanges(project, service string, req kusoApi.ServiceChangesRequest) error {
	resp, err := api.PreviewServiceChanges(project, service, req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("dry run: %w", err)
	}
	var p kusoApi.ServiceChangesPreview
	if err := json.Unmarshal(resp.Body(), &p); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if !p.DryRun {
		return fmt.Errorf("this server doesn't support --dry-run here; upgrade it")
	}
	fmt.Printf("dry run, nothing changed on %s/%s:\n", project, service)
	for _, e := range p.Env {
		switch e.Action {
		case "absent":
			fmt.Printf("  %s is not set; nothing to remove\n", e.Name)
		default:
			fmt.Printf("  %s %s\n", e.Action, e.Name)
		}
	}
	if p.Patch != nil {
		for _, k := range slices.Sorted(maps.Keys(p.Patch.After)) {
			fmt.Printf("  %s: %s -> %s\n", k, compactValue(p.Patch.Before[k]), compactValue(p.Patch.After[k]))
		}
	}
	if p.RollsOut {
		fmt.Println("every environment of the service would roll out")
	} else {
		fmt.Println("nothing would roll out")
	}
	return nil
}

func previewAddonUpdate(project, addon string, req kusoApi.UpdateAddonRequest) error {
	resp, err := api.PreviewAddonUpdate(project, addon, req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("dry run: %w", err)
	}
	var p kusoApi.AddonUpdatePreview
	if err := json.Unmarshal(resp.Body(), &p); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if !p.DryRun {
		return fmt.Errorf("this server doesn't support --dry-run here; upgrade it")
	}
	fmt.Printf("dry run, nothing changed on addon %s/%s:\n", project, addon)
	if len(p.Changes) == 0 {
		fmt.Println("  no field would change")
	}
	for _, c := range p.Changes {
		fmt.Printf("  %s: %s -> %s\n", c.Field, compactValue(c.From), compactValue(c.To))
	}
	if p.Restarts {
		fmt.Println("the addon's pods would restart; clients reconnect")
	}
	return nil
}

func compactValue(v any) string {
	// {"clear":true} is how a PATCH says "no release hook"; it is the
	// earlier value when there was none.
	if m, ok := v.(map[string]any); v == nil || ok && len(m) == 1 && m["clear"] == true {
		return "(unset)"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func init() {
	envSetCmd.Flags().BoolVar(&envSetDryRun, "dry-run", false, dryRunUsage)
	envUnsetCmd.Flags().BoolVar(&envUnsetDryRun, "dry-run", false, dryRunUsage)
	for _, c := range []*cobra.Command{serviceSetCmd, serviceSetTopCmd} {
		c.Flags().BoolVar(&serviceSetDryRun, "dry-run", false, dryRunUsage)
	}
	addonUpdateCmd.Flags().BoolVar(&addonUpdateDryRun, "dry-run", false, dryRunUsage)
}
