package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

// `kuso staged` — edits waiting in the web UI's "Review and deploy" bar.
//
//   kuso staged list <project> [-o json]
//   kuso staged discard <project> [service]

var stagedListOutput string

type stagedRow struct {
	Service   string `json:"service"`
	Username  string `json:"username"`
	Mine      bool   `json:"mine"`
	UpdatedAt string `json:"updatedAt"`
	Data      struct {
		Env *struct {
			Set []struct {
				Name string `json:"name"`
				Lost bool   `json:"lost"`
			} `json:"set"`
			Unset []struct {
				Name string `json:"name"`
			} `json:"unset"`
		} `json:"env"`
		Settings *struct {
			Fields map[string]json.RawMessage `json:"fields"`
			Lost   []string                   `json:"lost"`
		} `json:"settings"`
	} `json:"data"`
}

// summary: "set LOG_LEVEL, API_TOKEN (value needed); unset OLD; settings port".
func (r stagedRow) summary() string {
	var parts []string
	if e := r.Data.Env; e != nil {
		var set []string
		for _, s := range e.Set {
			if s.Lost {
				set = append(set, s.Name+" (value needed)")
			} else {
				set = append(set, s.Name)
			}
		}
		if len(set) > 0 {
			parts = append(parts, "set "+strings.Join(set, ", "))
		}
		var unset []string
		for _, u := range e.Unset {
			unset = append(unset, u.Name)
		}
		if len(unset) > 0 {
			parts = append(parts, "unset "+strings.Join(unset, ", "))
		}
	}
	if s := r.Data.Settings; s != nil {
		fields := make([]string, 0, len(s.Fields))
		for k := range s.Fields {
			fields = append(fields, k)
		}
		fields = append(fields, s.Lost...)
		sort.Strings(fields)
		if len(fields) > 0 {
			parts = append(parts, "settings "+strings.Join(fields, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

var stagedCmd = &cobra.Command{
	Use:   "staged",
	Short: "See or drop edits staged in the web UI but not deployed",
	Long: `Edits made in the web UI wait in its "Review and deploy" bar until
someone deploys them. They're kept on the server per person, so a closed
tab doesn't lose them and teammates can see them. Secret values are never
kept: those show as "value needed" and must be typed again to deploy.`,
}

var stagedListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List everyone's staged edits in a project",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListStagedChanges(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Changes []stagedRow `json:"changes"`
		}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode staged changes: %w", err)
		}
		if stagedListOutput == "json" {
			return jsonOut(body.Changes)
		}
		if len(body.Changes) == 0 {
			fmt.Println("nothing staged")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"SERVICE", "BY", "CHANGES", "UPDATED"})
		for _, c := range body.Changes {
			by := c.Username
			if c.Mine {
				by += " (you)"
			}
			t.Append([]string{c.Service, by, c.summary(), c.UpdatedAt})
		}
		t.Render()
		return nil
	},
}

var stagedDiscardCmd = &cobra.Command{
	Use:   "discard <project> [service]",
	Short: "Drop your own staged edits (one service, or the whole project)",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		service := ""
		if len(args) == 2 {
			service = args[1]
		}
		resp, err := api.ListStagedChanges(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Changes []stagedRow `json:"changes"`
		}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode staged changes: %w", err)
		}
		short := strings.TrimPrefix(service, args[0]+"-")
		if !slices.ContainsFunc(body.Changes, func(c stagedRow) bool {
			return c.Mine && (service == "" || c.Service == service || c.Service == short)
		}) {
			return fmt.Errorf("you have nothing staged in %s", strings.TrimSuffix(args[0]+"/"+service, "/"))
		}
		resp, err = api.DiscardStagedChanges(args[0], service)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		if service != "" {
			fmt.Printf("discarded your staged edits to %s/%s\n", args[0], service)
		} else {
			fmt.Printf("discarded your staged edits in %s\n", args[0])
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(stagedCmd)
	stagedCmd.AddCommand(stagedListCmd, stagedDiscardCmd)
	stagedListCmd.Flags().StringVarP(&stagedListOutput, "output", "o", "table", "output format [table, json]")
}
