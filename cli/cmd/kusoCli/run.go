// `kuso run` — fire a one-shot task pod against a service's
// most-recent succeeded build image. Closes the kubectl-exec gap
// for migrations, seeds, one-off scripts.
//
//   kuso run <project> <service> -- <command…>
//   kuso run alpha web -- python manage.py migrate
//   kuso run alpha web --set-env FOO=bar -- ./scripts/seed.sh
//   kuso run alpha web --env staging -- ./scripts/seed.sh
//
// The trailing args (after --) are the argv for the run container.
// We avoid shell expansion on the CLI side; users who need a shell
// pass `sh -c "your command"` explicitly.

package kusoCli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"kuso/pkg/kusoApi"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var (
	runTimeoutSeconds int
	runSetEnvFlags    []string
	runEnvName        string
	runListEnv        string
	runAllowProdData  bool
	runFollow         bool
	runMemory         string
	runCPU            string
)

var runCmd = &cobra.Command{
	Use:   "run <project> <service> -- <command…>",
	Short: "Run a one-shot task in a service's image (migrations, seeds, scripts)",
	// We require at least project + service + one command arg. The
	// `--` separator is conventionally where command args start;
	// cobra stops parsing flags after it.
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service := args[0], args[1]
		command := args[2:]
		if err := refuseSubcommandWord(cmd, project); err != nil {
			return err
		}
		if strings.Contains(runEnvName, "=") {
			return fmt.Errorf("--env names an environment; use --set-env %s to set a variable", runEnvName)
		}
		envVars, err := parseRunEnvFlags(runSetEnvFlags)
		if err != nil {
			return err
		}
		where := runEnvName
		if where == "" {
			where = "production"
		}
		req := kusoApi.CreateRunRequest{
			Command:        command,
			Env:            envVars,
			TimeoutSeconds: runTimeoutSeconds,

			AllowProductionData: runAllowProdData,
		}
		if runMemory != "" || runCPU != "" {
			limits := map[string]string{}
			if runMemory != "" {
				limits["memory"] = runMemory
			}
			if runCPU != "" {
				limits["cpu"] = runCPU
			}
			req.Resources = &kusoApi.RunResources{Limits: limits}
		}
		resp, err := api.CreateRun(project, service, runEnvName, req)
		if err == nil && runEnvName != "" && resp.StatusCode() == 404 && strings.Contains(string(resp.Body()), "no API route") {
			return fmt.Errorf("this server can only run in production; upgrade it to use --env")
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("create run: %w", err)
		}
		// Server returns the full KusoRun CR; pluck name + phase.
		var data struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(resp.Body(), &data); err != nil {
			fmt.Println(string(resp.Body()))
			return nil
		}
		runName := data.Metadata.Name
		phase := data.Metadata.Annotations["kuso.sislelabs.com/run-phase"]
		fmt.Fprintf(os.Stderr, "Running in the %s environment, with its image and secrets.\n", where)
		fmt.Fprintf(os.Stderr, "run %s created (phase=%s)\n  command: %s\n",
			runName, phase, strings.Join(command, " "))

		result := runResult{Name: runName, Environment: where, Phase: phase, Command: command}
		jsonResult = &result
		if !runFollow {
			fmt.Fprintf(os.Stderr, "  it runs in the background; see how it ended with: kuso run list %s %s%s (or pass -f to stream it and wait)\n",
				project, service, envFlag(runEnvName))
			return nil
		}
		return streamRunUntilDone(project, service, &result)
	},
}

type runListRow struct {
	runResult
	CreatedAt   string `json:"createdAt,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"`
}

// runResult is the "result" of 'kuso run -o json'. ExitCode is set once a
// followed run's command has exited.
type runResult struct {
	Name        string   `json:"name"`
	Environment string   `json:"environment"`
	Phase       string   `json:"phase"`
	Command     []string `json:"command"`
	ExitCode    *int     `json:"exitCode,omitempty"`
	Reason      string   `json:"reason,omitempty"`
}

