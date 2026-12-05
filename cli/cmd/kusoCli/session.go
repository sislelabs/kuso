package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

// `kuso session`: what one agent session changed, and undoing it as a
// unit. A session is the X-Kuso-Session label its requests carried: kuso
// mcp sets one per run, and the CLI sends KUSO_SESSION when it is set.

var sessionCmd = &cobra.Command{
	Use:   "session",
	Short: "See what an agent session changed, and undo it as a unit",
	Long: `An agent session is every change made under one session label: kuso mcp
gives each run one, the hosted /mcp one per token and day, and the CLI
sends $KUSO_SESSION when it is set ("claude-code:fix-login").

Show and undo act on your own changes in the session; an instance admin
passes --anyone for everyone's. An API token (an agent's) sees and undoes
only the changes it made itself, also in a session its person changed too
(the token 'kuso setup agent' created counts as theirs).

'session undo' takes back every change of the session that kuso can undo,
newest first, through the same undo each change has on its own. It skips
a resource someone changed after the session, and lists what it can't
take back: what the session created (with the command that deletes each),
deletes, data writes, builds, an environment's own secrets. A service secret
the session set or generated is a variable change: the plan says whether
undo removes it (added in the session) or puts its earlier value back.`,
}

var (
	sessionListMine  bool
	sessionListLimit int
	sessionUndoYes   bool
	sessionUndoDry   bool
	sessionAnyone    bool
)

type sessionRow struct {
	Session  string   `json:"session"`
	Agent    string   `json:"agent"`
	User     string   `json:"user"`
	TokenID  string   `json:"tokenId"`
	First    string   `json:"first"`
	Last     string   `json:"last"`
	Changes  int      `json:"changes"`
	Projects []string `json:"projects"`
}

type undoStepRow struct {
	Revision string          `json:"revision"`
	Project  string          `json:"project"`
	Kind     string          `json:"kind"`
	Name     string          `json:"name"`
	Shown    string          `json:"shown"`
	Summary  string          `json:"summary"`
	At       string          `json:"at"`
	Covers   int             `json:"covers"`
	Status   string          `json:"status"`
	Reason   string          `json:"reason"`
	Changes  []varUndoChange `json:"changes"`
}

// varUndoChange is what a variable undo does to one key.
type varUndoChange struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// describeVarUndo says what undoing does to a key, by when the change it
// takes back was made ("in this session", "by this change").
func describeVarUndo(c varUndoChange, made string) string {
	switch c.Action {
	case "remove":
		return "removes " + c.Name + " (added " + made + ")"
	case "change":
		return "puts " + c.Name + " back to its earlier value"
	case "add":
		return "brings back " + c.Name + " (removed " + made + ")"
	}
	return c.Action + " " + c.Name
}

type undoSkipRow struct {
	At      string `json:"at"`
	Action  string `json:"action"`
	Project string `json:"project"`
	Service string `json:"service"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
}

type undoReportRow struct {
	Session   string        `json:"session"`
	DryRun    bool          `json:"dryRun"`
	Steps     []undoStepRow `json:"steps"`
	NotUndone []undoSkipRow `json:"notUndone"`
	Undone    int           `json:"undone"`
	Stopped   bool          `json:"stopped"`
}

var sessionListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List agent sessions, newest first",
	Example: `  kuso session list
  kuso session list --mine -o json
  kuso session list --limit 100`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if sessionListLimit < 1 || sessionListLimit > 500 {
			return fmt.Errorf("--limit must be 1-500 (got %d)", sessionListLimit)
		}
		resp, err := api.ListSessions(sessionListMine, sessionListLimit)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var rows []sessionRow
		if err := json.Unmarshal(resp.Body(), &rows); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(rows)
		}
		if len(rows) == 0 {
			emptyList(os.Stdout, "no agent sessions yet")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"SESSION", "AGENT", "USER", "CHANGES", "PROJECTS", "LAST"})
		for _, r := range rows {
			t.Append([]string{r.Session, r.Agent, r.User, strconv.Itoa(r.Changes), strings.Join(r.Projects, ", "), relativeAge(r.Last)})
		}
		t.Render()
		return nil
	},
}

var sessionShowCmd = &cobra.Command{
	Use:   "show <session>",
	Short: "Show what a session changed and what undo would do",
	Example: `  kuso session show claude-code:7f3a9c
  kuso session show claude-code:7f3a9c -o json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetSession(args[0], sessionAnyone)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var v struct {
			Session string `json:"session"`
			Agent   string `json:"agent"`
			Changes []struct {
				Timestamp string `json:"timestamp"`
				Action    string `json:"action"`
				Pipeline  string `json:"pipeline"`
				App       string `json:"app"`
				Message   string `json:"message"`
			} `json:"changes"`
			Undo undoReportRow `json:"undo"`
		}
		if err := json.Unmarshal(resp.Body(), &v); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		fmt.Printf("session %s (%s), %d change(s)\n\n", v.Session, v.Agent, len(v.Changes))
		for _, c := range v.Changes {
			where := c.Pipeline
			if c.App != "" {
				where += "/" + c.App
			}
			fmt.Printf("  %s  %-24s %-20s %s\n", relativeAge(c.Timestamp), c.Action, where, c.Message)
		}
		fmt.Println()
		printUndoReport(v.Undo)
		fmt.Printf("\nTake it back: kuso session undo %s\n", v.Session)
		return nil
	},
}

