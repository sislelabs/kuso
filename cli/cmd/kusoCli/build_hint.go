package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// `kuso build why <project> <service> [buildId]` — explain a failed
// build.
//
// Reuses the existing ListBuilds client method (the build summary API now
// carries a `failureClass` block on failed builds) and surfaces the
// classified failure: a one-line summary plus the remediation (title,
// detail, and the fix rendered as a copy-pasteable block). With no
// buildId it picks the most recent failed build; with one it explains
// that specific build.
//
// This is the human-facing companion to `kuso build list`'s terse REASON
// column — `why` is where you go when the one-liner isn't enough.

// buildRemediation mirrors the `remediation` block on a build's
// failureClass. Fix is the suggested patch/command; FixLang hints the
// syntax for rendering; DocsAnchor points at deeper docs.
type buildRemediation struct {
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Fix        string `json:"fix"`
	FixLang    string `json:"fixLang"`
	DocsAnchor string `json:"docsAnchor"`
}

// buildFailureClass mirrors the failureClass field the build summary API
// attaches to failed builds. Kind is the classifier bucket; Tab/LineHint/
// LineNum point at the offending build-log location.
type buildFailureClass struct {
	Kind        string           `json:"kind"`
	Tab         string           `json:"tab"`
	Summary     string           `json:"summary"`
	LineHint    string           `json:"lineHint"`
	LineNum     int              `json:"lineNum"`
	Remediation buildRemediation `json:"remediation"`
}

// buildWhyRow decodes just the fields `why` needs from each BuildSummary.
type buildWhyRow struct {
	ID           string             `json:"id"`
	Status       string             `json:"status"`
	CommitSha    string             `json:"commitSha"`
	ErrorMessage string             `json:"errorMessage,omitempty"`
	FailureClass *buildFailureClass `json:"failureClass,omitempty"`
}

