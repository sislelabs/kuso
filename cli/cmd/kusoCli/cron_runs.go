package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

// jobRun is a cron run or an addon backup/restore/drill job.
type jobRun struct {
	Name       string `json:"name"`
	Kind       string `json:"kind,omitempty"`
	Trigger    string `json:"trigger,omitempty"`
	Phase      string `json:"phase"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Message    string `json:"message,omitempty"`
	ExitCode   *int32 `json:"exitCode,omitempty"`
}

// failure is the run's result as an error: nil when it succeeded.
func (r jobRun) failure(what string) error {
	if r.Phase == "Succeeded" {
		return nil
	}
	msg := r.Message
	if r.ExitCode != nil && *r.ExitCode != 0 && !strings.Contains(msg, "exited with code") {
		msg = strings.TrimSpace(fmt.Sprintf("exit code %d %s", *r.ExitCode, msg))
	}
	return fmt.Errorf("%s %s failed: %s", what, r.Name, orDash(msg))
}

// commandFailure is failure for a run of the user's own command, whose exit
// code becomes the process's.
func (r jobRun) commandFailure(what string) error {
	err := r.failure(what)
	if err == nil {
		return nil
	}
	code := 1
	if r.ExitCode != nil && *r.ExitCode != 0 {
		code = int(*r.ExitCode)
	}
	return &exitError{msg: err.Error(), code: code}
}

// cronRef splits "<project> [service] <name>": two arguments name a
// project cron, three a service cron.
func cronRef(args []string) (project, service, name string) {
	if len(args) == 3 {
		return args[0], args[1], args[2]
	}
	return args[0], "", args[1]
}

func cronRefArgs(project, service, name string) string {
	if service == "" {
		return project + " " + name
	}
	return project + " " + service + " " + name
}

// cronElsewhere adds to a 404 for service's cron name the services whose
// environments do have one by that name: a cron added with --env staging
// belongs to the env-group copy web-staging, not to web.
func cronElsewhere(err error, project, service, name string) error {
	var ae *apiError
	if service == "" || !errors.As(err, &ae) || ae.status != 404 {
		return err
	}
	resp, lerr := api.ListCrons(project)
	if checkRespErr(resp, lerr) != nil {
		return err
	}
	var items []map[string]any
	if json.Unmarshal(resp.Body(), &items) != nil {
		return err
	}
	short := stripPrefix(service, project+"-")
	var in []string
	for _, c := range items {
		svc := stripPrefix(asString(mapAt(c, "spec")["service"]), project+"-")
		if svc != short && strings.HasPrefix(svc, short+"-") && cronShortName(project, svc, asString(mapAt(c, "metadata")["name"])) == name {
			in = append(in, svc)
		}
	}
	if len(in) == 0 {
		return err
	}
	return fmt.Errorf("%w; a cron named %s runs in %s: kuso cron run %s %s %s", err, name, strings.Join(in, ", "), project, in[0], name)
}

func fetchCronRuns(project, service, name string) ([]jobRun, error) {
	resp, err := api.ListCronRuns(project, service, name)
	if err := checkRespErr(resp, err); err != nil {
		return nil, cronElsewhere(err, project, service, name)
	}
	var out struct {
		Runs []jobRun `json:"runs"`
	}
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out.Runs, nil
}

func fetchCronRunLog(project, service, name, run string, lines int) ([]string, error) {
	resp, err := api.CronRunLogs(project, service, name, run, lines)
	if err := checkRespErr(resp, err); err != nil {
		return nil, cronElsewhere(err, project, service, name)
	}
	var out struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out.Lines, nil
}

var (
	cronRunWait    bool
	cronRunTimeout time.Duration
	cronRunOutput  string
	cronRunsOutput string
	cronLogsRun    string
	cronLogsLines  int
	cronLogsOutput string
)

// cronRunResult is `cron run -o json`.
type cronRunResult struct {
	jobRun
	Lines []string `json:"lines,omitempty"`
}

// cronNotSetUp is in the server's 409 for a cron whose CronJob the operator
// hasn't created, or rendered since the last edit, yet.
const cronNotSetUp = "set up on the cluster yet"

// runCronWhenReady starts the run, waiting out the moment after a cron was
// added in which the cluster has no CronJob for it yet.
func runCronWhenReady(project, service, name string) (*resty.Response, error) {
	deadline := pollNow().Add(90 * time.Second)
	for told := false; ; told = true {
		resp, err := api.RunCron(project, service, name)
		err = checkRespErr(resp, err)
		var ae *apiError
		if err == nil || !errors.As(err, &ae) || ae.status != 409 || !strings.Contains(ae.msg, cronNotSetUp) || !pollNow().Before(deadline) {
			return resp, err
		}
		if !told {
			fmt.Fprintln(os.Stderr, "the cluster has not set up the cron or its last edit yet; waiting")
		}
		pollSleep(3 * time.Second)
	}
}

var cronRunCmd = &cobra.Command{
	Use:   "run <project> [service] <name>",
	Short: "Run a cron now, outside its schedule",
	Long: `Starts the cron's job now with the image, command and env it would use on
schedule; the schedule is untouched, and a suspended cron runs too. Refused
while a run is going, unless the cron allows overlap (--concurrency Allow).

Two arguments name a project cron (add-http, add-command), three a service
cron. --wait (or --follow, as in 'kuso run') blocks until the run ends, prints its output and exits with the
command's exit code. A run by hand is tried once; one on schedule gets two more
tries.`,
	Example: `  kuso cron run myproj api nightly --wait
  kuso cron run myproj api nightly -f
  kuso cron run myproj healthcheck`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, name := cronRef(args)
		resp, err := runCronWhenReady(project, service, name)
		if err != nil {
			return fmt.Errorf("run cron: %w", cronElsewhere(err, project, service, name))
		}
		var run jobRun
		if err := json.Unmarshal(resp.Body(), &run); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		ref := cronRefArgs(project, service, name)
		if !cronRunWait {
			if cronRunOutput == "json" {
				return jsonOut(cronRunResult{jobRun: run})
			}
			fmt.Printf("run %s started in the background\n  how it ended: kuso cron runs %s\n  its output:   kuso cron logs %s --run %s\n  (or pass --follow to wait for it)\n", run.Name, ref, ref, run.Name)
			return nil
		}
		fmt.Fprintf(os.Stderr, "run %s started, waiting\n", run.Name)
		lastMsg := ""
		err = newPoller(2*time.Second, cronRunTimeout, 10).run("cron run", func() (*resty.Response, error) {
			return api.ListCronRuns(project, service, name)
		}, func(body []byte) (bool, error) {
			var out struct {
				Runs []jobRun `json:"runs"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				return false, fmt.Errorf("decode: %w", err)
			}
			for _, r := range out.Runs {
				if r.Name == run.Name {
					run = r
					if r.Phase == "Running" && r.Message != "" && r.Message != lastMsg {
						lastMsg = r.Message
						fmt.Fprintf(os.Stderr, "  waiting: %s\n", r.Message)
					}
					return r.Phase != "Running", nil
				}
			}
			return false, fmt.Errorf("run %s is gone (deleted, or pushed out by newer runs)", run.Name)
		})
		if err != nil {
			return err
		}
		lines, logErr := fetchCronRunLog(project, service, name, run.Name, 2000)
		if cronRunOutput == "json" {
			if err := jsonOut(cronRunResult{jobRun: run, Lines: lines}); err != nil {
				return err
			}
			return run.commandFailure("cron run")
		}
		for _, ln := range lines {
			fmt.Println(ln)
		}
		if logErr != nil {
			fmt.Fprintf(os.Stderr, "could not read the output: %v\n", logErr)
		}
		return run.commandFailure("cron run")
	},
}

