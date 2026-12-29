package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
)

type restoreTestSettings struct {
	Enabled bool `json:"enabled"`
	Skipped []struct {
		Project string `json:"project"`
		Addon   string `json:"addon"`
		Reason  string `json:"reason"`
	} `json:"skipped"`
}

func renderRestoreTests(w io.Writer, s restoreTestSettings) {
	if !s.Enabled {
		fmt.Fprintln(w, "nightly restore tests: off (turn on with: kuso backup restore-tests on)")
		return
	}
	fmt.Fprintln(w, "nightly restore tests: on, one addon a night between 04:00 and 08:00 UTC; results are in kuso backup health")
	for _, k := range s.Skipped {
		fmt.Fprintf(w, "  skipped last time: %s: %s\n", k.Addon, k.Reason)
	}
}

func init() {
	var output string
	show := func(cmd *cobra.Command, resp *resty.Response, err error) error {
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("restore tests: %w", err)
		}
		var s restoreTestSettings
		if err := json.Unmarshal(resp.Body(), &s); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if output == "json" {
			return jsonOut(s)
		}
		renderRestoreTests(cmd.OutOrStdout(), s)
		return nil
	}
	cmd := &cobra.Command{
		Use:   "restore-tests",
		Short: "Show, or turn on or off, the nightly restore tests (admin)",
		Long: `Each night kuso restores the newest backup of one addon into a throwaway
copy and deletes the copy again, the addon tested longest ago first. Off by
default: the copy takes the addon's CPU, memory and disk once more while the
restore runs. An addon whose copy no server has room for is skipped.`,
		Example: `  kuso backup restore-tests
  kuso backup restore-tests on`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			resp, err := api.RawGet("/api/admin/settings/restore-tests")
			return show(cmd, resp, err)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table|json")
	for _, on := range []bool{true, false} {
		use, short := "on", "Test one backup a night"
		if !on {
			use, short = "off", "Start no more tests; one that runs is finished"
		}
		sw := &cobra.Command{
			Use: use, Short: short, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if api == nil {
					return fmt.Errorf("not logged in; run 'kuso login' first")
				}
				resp, err := api.SetRestoreTests(on)
				return show(cmd, resp, err)
			},
		}
		sw.Flags().StringVarP(&output, "output", "o", "table", "output format: table|json")
		cmd.AddCommand(sw)
	}
	backupCmd.AddCommand(cmd)
}