// streamRunUntilDone polls the run's phase, streams its logs once
// the pod has produced any, and exits with the command's exit
// code (1 when it never ran or the run was cancelled).
//
// The poll loop is the simplest correct shape — there's no
// server-side `runs/{run}/follow` WebSocket today and adding one
// is a bigger lift than this CLI-side polling.
func streamRunUntilDone(project, service string, out *runResult) error {
	runName := out.Name
	var cur runLogCursor
	waiting := ""
	fetch := func(since string, n int) ([]runLogLine, error) {
		return fetchRunPage(project, service, runName, since, n)
	}
	// The run has its own time limit; this one only ends the loop.
	const followLimit = 30 * 24 * time.Hour
	var ended error
	err := newPoller(2*time.Second, followLimit, 24).run("get run", func() (*resty.Response, error) {
		return api.GetRun(project, runName)
	}, func(body []byte) (bool, error) {
		var data struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(body, &data); err != nil {
			return false, fmt.Errorf("decode run: %w", err)
		}
		phase := data.Metadata.Annotations["kuso.sislelabs.com/run-phase"]
		// Pull logs every iteration once the pod might exist (running or
		// terminal) and print the lines that are new since the last poll.
		if phase == "running" || phase == "succeeded" || phase == "failed" || phase == "cancelled" {
			fresh, gap, _ := cur.poll(fetch, phase != "running")
			if gap {
				fmt.Fprintf(os.Stderr, "--- log output skipped: more lines arrived than one fetch returns; read the full log with `kuso logs %s %s --env run:%s --lines 2000` ---\n", project, service, runName)
			}
			for _, ln := range fresh {
				fmt.Println(ln)
			}
		}
		msg := data.Metadata.Annotations["kuso.sislelabs.com/run-message"]
		out.Phase, out.Reason = phase, msg
		if code, err := strconv.Atoi(data.Metadata.Annotations["kuso.sislelabs.com/run-exit-code"]); err == nil {
			out.ExitCode = &code
		}
		switch phase {
		case "succeeded":
			if out.ExitCode == nil {
				out.ExitCode = new(int)
			}
			return true, nil
		case "failed":
			if msg == "" {
				msg = "run failed"
			}
			code := 0
			if out.ExitCode != nil {
				code = *out.ExitCode
			}
			ended = &exitError{msg: msg, code: code}
			return true, nil
		case "cancelled":
			ended = fmt.Errorf("run cancelled")
			return true, nil
		case "running":
		default:
			if msg != "" && msg != waiting {
				waiting = msg
				fmt.Fprintf(os.Stderr, "waiting: %s\n", msg)
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("%w\nthe run itself goes on; see how it ended with: kuso run list %s %s%s", err, project, service, envFlag(runEnvName))
	}
	return ended
}

// runLogFollower turns successive bounded log tails into the lines that
// are new since the previous tail. The logs endpoint has no cursor, so
// it aligns the longest suffix of the previous window with a prefix of
// the new one. Indexing by a running line count (the old approach)
// stopped printing for good once the output outgrew the window.
type runLogFollower struct {
	prev []string
}

// next returns the new lines in cur. gap is true when cur shares no
// overlap with the previous window, i.e. more output arrived between
// fetches than one window holds (cur is then returned whole).
func (f *runLogFollower) next(cur []string) (fresh []string, gap bool) {
	prev := f.prev
	f.prev = cur
	if len(prev) == 0 {
		return cur, false
	}
	for k := min(len(prev), len(cur)); k > 0; k-- {
		if slices.Equal(prev[len(prev)-k:], cur[:k]) {
			return cur[k:], false
		}
	}
	if len(cur) == 0 {
		return nil, false
	}
	return cur, true
}

// runLogLine is one line of GET …/logs?env=run:<name>. Servers that
// support sinceTime paging set TS.
type runLogLine struct {
	Line string `json:"line"`
	TS   string `json:"ts"`
}

const (
	runLogPage  = 1000
	runLogEpoch = "1970-01-01T00:00:00Z"
)

// runLogCursor pages a run's log forward with sinceTime: since is the
// timestamp of the last printed line and atSince how many printed lines
// carry exactly that timestamp (the server returns lines AT since again).
// Against a server without sinceTime (lines carry no ts) it falls back to
// diffing bounded tails with runLogFollower.
type runLogCursor struct {
	since   string
	atSince int
	legacy  bool
	follow  runLogFollower
}

// poll returns the lines new since the previous poll; gap reports output
// lost in legacy mode. fetch(since, n) GETs the run log; since == "" means
// no sinceTime param.
func (c *runLogCursor) poll(fetch func(since string, n int) ([]runLogLine, error), terminal bool) ([]string, bool, error) {
	if c.legacy {
		n := 500
		if terminal {
			n = 2000
		}
		page, err := fetch("", n)
		if err != nil {
			return nil, false, err
		}
		fresh, gap := c.follow.next(runLogTexts(page))
		return fresh, gap, nil
	}
	var out []string
	for {
		since := c.since
		if since == "" {
			since = runLogEpoch
		}
		page, err := fetch(since, runLogPage)
		if err != nil {
			return out, false, err
		}
		if slices.ContainsFunc(page, func(l runLogLine) bool { return l.TS == "" }) {
			c.legacy = true
			fresh, gap := c.follow.next(runLogTexts(page))
			return append(out, fresh...), gap, nil
		}
		skip := 0
		for skip < len(page) && skip < c.atSince && page[skip].TS == c.since {
			skip++
		}
		out = append(out, runLogTexts(page[skip:])...)
		if len(page) > 0 {
			last := page[len(page)-1].TS
			trail := 0
			for i := len(page) - 1; i >= 0 && page[i].TS == last; i-- {
				trail++
			}
			if last == c.since && trail == len(page) {
				c.atSince = max(c.atSince, trail)
			} else {
				c.since, c.atSince = last, trail
			}
		}
		// A short page is the end; a full page that added nothing means
		// more than a page of lines share one timestamp, so stop.
		if len(page) < runLogPage || skip == len(page) {
			return out, false, nil
		}
	}
}

func runLogTexts(in []runLogLine) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = l.Line
	}
	return out
}

// fetchRunPage pulls run-pod log lines via the /logs endpoint with
// env=run:<runName>, from sinceTime onwards when since is set.
func fetchRunPage(project, service, runName, since string, lines int) ([]runLogLine, error) {
	path := fmt.Sprintf("/api/projects/%s/services/%s/logs?env=%s&lines=%d",
		url.PathEscape(project), url.PathEscape(service), url.QueryEscape("run:"+runName), lines)
	if since != "" {
		path += "&sinceTime=" + url.QueryEscape(since)
	}
	resp, err := api.RawGet(path)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("get logs: %w", err)
	}
	var data struct {
		Lines []runLogLine `json:"lines"`
	}
	if err := json.Unmarshal(resp.Body(), &data); err != nil {
		return nil, err
	}
	return data.Lines, nil
}

