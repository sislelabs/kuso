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

var previewsListOutput string

var projectPreviewsListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List a project's PR previews and branch environments",
	Long: `List every PR preview and branch environment of the project, with each
service's address and when it goes away: at the end of its time to live, or
after the days without a push the project allows (--previews-reclaim-days on
'kuso project update').`,
	Example: `  kuso project previews list shop
  kuso project previews list shop -o json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkAccessOutput(previewsListOutput); err != nil {
			return err
		}
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetPreviews(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list previews: %w", err)
		}
		var out []kusoApi.Preview
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if previewsListOutput == "json" {
			return jsonOut(out)
		}
		printPreviews(os.Stdout, out, time.Now())
		return nil
	},
}

func printPreviews(w io.Writer, previews []kusoApi.Preview, now time.Time) {
	if len(previews) == 0 {
		fmt.Fprintln(w, "no previews or branch environments")
		return
	}
	t := tablewriter.NewWriter(w)
	t.SetHeader([]string{"NAME", "FOR", "ADDRESSES", "LAST PUSH", "GOES AWAY"})
	t.SetAutoWrapText(false)
	for _, p := range previews {
		what := "branch " + p.Branch
		if p.Kind != "branch" {
			what = fmt.Sprintf("PR #%d", p.PullRequest)
		}
		var urls []string
		for _, s := range p.Services {
			u := s.URL
			if u == "" {
				u = "(no address)"
			}
			urls = append(urls, s.Service+" "+u)
		}
		t.Append([]string{p.Name, what, strings.Join(urls, "\n"), relTime(p.LastPushAt, now), goesAway(p, now)})
	}
	t.Render()
}

// goesAway names whichever of the TTL and the idle reclaim comes first.
func goesAway(p kusoApi.Preview, now time.Time) string {
	ttl, errT := time.Parse(time.RFC3339, p.ExpiresAt)
	idle, errI := time.Parse(time.RFC3339, p.ReclaimAt)
	switch {
	case errT != nil && errI != nil:
		return "when closed"
	case errI == nil && (errT != nil || idle.Before(ttl)):
		return relTime(p.ReclaimAt, now) + " (no push)"
	default:
		return relTime(p.ExpiresAt, now) + " (time to live)"
	}
}

func relTime(ts string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return "-"
	}
	d := t.Sub(now)
	suffix := " from now"
	if d < 0 {
		d, suffix = -d, " ago"
	}
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm%s", int(d.Minutes()), suffix)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%s", int(d.Hours()), suffix)
	default:
		return fmt.Sprintf("%dd%s", int(d.Hours()/24), suffix)
	}
}

func init() {
	projectPreviewsCmd.AddCommand(projectPreviewsListCmd)
	projectPreviewsListCmd.Flags().StringVarP(&previewsListOutput, "output", "o", "table", "output format: table|json")
}