var cronRunsCmd = &cobra.Command{
	Use:     "runs <project> [service] <name>",
	Aliases: []string{"history"},
	Short:   "List a cron's recent runs, newest first",
	Long: `Lists the runs the cluster still keeps: the last three that succeeded, the
last three that failed, and any that is going. Older output is in
'kuso logs search'.`,
	Example: `  kuso cron runs myproj api nightly
  kuso cron runs myproj healthcheck -o json`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		runs, err := fetchCronRuns(cronRef(args))
		if err != nil {
			return err
		}
		if cronRunsOutput == "json" {
			return jsonOut(runs)
		}
		if len(runs) == 0 {
			fmt.Println("No runs yet.")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"RUN", "TRIGGER", "PHASE", "STARTED", "FINISHED", "REASON"})
		t.SetAutoWrapText(false)
		for _, r := range runs {
			reason := r.Message
			if r.ExitCode != nil && *r.ExitCode != 0 && !strings.Contains(reason, "exited with code") {
				reason = strings.TrimSpace(fmt.Sprintf("exit code %d %s", *r.ExitCode, r.Message))
			}
			t.Append([]string{r.Name, r.Trigger, r.Phase, orDash(r.StartedAt), orDash(r.FinishedAt), orDash(reason)})
		}
		t.Render()
		return nil
	},
}

var cronLogsCmd = &cobra.Command{
	Use:   "logs <project> [service] <name>",
	Short: "Show the output of a cron run (the newest, or --run)",
	Example: `  kuso cron logs myproj api nightly
  kuso cron logs myproj healthcheck --run myproj-healthcheck-29405120`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service, name := cronRef(args)
		run := cronLogsRun
		if run == "" {
			runs, err := fetchCronRuns(project, service, name)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				return fmt.Errorf("cron %s has no recent run", name)
			}
			run = runs[0].Name
		}
		lines, err := fetchCronRunLog(project, service, name, run, cronLogsLines)
		if err != nil {
			return err
		}
		if cronLogsOutput == "json" {
			return jsonOut(map[string]any{"run": run, "lines": lines})
		}
		if len(lines) == 0 {
			fmt.Fprintf(os.Stderr, "run %s has no output left on the cluster; try 'kuso logs search %s --q ...'\n", run, project)
			return nil
		}
		for _, ln := range lines {
			fmt.Println(ln)
		}
		return nil
	},
}

func init() {
	cronCmd.AddCommand(cronRunCmd, cronRunsCmd, cronLogsCmd)
	cronRunCmd.Flags().BoolVar(&cronRunWait, "wait", false, "block until the run ends, print its output, exit non-zero on failure")
	cronRunCmd.Flags().BoolVarP(&cronRunWait, "follow", "f", false, "same as --wait")
	cronRunCmd.Flags().DurationVar(&cronRunTimeout, "timeout", time.Hour, "how long --wait waits")
	cronRunCmd.Flags().StringVarP(&cronRunOutput, "output", "o", "table", "output format [table, json]")
	cronRunsCmd.Flags().StringVarP(&cronRunsOutput, "output", "o", "table", "output format [table, json]")
	cronLogsCmd.Flags().StringVar(&cronLogsRun, "run", "", "run name, from 'kuso cron runs' (default: the newest)")
	cronLogsCmd.Flags().IntVar(&cronLogsLines, "lines", 500, "newest lines to show (max 2000)")
	cronLogsCmd.Flags().StringVarP(&cronLogsOutput, "output", "o", "table", "output format [table, json]")
}
