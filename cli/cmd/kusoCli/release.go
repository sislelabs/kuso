package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var releaseCmd = &cobra.Command{
	Use:   "release",
	Short: "Rehearse a service's release hook (migration) on a copy of its data",
	Long: `A rehearsal runs the release hook of an image that isn't deployed yet
against a throwaway copy of the environment's Postgres, with the
environment's variables but the copy's credentials. It records how long the
hook took, its exit code and output, and the table locks and long
transactions it caused, then deletes the copy. Production data is never
touched.

Turn on 'kuso service set <project> <service> --release-rehearse on' and
every production deploy waits for a passing rehearsal of its exact image;
a failing one fails the release with the evidence. Postgres only.`,
}

var (
	releaseRehearseBuild  string
	releaseRehearseImage  string
	releaseRehearseFrom   string
	releaseRehearseNoWait bool
	releaseRehearseWait   time.Duration
	releaseListFrom       string
	releaseGetFrom        string
)

var releaseRehearseCmd = &cobra.Command{
	Use:   "rehearse <project> <service>",
	Short: "Run the release hook of a new image on a throwaway copy of the database",
	Long: `Copy the environment's Postgres (a point-in-time copy when point-in-time
recovery is on, a fresh dump otherwise), run the release hook of the new
image against the copy, report what happened and delete the copy.

Without --build or --image it rehearses what is waiting to be deployed:
the image held back by a failed or pending release, or the newest build
that isn't live yet. Waits for the result unless --no-wait; exits non-zero
when the rehearsal fails.`,
	Example: `  kuso release rehearse shop web
  kuso release rehearse shop web --build shop-web-1a2b3c4d5e6f-x7k2
  kuso release rehearse shop web --image v2.4.0 --from staging`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if releaseRehearseBuild != "" && releaseRehearseImage != "" {
			return fmt.Errorf("pass --build or --image, not both")
		}
		project, service := args[0], args[1]
		resp, err := api.StartRehearsal(project, service, kusoApi.RehearsalRequest{
			Build: releaseRehearseBuild, Image: releaseRehearseImage, Env: releaseRehearseFrom,
		})
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("rehearse: %w", err)
		}
		var r kusoApi.Rehearsal
		if err := json.Unmarshal(resp.Body(), &r); err != nil {
			return fmt.Errorf("decode rehearsal: %w", err)
		}
		fmt.Printf("rehearsal %d of %s on a copy of %s's database\n", r.ID, r.Image, orProduction(releaseRehearseFrom))
		if releaseRehearseNoWait {
			fmt.Printf("follow it with `kuso release get %s %s %d`\n", project, service, r.ID)
			return nil
		}
		final, err := waitRehearsal(project, service, r.ID, releaseRehearseFrom, releaseRehearseWait)
		if err != nil {
			return err
		}
		fmt.Print(final.Report)
		if final.Status != "passed" {
			return fmt.Errorf("rehearsal %d %s", final.ID, final.Status)
		}
		return nil
	},
}

func orProduction(env string) string {
	if env == "" {
		return "production"
	}
	return env
}

func rehearsalLive(status string) bool { return status == "pending" || status == "running" }

// waitRehearsal blocks until rehearsal id has a result, printing each step.
func waitRehearsal(project, service string, id int64, env string, timeout time.Duration) (kusoApi.Rehearsal, error) {
	var last kusoApi.Rehearsal
	shown := ""
	p := newPoller(5*time.Second, timeout, 24)
	err := p.run("poll rehearsal", func() (*resty.Response, error) {
		return api.GetRehearsal(project, service, id, env)
	}, func(body []byte) (bool, error) {
		if err := json.Unmarshal(body, &last); err != nil {
			return false, fmt.Errorf("decode rehearsal: %w", err)
		}
		if line := rehearsalProgress(last); line != shown {
			fmt.Printf("  %s\n", line)
			shown = line
		}
		return !rehearsalLive(last.Status), nil
	})
	if errors.Is(err, errPollTimeout) {
		return last, fmt.Errorf("rehearsal %d did not finish within %s; it keeps running, check it with `kuso release get %s %s %d`", id, timeout, project, service, id)
	}
	return last, err
}

func rehearsalProgress(r kusoApi.Rehearsal) string {
	if r.Step != "" && rehearsalLive(r.Status) {
		return r.Status + ": " + r.Step
	}
	return r.Status
}

var releaseListCmd = &cobra.Command{
	Use:     "list <project> <service>",
	Aliases: []string{"ls"},
	Short:   "List a service's rehearsals, newest first",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListRehearsals(args[0], args[1], releaseListFrom)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list rehearsals: %w", err)
		}
		var items []kusoApi.Rehearsal
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode rehearsals: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			if len(items) == 0 {
				emptyList(os.Stdout, fmt.Sprintf("no rehearsals yet; start one with `kuso release rehearse %s %s`", args[0], args[1]))
				return nil
			}
			now := time.Now()
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"ID", "IMAGE", "STATUS", "EXIT", "TOOK", "AGE", "MESSAGE"})
			for _, r := range items {
				t.Append(rehearsalRow(r, now))
			}
			t.Render()
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

func rehearsalRow(r kusoApi.Rehearsal, now time.Time) []string {
	exit, took := "", ""
	if r.Result.ExitCode != nil {
		exit = strconv.Itoa(int(*r.Result.ExitCode))
		took = (time.Duration(r.Result.DurationMs) * time.Millisecond).Round(time.Second).String()
	}
	status := rehearsalProgress(r)
	if r.Superseded {
		status += " (retried)"
	}
	return []string{strconv.FormatInt(r.ID, 10), r.Image, status, exit, took, ageBetween(r.CreatedAt, now), r.Message}
}

var releaseGetCmd = &cobra.Command{
	Use:   "get <project> <service> <id>",
	Short: "Show what a rehearsal found: duration, exit code, locks, output",
	Args:  cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		id, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fmt.Errorf("rehearsal id must be a number, got %q", args[2])
		}
		resp, err := api.GetRehearsal(args[0], args[1], id, releaseGetFrom)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get rehearsal: %w", err)
		}
		var r kusoApi.Rehearsal
		if err := json.Unmarshal(resp.Body(), &r); err != nil {
			return fmt.Errorf("decode rehearsal: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(r)
		case "table", "":
			fmt.Print(r.Report)
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

func init() {
	rootCmd.AddCommand(releaseCmd)
	releaseCmd.AddCommand(releaseRehearseCmd, releaseListCmd, releaseGetCmd)
	f := releaseRehearseCmd.Flags()
	f.StringVar(&releaseRehearseBuild, "build", "", "rehearse this build's image")
	f.StringVar(&releaseRehearseImage, "image", "", "rehearse this tag of the environment's image")
	f.StringVar(&releaseRehearseFrom, "from", "", "environment whose data and variables are used (default production)")
	f.BoolVar(&releaseRehearseNoWait, "no-wait", false, "return once the rehearsal is queued")
	f.DurationVar(&releaseRehearseWait, "timeout", 3*time.Hour, "how long to wait for the result (copying a large database takes a while)")
	releaseListCmd.Flags().StringVar(&releaseListFrom, "from", "", "environment the rehearsals copied (default production)")
	releaseListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	releaseGetCmd.Flags().StringVar(&releaseGetFrom, "from", "", "environment the rehearsal copied (default production)")
	releaseGetCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
}
