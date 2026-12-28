package kusoCli

import (
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var projectUpdateConfigAsCode, projectUpdateConfigPrune string

func addConfigAsCodeFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&projectUpdateConfigAsCode, "config-as-code", "", "apply the repo's kuso.yml on every push to the default branch (on|off); project admin")
	cmd.Flags().StringVar(&projectUpdateConfigPrune, "config-as-code-prune", "", "let a pushed kuso.yml with prune: true delete what it leaves out (on|off); project admin")
}

func configAsCodeFlags(cmd *cobra.Command, req *kusoApi.UpdateProjectRequest) error {
	patch := kusoApi.ConfigAsCodePatch{}
	for _, f := range []struct {
		name, value string
		dst         **bool
	}{
		{"config-as-code", projectUpdateConfigAsCode, &patch.Enabled},
		{"config-as-code-prune", projectUpdateConfigPrune, &patch.AllowPrune},
	} {
		if !cmd.Flags().Changed(f.name) {
			continue
		}
		on, err := parseSetOnOff(f.name, f.value)
		if err != nil {
			return err
		}
		*f.dst = &on
		req.ConfigAsCode = &patch
	}
	return nil
}