var sessionUndoCmd = &cobra.Command{
	Use:   "undo <session>",
	Short: "Undo every change of a session that can be undone, newest first",
	Long: `Undo every change of a session that kuso can undo, newest first: settings
and variables go back to what they were before the session. A resource
someone else changed after the session is left alone, and the report lists
what can't be undone (deletes, data writes, builds, an environment's own
secrets). Without --yes it shows the plan, each variable it removes or
puts back included, and asks first.

It stops at the first step that fails. --dry-run shows the plan.`,
	Example: `  kuso session undo claude-code:7f3a9c --dry-run
  kuso session undo claude-code:7f3a9c --yes`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if !sessionUndoDry && !sessionUndoYes {
			// The plan first: what each variable step removes or restores
			// is the part a bare "undo?" can't show.
			resp, err := api.UndoSession(args[0], true, sessionAnyone)
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			var plan undoReportRow
			if err := json.Unmarshal(resp.Body(), &plan); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			printUndoReport(plan)
			if err := confirmDestructive(sessionUndoYes, fmt.Sprintf("Undo the changes of session %s as planned above?", args[0])); err != nil {
				return err
			}
		}
		resp, err := api.UndoSession(args[0], sessionUndoDry, sessionAnyone)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var rep undoReportRow
		if err := json.Unmarshal(resp.Body(), &rep); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if outputFormat == "json" {
			if err := jsonOut(rep); err != nil {
				return err
			}
		} else {
			printUndoReport(rep)
		}
		if rep.Stopped {
			return &exitError{msg: "undo stopped at a failed step; the steps after it did not run", code: 1}
		}
		if !rep.DryRun && len(rep.Steps) > 0 && rep.Undone == 0 {
			return &exitError{msg: "nothing was undone; the reasons are listed above", code: 1}
		}
		return nil
	},
}

func printUndoReport(rep undoReportRow) {
	verb := "Undo"
	if rep.DryRun {
		verb = "Undo would"
	}
	if len(rep.Steps) == 0 {
		if len(rep.NotUndone) > 0 {
			fmt.Println("Nothing undo can take back: the session's changes are listed below.")
		} else {
			fmt.Println("Nothing to undo: the session recorded no setting or variable change.")
		}
	} else {
		fmt.Printf("%s:\n", verb)
		for _, s := range rep.Steps {
			mark := map[string]string{"planned": "will undo", "undone": "undone", "refused": "can't undo", "failed": "failed", "skipped": "skipped"}[s.Status]
			if rep.DryRun && s.Status == "planned" {
				mark = "would undo"
			}
			name := s.Name
			if s.Shown != "" {
				name = s.Shown
			}
			line := fmt.Sprintf("  %-11s %s %s/%s: %s", mark, s.Kind, s.Project, name, s.Summary)
			if r := printableText(s.Reason); r != "" {
				line += " (" + r + ")"
			}
			fmt.Println(line)
			for _, c := range s.Changes {
				fmt.Println("              " + printableText(describeVarUndo(c, "in this session")))
			}
		}
	}
	if !rep.DryRun {
		fmt.Printf("%d change(s) undone.\n", rep.Undone)
	}
	if len(rep.NotUndone) > 0 {
		fmt.Println("Left as they are:")
		for _, s := range rep.NotUndone {
			where := s.Project
			if s.Service != "" {
				where += "/" + s.Service
			}
			fmt.Printf("  %s %s: %s\n", s.Action, where, s.Reason)
		}
	}
}

// printableText drops what a terminal can't show from a server-sent reason.
func printableText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "")))
}

func init() {
	rootCmd.AddCommand(sessionCmd)
	sessionCmd.AddCommand(sessionListCmd, sessionShowCmd, sessionUndoCmd)
	sessionCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	sessionListCmd.Flags().BoolVar(&sessionListMine, "mine", false, "only your own sessions (an admin sees everyone's by default)")
	sessionListCmd.Flags().IntVar(&sessionListLimit, "limit", 20, "how many sessions to list, newest first (max 500)")
	sessionUndoCmd.Flags().BoolVarP(&sessionUndoYes, "yes", "y", false, "skip the confirmation prompt")
	sessionUndoCmd.Flags().BoolVar(&sessionUndoDry, "dry-run", false, "show what would be undone and change nothing")
	for _, c := range []*cobra.Command{sessionShowCmd, sessionUndoCmd} {
		c.Flags().BoolVar(&sessionAnyone, "anyone", false, "everyone's changes in the session, not only yours (instance admins)")
	}
}