// parseRunEnvFlags turns []string{"K=V", "X=Y"} into the typed
// EnvVar slice the API expects. Empty values are allowed (FOO= ).
func parseRunEnvFlags(flags []string) ([]kusoApi.RunEnvVar, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	out := make([]kusoApi.RunEnvVar, 0, len(flags))
	for _, f := range flags {
		i := strings.IndexByte(f, '=')
		if i <= 0 {
			return nil, fmt.Errorf("--set-env %q: expected KEY=VALUE", f)
		}
		out = append(out, kusoApi.RunEnvVar{Name: f[:i], Value: f[i+1:]})
	}
	return out, nil
}

// runCancelCmd cancels an in-flight one-shot run. The CancelRun client
// method existed but was never wired to a command — you could start a run
// but not stop it from the CLI.
var runCancelCmd = &cobra.Command{
	Use:   "cancel <project> [service] <run>",
	Short: "Cancel an in-flight run",
	// Run names are unique per project, so the service, as in `run list`,
	// is optional and only the last argument names the run.
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		run := args[len(args)-1]
		resp, err := api.CancelRun(args[0], run)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("cancel run: %w", err)
		}
		fmt.Printf("run %s/%s cancelled\n", args[0], run)
		return nil
	},
}

var runListCmd = &cobra.Command{
	Use:     "list <project> <service>",
	Aliases: []string{"ls"},
	Short:   "List a service's runs, newest first",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListRuns(args[0], args[1], runListEnv)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list runs: %w", err)
		}
		var runs []struct {
			Metadata struct {
				Name              string            `json:"name"`
				CreationTimestamp string            `json:"creationTimestamp"`
				Labels            map[string]string `json:"labels"`
				Annotations       map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Command []string `json:"command"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(resp.Body(), &runs); err != nil {
			return fmt.Errorf("decode runs: %w", err)
		}
		sort.SliceStable(runs, func(i, j int) bool {
			return runs[i].Metadata.CreationTimestamp > runs[j].Metadata.CreationTimestamp
		})
		if outputFormat == "json" {
			out := make([]runListRow, 0, len(runs))
			for _, r := range runs {
				a := func(k string) string { return r.Metadata.Annotations["kuso.sislelabs.com/run-"+k] }
				row := runListRow{
					runResult: runResult{Name: r.Metadata.Name, Environment: cmp.Or(a("env"), r.Metadata.Labels["kuso.sislelabs.com/env"], "production"),
						Phase: a("phase"), Command: r.Spec.Command, Reason: a("message")},
					CreatedAt: r.Metadata.CreationTimestamp, StartedAt: a("started-at"), CompletedAt: a("completed-at"),
				}
				if code, err := strconv.Atoi(a("exit-code")); err == nil {
					row.ExitCode = &code
				}
				out = append(out, row)
			}
			return jsonOut(out)
		}
		if len(runs) == 0 {
			fmt.Println("No runs.")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"NAME", "PHASE", "STARTED", "COMMAND"})
		for _, r := range runs {
			a := r.Metadata.Annotations
			t.Append([]string{
				r.Metadata.Name,
				a["kuso.sislelabs.com/run-phase"],
				a["kuso.sislelabs.com/run-started-at"],
				strings.Join(r.Spec.Command, " "),
			})
		}
		t.Render()
		return nil
	},
}

var runDeleteYes bool

// runDeleteCmd removes a finished run's record + pod. DeleteRun client
// method existed but was unwired.
var runDeleteCmd = &cobra.Command{
	Use:     "delete <project> <run>",
	Aliases: []string{"rm"},
	Short:   "Delete a run (record + pod)",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(runDeleteYes,
			fmt.Sprintf("Delete run %s/%s?", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DeleteRun(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete run: %w", err)
		}
		fmt.Printf("run %s/%s deleted\n", args[0], args[1])
		return nil
	},
}

func init() {
	runCmd.Flags().IntVar(&runTimeoutSeconds, "timeout-seconds", 0, "max run duration in seconds (default 1800 / 30 min)")
	runCmd.Flags().StringVar(&runMemory, "memory", "", "memory limit for the run container, e.g. 2Gi (requests default to the limit)")
	runCmd.Flags().StringVar(&runCPU, "cpu", "", "CPU limit for the run container, e.g. 1 or 500m (requests default to the limit)")
	runCmd.Flags().StringArrayVarP(&runSetEnvFlags, "set-env", "e", nil, "extra env var as `KEY=VALUE`, repeatable")
	runCmd.Flags().StringVar(&runEnvName, "env", "", "`environment` to run in (staging, preview-pr-N); default production")
	runCmd.Flags().BoolVar(&runAllowProdData, "allow-production-data", false, "run in a non-production environment even though it uses production's database")
	runCmd.Flags().BoolVarP(&runFollow, "follow", "f", false, "stream logs + block until the run completes; exit code matches the run's exit code")
	runCmd.AddCommand(runListCmd)
	runListCmd.Flags().StringVar(&runListEnv, "env", "", "only runs in this `environment`")
	runListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	runCmd.AddCommand(runCancelCmd)
	runCmd.AddCommand(runDeleteCmd)
	runDeleteCmd.Flags().BoolVarP(&runDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	rootCmd.AddCommand(runCmd)
}