var buildWhyCmd = &cobra.Command{
	Use:   "why <project> <service> [buildId]",
	Short: "Explain why a build failed (classified failure + remediation)",
	Long: `Fetch a service's builds and explain a failed one: a classified summary
plus the suggested remediation, including a copy-pasteable fix. With no
buildId it explains a rollout whose pods are failing, else the most recent
failed or release-failed build, else a deploy the deploy check found
regressed; pass a buildId to explain a specific one.

It ends with a fix brief: what changed between the last good build and
this one (commits and files, variables by name, image, addon image
updates, nodes) and the one thing to do next.`,
	Example: `  kuso build why analiz api
  kuso build why analiz api build-abc123`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service := args[0], args[1]
		var wantID string
		if len(args) == 3 {
			wantID = args[2]
		}
		resp, err := api.ListBuilds(project, service)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list builds: %w", err)
		}
		var items []buildWhyRow
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}

		// A build that deployed but whose pods fail has no failed build to
		// explain; the rollout is the answer, and the newest one.
		if wantID == "" {
			bad, err := failingRollouts(project, service)
			if err != nil {
				return err
			}
			if len(bad) > 0 {
				brief := fetchFixBrief(project, service, bad[0].Environment, "")
				if outputFormat == "json" {
					return jsonOut(map[string]any{"status": "rollout_failing", "rollouts": bad, "fixBrief": brief})
				}
				var rows []buildRow
				_ = json.Unmarshal(resp.Body(), &rows)
				for _, r := range bad {
					_, prevErr := previousBuild(rows, defaultEnv(r.Environment))
					look, back := failingRolloutHints(project, service, r.Environment, r.runtime, prevErr == nil)
					fmt.Printf("the last build deployed, but %s (%s) does not serve it. %s: %s\n  why its pods fail: %s\n", service, r.Environment, r.State, r.Reason, look)
					if back != "" {
						fmt.Printf("  roll back:         %s\n", back)
					}
				}
				printFixBrief(brief)
				return nil
			}
		}

		// Locate the target build. With an explicit id we match exactly;
		// otherwise we take the first failed build (the API returns
		// newest-first per the handler contract).
		var target *buildWhyRow
		if wantID != "" {
			for i := range items {
				if items[i].ID == wantID {
					target = &items[i]
					break
				}
			}
			if target == nil {
				return fmt.Errorf("build %s not found for %s/%s", wantID, project, service)
			}
		} else {
			for i := range items {
				if isFailedStatus(items[i].Status) {
					target = &items[i]
					break
				}
			}
			if target == nil {
				// A deploy that serves but regressed has no failed build either.
				if brief := fetchFixBrief(project, service, buildWhyEnv, ""); brief != nil && brief.Status == "failing" {
					if outputFormat == "json" {
						return jsonOut(map[string]any{"status": "regressed", "fixBrief": brief})
					}
					fmt.Println(brief.Problem)
					printFixBrief(brief)
					return nil
				}
				// Nothing failed is a successful answer, not an error.
				if outputFormat == "json" {
					return jsonOut(map[string]any{"status": "ok", "message": "no failed builds and no failing rollout"})
				}
				fmt.Fprintf(os.Stderr, "no failed builds for %s/%s and no failing rollout: nothing to explain\n", project, service)
				return nil
			}
		}

		brief := fetchFixBrief(project, service, buildWhyEnv, target.ID)
		if outputFormat == "json" {
			return jsonOut(buildWhyResult{buildWhyRow: *target, FixBrief: brief})
		}
		defer printFixBrief(brief)

		fmt.Printf("build %s (%s)\n", target.ID, target.Status)
		if fc := target.FailureClass; fc != nil {
			if fc.Kind != "" {
				fmt.Printf("class: %s\n", fc.Kind)
			}
			if fc.Summary != "" {
				fmt.Printf("\n%s\n", fc.Summary)
			}
			if fc.LineHint != "" {
				if fc.LineNum > 0 {
					fmt.Printf("  at line %d: %s\n", fc.LineNum, fc.LineHint)
				} else {
					fmt.Printf("  %s\n", fc.LineHint)
				}
			}
			// A release-failed build's message is the release pod's log
			// tail; the hint above is only its last line.
			if target.Status == "release-failed" && target.ErrorMessage != "" {
				fmt.Println("\nrelease log (tail):")
				for _, line := range splitLines([]byte(target.ErrorMessage)) {
					fmt.Printf("  %s\n", line)
				}
			}
			r := fc.Remediation
			if r.Title != "" || r.Detail != "" || r.Fix != "" {
				fmt.Println()
				if r.Title != "" {
					fmt.Printf("Remediation: %s\n", r.Title)
				}
				if r.Detail != "" {
					fmt.Printf("%s\n", r.Detail)
				}
				if r.Fix != "" {
					fmt.Println()
					fmt.Println("  ---")
					for _, line := range splitLines([]byte(r.Fix)) {
						fmt.Printf("  %s\n", line)
					}
					fmt.Println("  ---")
				}
				if r.DocsAnchor != "" {
					fmt.Printf("\ndocs: %s\n", r.DocsAnchor)
				}
			}
			return nil
		}

		// No failureClass — fall back to the raw error message so the
		// command still says something useful on older servers or
		// un-classified failures.
		if target.ErrorMessage != "" {
			fmt.Printf("\n%s\n", target.ErrorMessage)
		} else {
			fmt.Println("\nno failure classification available for this build")
		}
		return nil
	},
}

type failingRollout struct {
	Environment string `json:"environment"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	runtime     string
}

// failingRollouts is the service's envs whose newest version doesn't serve.
func failingRollouts(project, service string) ([]failingRollout, error) {
	resp, err := api.GetEnvironments(project)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	var envs []map[string]any
	if err := json.Unmarshal(resp.Body(), &envs); err != nil {
		return nil, fmt.Errorf("decode environments: %w", err)
	}
	var out []failingRollout
	for _, e := range envs {
		svc, group := short(asString(mapAt(e, "spec")["service"]), project), envGroupOf(e)
		base := envBaseService(e, project)
		if !envMatches(base, group, project, []string{service}, nil) && !namesCopy(svc, base, project, []string{service}) {
			continue
		}
		status := mapAt(e, "status")
		switch asString(status["state"]) {
		case "rollout_failing", "crashlooping", "stuck":
			out = append(out, failingRollout{group, serviceStatusLabel(asString(status["state"])), rolloutReason(status, pollNow()), asString(mapAt(e, "spec")["runtime"])})
		}
	}
	return out, nil
}

// isFailedStatus reports whether a build status is a terminal failure:
// the build itself failed, or it built but its release hook (migrations)
// failed and the image was never promoted.
func isFailedStatus(s string) bool {
	return s == "failed" || s == "error" || s == "release-failed"
}

func init() {
	buildWhyCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	buildWhyCmd.Flags().StringVar(&buildWhyEnv, "env", "", "environment the brief compares in (default production)")
	buildCmd.AddCommand(buildWhyCmd)
}
