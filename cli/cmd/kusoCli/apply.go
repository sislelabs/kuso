package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	applyFile          string
	applyDryRun        bool
	applyRotateSecrets bool
	applyYes           bool
	applyAdoptData     bool
	applyOutput        string
	applyWait          bool
	applyWaitTimeout   time.Duration
	applyNoBuild       bool
)

func init() {
	applyCmd.Flags().StringVarP(&applyFile, "file", "f", "", "path to the manifest (default: kuso.yml, or kuso.yaml if only that exists)")
	applyCmd.Flags().BoolVar(&applyDryRun, "dry-run", false, "show the plan without writing")
	applyCmd.Flags().BoolVar(&applyRotateSecrets, "rotate-secrets", false, "re-mint generated ({generate: …}) secrets even if they already exist (default: generate-once)")
	applyCmd.Flags().BoolVarP(&applyYes, "yes", "y", false, "skip the confirmation when the plan deletes services, addons or crons (prune: true) or makes a destructive change")
	applyCmd.Flags().BoolVar(&applyAdoptData, "adopt-data", false, "bring back the kept data of deleted addons the file declares, instead of refusing to create them (project admin)")
	applyCmd.Flags().StringVarP(&applyOutput, "output", "o", "text", "output format [text, json]")
	applyCmd.Flags().BoolVar(&applyWait, "wait", false, "block until every service's production is serving; non-zero exit if pods fail")
	applyCmd.Flags().DurationVar(&applyWaitTimeout, "wait-timeout", 10*time.Minute, "with --wait, how long to wait")
	applyCmd.Flags().BoolVar(&applyNoBuild, "no-build", false, "don't start the first build of the services this creates (set secrets first, then kuso build trigger)")
	rootCmd.AddCommand(applyCmd)
}

// applyCmd reads kuso.yml from disk and POSTs it to
// /api/projects/{p}/apply. The project name is read from the YAML
// itself (project: <name>) — no flag needed. With --dry-run we just
// print the plan; otherwise we apply and print any per-step failures.
var applyCmd = &cobra.Command{
	Use:   "apply [file]",
	Short: "Apply kuso.yml to the connected kuso instance.",
	Long: `Reads kuso.yml from the working directory (or the [file] positional
arg, or --file <path>) and sends it to the server, which diffs it
against the live project and reconciles. With --dry-run the server
returns the plan but doesn't write anything.

The file's "project:" field selects the target project — no flag
needed.

A service it creates from a repo starts its first build, unless you pass
--no-build.

With "prune: true" in the file, services, addons and project crons
missing from it are deleted (addon data is not recoverable). A service's
own crons are deleted only when that service lists "crons:" and leaves
them out; a service without a "crons:" key keeps its crons. When the plan contains
deletions or destructive changes (volume or domain removal, release
hook cleared, scale to 0), apply prints the plan and asks for
confirmation first; pass --yes to skip the prompt (required when stdin
is not a terminal).`,
	Example: `  kuso apply
  kuso apply kuso.yaml --dry-run
  kuso apply -f config/kuso.yml --dry-run`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := applyFile
		explicit := cmd.Flags().Changed("file")
		if len(args) == 1 {
			path = args[0]
			explicit = true
		}
		// No explicit file: resolve via the shared helper so apply,
		// status, and init all agree — kuso.yml preferred (the name
		// `kuso init` writes), kuso.yaml accepted, a note when both
		// exist.
		if !explicit {
			resolved, note, rerr := resolveManifestPath(".")
			if rerr != nil {
				return rerr
			}
			if note != "" {
				fmt.Fprintln(os.Stderr, "note:", note)
			}
			path = resolved
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}

		// Pull project name out of the YAML so we don't make the user
		// repeat themselves on the CLI flag. We treat anything that
		// fails this lookup as an "is this even kuso.yml?" error.
		project := readProjectFromYAML(body)
		if project == "" {
			return errors.New("kuso.yml must declare a top-level `project:` field")
		}

		if !applyDryRun && !applyYes {
			if err := confirmApplyDeletes(project, body); err != nil {
				return fmt.Errorf("apply: %w", err)
			}
		}

		resp, err := api.ApplyWith(project, body, kusoApi.ApplyOptions{
			DryRun: applyDryRun, RotateSecrets: applyRotateSecrets, AdoptData: applyAdoptData, FirstBuild: !applyNoBuild,
		})
		if err != nil {
			return fmt.Errorf("apply: %w", err)
		}
		if err := checkRespErr(resp, nil); err != nil {
			return fmt.Errorf("apply failed: %w", err)
		}
		if applyOutput == "json" {
			if err := applyResultJSON(resp.Body(), applyDryRun); err != nil {
				return err
			}
		} else {
			err := printApplyResult(resp.Body(), applyDryRun)
			if !applyDryRun {
				fmt.Print(firstBuildLines(project, resp.Body(), applyNoBuild))
			}
			if err != nil {
				return err
			}
		}
		if !applyWait || applyDryRun {
			return nil
		}
		return progressToStderr(cmd, func() error { return waitApplied(project, resp.Body()) })
	},
}

// waitApplied waits for the first builds the apply started, then for every
// production to serve.
func waitApplied(project string, result []byte) error {
	var res struct {
		Plan        applyPlan                     `json:"plan"`
		FirstBuilds map[string]*serviceFirstBuild `json:"firstBuilds"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	until := pollNow().Add(applyWaitTimeout)
	left := func() time.Duration { return max(until.Sub(pollNow()), time.Second) }
	var services []string
	skip, why := res.Plan.ServicesToCreate, "--no-build"
	if !applyNoBuild {
		skip, why = servicesLeftUnbuilt(project, result), "this server doesn't start them on apply"
	}
	if len(skip) > 0 {
		services = slices.DeleteFunc(slices.Concat(res.Plan.ServicesToCreate, res.Plan.ServicesToUpdate, res.Plan.ServicesUnchanged),
			func(name string) bool { return slices.Contains(skip, name) })
		fmt.Printf("not waiting for %s: no first build was started (%s)\n", strings.Join(skip, ", "), why)
		if len(services) == 0 {
			return nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(res.FirstBuilds)) {
		if fb := res.FirstBuilds[name]; !fb.Triggered {
			return &rolloutError{state: "build_failed", msg: fmt.Sprintf("the first build of %s did not start: %s", name, fb.Error)}
		}
		if err := waitBuild(project, name, "", false, left()); err != nil {
			return err
		}
	}
	if err := waitRollout(project, services, []string{"production"}, left()); err != nil {
		return err
	}
	if msg := rolloutDone(project, ""); msg != "" {
		fmt.Println(msg)
	}
	return nil
}

// firstBuildLines says what the created services are waiting for. noBuild
// is the user's own choice, which needs no reminder.
func firstBuildLines(project string, body []byte, noBuild bool) string {
	var res struct {
		FirstBuilds map[string]*serviceFirstBuild `json:"firstBuilds"`
	}
	_ = json.Unmarshal(body, &res)
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(res.FirstBuilds)) {
		if fb := res.FirstBuilds[name]; fb.Triggered {
			fmt.Fprintf(&b, "%s: first build started. Wait until it serves with: kuso build wait %s %s\n", name, project, name)
		} else {
			fmt.Fprintf(&b, "%s: first build did not start: %s. Start it with: kuso build trigger %s %s\n", name, fb.Error, project, name)
		}
	}
	if !noBuild {
		for _, name := range servicesLeftUnbuilt(project, body) {
			fmt.Fprintf(&b, "%s: this server doesn't start first builds on apply. Start it with: kuso build trigger %s %s\n", name, project, name)
		}
	}
	return b.String()
}

// servicesLeftUnbuilt are the created services that build from a repo and
// of which the answer has no first build: a server before v0.61 ignores
// firstBuild.
func servicesLeftUnbuilt(project string, body []byte) []string {
	var res struct {
		Plan        applyPlan                     `json:"plan"`
		FirstBuilds map[string]*serviceFirstBuild `json:"firstBuilds"`
	}
	_ = json.Unmarshal(body, &res)
	var out []string
	for _, name := range res.Plan.without(applyErrors(body, false)).ServicesToCreate {
		if res.FirstBuilds[name] != nil {
			continue
		}
		var svc struct {
			Spec struct {
				Runtime string `json:"runtime"`
				Repo    *struct {
					URL string `json:"url"`
				} `json:"repo"`
			} `json:"spec"`
		}
		resp, err := api.GetService(project, name)
		if checkRespErr(resp, err) != nil || json.Unmarshal(resp.Body(), &svc) != nil {
			continue
		}
		if s := svc.Spec; s.Runtime != "image" && s.Runtime != "worker" && s.Repo != nil && s.Repo.URL != "" {
			out = append(out, name)
		}
	}
	return out
}

// confirmApplyDeletes fetches the server's plan for body and, when it
// deletes anything (prune: true), carries a destructive field change or
// replaces generated secrets (--rotate-secrets),
// prints the plan and asks before the real apply. Other plans proceed
// without a prompt.
func confirmApplyDeletes(project string, body []byte) error {
	resp, err := api.ApplyConfig(project, body, true, applyRotateSecrets)
	if err != nil {
		return fmt.Errorf("plan: %w", err)
	}
	if err := checkRespErr(resp, nil); err != nil {
		return fmt.Errorf("plan failed: %w", err)
	}
	var plan applyPlan
	if err := json.Unmarshal(resp.Body(), &plan); err != nil {
		return fmt.Errorf("decode plan: %w", err)
	}
	deletes := applyPlanDeletes(plan)
	destructive := applyPlanDestructive(plan)
	rotated := applyPlanRotated(plan)
	if len(deletes) == 0 && len(destructive) == 0 && len(rotated) == 0 {
		return nil
	}
	renderApplyResult(os.Stderr, os.Stderr, resp.Body(), true)
	var parts []string
	if len(deletes) > 0 {
		parts = append(parts, fmt.Sprintf(
			"prune: true will DELETE %d resource(s) from project %s: %s. Addon data is not recoverable.",
			len(deletes), project, strings.Join(deletes, ", ")))
	}
	if len(destructive) > 0 {
		parts = append(parts, fmt.Sprintf(
			"%d destructive change(s) in project %s (data or traffic loss): %s.",
			len(destructive), project, strings.Join(destructive, ", ")))
	}
	if len(rotated) > 0 {
		parts = append(parts, fmt.Sprintf(
			"--rotate-secrets replaces %d generated secret(s) in project %s: %s. What was signed or encrypted with the old values stops working, and they can't be brought back.",
			len(rotated), project, strings.Join(rotated, ", ")))
	}
	return confirmDestructive(false, "\n"+strings.Join(parts, "\n")+" Continue?")
}

// applyPlanDestructive lists the field changes the server marks
// destructive (volume/domain removal, release hook cleared, scale to 0)
// as "resource.field", skipping drift apply won't act on.
func applyPlanDestructive(p applyPlan) []string {
	var out []string
	for _, c := range p.Changes {
		if c.NotApplied {
			continue
		}
		for _, f := range c.Fields {
			if f.Destructive {
				out = append(out, c.Resource+"."+f.Field)
			}
		}
	}
	return out
}

// applyPlanRotated lists the generated secrets --rotate-secrets replaces, as
// "service.KEY".
func applyPlanRotated(p applyPlan) []string {
	var out []string
	for _, c := range p.SecretsToRotate {
		for _, k := range c.Fields {
			out = append(out, strings.TrimPrefix(c.Resource, "service:")+"."+k)
		}
	}
	return out
}

func applyPlanDeletes(p applyPlan) []string {
	var out []string
	for _, n := range p.ServicesToDelete {
		out = append(out, "service:"+n)
	}
	for _, n := range p.AddonsToDelete {
		out = append(out, "addon:"+n)
	}
	for _, n := range p.CronsToDelete {
		out = append(out, "cron:"+n)
	}
	return out
}

// readProjectFromYAML pulls the `project:` field without parsing the
// whole structure. We could call yaml.Unmarshal here but importing
// the full schema package into the CLI binary is overkill for one
// scalar — line scan is enough.
func readProjectFromYAML(body []byte) string {
	for _, line := range splitLines(body) {
		line = trimAny(line, " \t")
		if hasPrefixA(line, "project:") {
			val := trimAny(line[len("project:"):], " \t")
			val = stripInlineComment(val)
			return trimQuotes(trimAny(val, " \t"))
		}
	}
	return ""
}

// stripInlineComment removes a trailing YAML `# comment` from a scalar
// value so `project: foo # note` yields "foo", not "foo # note". A '#'
// inside single/double quotes is left intact (it's part of the value).
// This is the line-scan equivalent of what a real YAML parser does; the
// full parse is deliberately avoided here (see readProjectFromYAML).
func stripInlineComment(s string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			// A comment must be preceded by whitespace (or start the
			// value) per YAML — "a#b" is a literal, "a #b" is a comment.
			if !inSingle && !inDouble && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
				return trimTrailing(s[:i], " \t")
			}
		}
	}
	return s
}

// trimTrailing drops trailing runs of any byte in cut (trimAny only
// trims leading).
func trimTrailing(s, cut string) string {
	for len(s) > 0 {
		last := s[len(s)-1]
		drop := false
		for i := 0; i < len(cut); i++ {
			if last == cut[i] {
				s = s[:len(s)-1]
				drop = true
				break
			}
		}
		if !drop {
			return s
		}
	}
	return s
}

// errApplyFailed is returned after renderApplyResult has already printed
// the failing steps, so the message only needs to set the exit code.
var errApplyFailed error = &rolloutError{state: "apply_failed", msg: "apply: one or more steps failed (see above)"}

func printApplyResult(body []byte, dryRun bool) error {
	if renderApplyResult(os.Stdout, os.Stderr, body, dryRun) {
		return errApplyFailed
	}
	return nil
}

// applyResultJSON prints the server's plan or result as it came, and fails
// like the text form when it carries errors.
func applyResultJSON(body []byte, dryRun bool) error {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if err := jsonOut(doc); err != nil {
		return err
	}
	if len(applyErrors(body, dryRun)) > 0 {
		return errApplyFailed
	}
	return nil
}

type applyStepError struct {
	Resource string `json:"resource"`
	Op       string `json:"op"`
	Message  string `json:"message"`
}

// applyErrors is a dry run's plan errors or an apply's failed steps.
func applyErrors(body []byte, dryRun bool) []applyStepError {
	if dryRun {
		var p struct {
			Errors []applyStepError `json:"errors"`
		}
		_ = json.Unmarshal(body, &p)
		return p.Errors
	}
	var ar struct {
		Errors []applyStepError `json:"errors"`
	}
	_ = json.Unmarshal(body, &ar)
	return ar.Errors
}

type applyFieldChange struct {
	Field       string `json:"field"`
	From        string `json:"from"`
	To          string `json:"to"`
	Destructive bool   `json:"destructive"`
}

type applyResourceChange struct {
	Resource   string             `json:"resource"`
	Fields     []applyFieldChange `json:"fields"`
	NotApplied bool               `json:"notApplied"`
}

type applyPlan struct {
	ServicesToCreate  []string              `json:"servicesToCreate"`
	ServicesToUpdate  []string              `json:"servicesToUpdate"`
	ServicesToDelete  []string              `json:"servicesToDelete"`
	ServicesUnchanged []string              `json:"servicesUnchanged"`
	AddonsToCreate    []string              `json:"addonsToCreate"`
	AddonsToUpdate    []string              `json:"addonsToUpdate"`
	AddonsToDelete    []string              `json:"addonsToDelete"`
	AddonsUnchanged   []string              `json:"addonsUnchanged"`
	CronsToCreate     []string              `json:"cronsToCreate"`
	CronsToUpdate     []string              `json:"cronsToUpdate"`
	CronsToDelete     []string              `json:"cronsToDelete"`
	CronsUnchanged    []string              `json:"cronsUnchanged"`
	EnvsToCreate      []string              `json:"environmentsToCreate"`
	EnvsToUpdate      []string              `json:"environmentsToUpdate"`
	EnvsUnchanged     []string              `json:"environmentsUnchanged"`
	WouldDelete       []string              `json:"wouldDelete"`
	Changes           []applyResourceChange `json:"changes"`
	Warnings          []string              `json:"warnings"`
	ExecChanges       []struct {
		Resource string   `json:"resource"`
		Fields   []string `json:"fields"`
	} `json:"execChanges"`
	AdminChanges []struct {
		Resource string   `json:"resource"`
		Fields   []string `json:"fields"`
	} `json:"adminChanges"`
	SecretsToRotate []struct {
		Resource string   `json:"resource"`
		Fields   []string `json:"fields"`
	} `json:"secretsToRotate"`
	Cost *applyCost `json:"cost"`
}

// applyCost is what the plan changes in the monthly cost estimate.
type applyCost struct {
	Lines []struct {
		Resource string `json:"resource"`
		Delta    string `json:"delta"`
	} `json:"lines"`
	After struct {
		Text string `json:"text"`
	} `json:"after"`
	Delta string `json:"delta"`
	Note  string `json:"note"`
}

// renderApplyResult prints the plan (dry run) or ApplyResult (real
// apply) with per-field diffs. Returns true when the result carries
// step errors.
func renderApplyResult(out, errOut io.Writer, body []byte, dryRun bool) bool {
	var ar struct {
		Plan applyPlan `json:"plan"`
	}
	if dryRun {
		_ = json.Unmarshal(body, &ar.Plan)
	} else {
		_ = json.Unmarshal(body, &ar)
	}
	p := ar.Plan
	stepErrors := applyErrors(body, dryRun)
	verb := "would"
	if !dryRun {
		verb = "did"
		p = p.without(stepErrors)
	}
	fmt.Fprintf(out, "services: %s create %d, update %d, delete %d, unchanged %d\n",
		verb, len(p.ServicesToCreate), len(p.ServicesToUpdate), len(p.ServicesToDelete), len(p.ServicesUnchanged))
	fmt.Fprintf(out, "addons:   %s create %d, update %d, delete %d, unchanged %d\n",
		verb, len(p.AddonsToCreate), len(p.AddonsToUpdate), len(p.AddonsToDelete), len(p.AddonsUnchanged))
	fmt.Fprintf(out, "crons:    %s create %d, update %d, delete %d, unchanged %d\n",
		verb, len(p.CronsToCreate), len(p.CronsToUpdate), len(p.CronsToDelete), len(p.CronsUnchanged))
	if n := len(p.EnvsToCreate) + len(p.EnvsToUpdate) + len(p.EnvsUnchanged); n > 0 {
		fmt.Fprintf(out, "envs:     %s create %d, update %d, unchanged %d\n", verb, len(p.EnvsToCreate), len(p.EnvsToUpdate), len(p.EnvsUnchanged))
	}

	changes := map[string]applyResourceChange{}
	destructive := 0
	for _, c := range p.Changes {
		if !c.NotApplied {
			changes[c.Resource] = c
			for _, f := range c.Fields {
				if f.Destructive {
					destructive++
				}
			}
		}
	}
	printFields := func(fields []applyFieldChange) {
		for _, f := range fields {
			mark := ""
			if f.Destructive {
				mark = "  [DESTRUCTIVE]"
			}
			fmt.Fprintf(out, "      %s: %s → %s%s\n", f.Field, f.From, f.To, mark)
		}
	}
	costDelta := map[string]string{}
	if p.Cost != nil {
		for _, l := range p.Cost.Lines {
			costDelta[l.Resource] = l.Delta
		}
	}
	section := func(sign, kind string, names []string) {
		for _, n := range names {
			fmt.Fprintf(out, "  %s %s %s\n", sign, kind, n)
			if c, ok := changes[kind+":"+n]; ok {
				printFields(c.Fields)
			}
			if d := costDelta[kind+":"+n]; d != "" {
				fmt.Fprintf(out, "      cost: %s\n", d)
			}
		}
	}
	for _, c := range p.Changes {
		if name, ok := strings.CutPrefix(c.Resource, "project:"); ok && !c.NotApplied {
			section("~", "project", []string{name})
		}
	}
	section("+", "service", p.ServicesToCreate)
	section("~", "service", p.ServicesToUpdate)
	section("-", "service", p.ServicesToDelete)
	section("+", "addon", p.AddonsToCreate)
	section("~", "addon", p.AddonsToUpdate)
	section("-", "addon", p.AddonsToDelete)
	section("+", "cron", p.CronsToCreate)
	section("~", "cron", p.CronsToUpdate)
	section("-", "cron", p.CronsToDelete)
	section("+", "environment", p.EnvsToCreate)
	section("~", "environment", p.EnvsToUpdate)

	for _, c := range p.Changes {
		if !c.NotApplied {
			continue
		}
		kind, name, _ := strings.Cut(c.Resource, ":")
		fmt.Fprintf(out, "  ! %s %s (drift, not applied — apply doesn't modify this)\n", kind, name)
		printFields(c.Fields)
	}
	if p.Cost != nil && p.Cost.Delta != "" {
		fmt.Fprintf(out, "\ncost: %s (production then %s). %s\n", p.Cost.Delta, p.Cost.After.Text, p.Cost.Note)
	}
	if rotated := applyPlanRotated(p); len(rotated) > 0 {
		fmt.Fprintf(out, "\ngenerated secrets: %s replace %s\n", verb, strings.Join(rotated, ", "))
	}
	if destructive > 0 {
		s := "s"
		if destructive == 1 {
			s = ""
		}
		fmt.Fprintf(out, "\nWARNING: %d destructive change%s (marked [DESTRUCTIVE] above)\n", destructive, s)
	}
	if len(p.Warnings) > 0 {
		fmt.Fprintln(out, "\nwarnings:")
		for _, w := range p.Warnings {
			fmt.Fprintln(out, "  ! "+w)
		}
	}
	if dryRun && len(p.ExecChanges) > 0 {
		fmt.Fprintln(out, "\nneeds the project admin role (runs code with the service's secrets):")
		for _, c := range p.ExecChanges {
			fmt.Fprintf(out, "  ! %s: %s\n", c.Resource, strings.Join(c.Fields, ", "))
		}
	}
	if dryRun && len(p.AdminChanges) > 0 {
		fmt.Fprintln(out, "\nneeds an instance admin:")
		for _, c := range p.AdminChanges {
			fmt.Fprintf(out, "  ! %s: %s\n", c.Resource, strings.Join(c.Fields, ", "))
		}
	}
	if len(p.WouldDelete) > 0 {
		fmt.Fprintf(out, "\nnot pruned (set `prune: true` to delete): %d\n", len(p.WouldDelete))
		for _, n := range p.WouldDelete {
			fmt.Fprintln(out, "  ! "+n)
		}
	}
	if len(stepErrors) > 0 {
		fmt.Fprintln(errOut, "\nERRORS:")
		for _, e := range stepErrors {
			fmt.Fprintf(errOut, "  %s %s: %s\n", e.Op, e.Resource, e.Message)
		}
		return true
	}
	return false
}

// without drops the resources whose create, update or delete failed, so
// the result counts what happened rather than what was planned. A service
// whose spec was saved but whose env step failed still counts: its error
// is printed below.
func (p applyPlan) without(errs []applyStepError) applyPlan {
	failed := map[string]bool{}
	for _, e := range errs {
		kind, name, _ := strings.Cut(e.Resource, ":")
		if e.Op == "reattach" {
			e.Op = "create"
		}
		failed[e.Op+" "+kind+" "+name] = true
	}
	drop := func(op, kind string, names []string) []string {
		out := make([]string, 0, len(names))
		for _, n := range names {
			if !failed[op+" "+kind+" "+n] {
				out = append(out, n)
			}
		}
		return out
	}
	p.ServicesToCreate = drop("create", "service", p.ServicesToCreate)
	p.ServicesToUpdate = drop("update", "service", p.ServicesToUpdate)
	p.ServicesToDelete = drop("delete", "service", p.ServicesToDelete)
	p.AddonsToCreate = drop("create", "addon", p.AddonsToCreate)
	p.AddonsToUpdate = drop("update", "addon", p.AddonsToUpdate)
	p.AddonsToDelete = drop("delete", "addon", p.AddonsToDelete)
	p.EnvsToCreate = drop("create", "environment", p.EnvsToCreate)
	p.EnvsToUpdate = drop("update", "environment", p.EnvsToUpdate)
	p.CronsToCreate = drop("create", "cron", p.CronsToCreate)
	p.CronsToUpdate = drop("update", "cron", p.CronsToUpdate)
	p.CronsToDelete = drop("delete", "cron", p.CronsToDelete)
	return p
}

// Tiny string helpers — kept here so apply.go doesn't pull in a
// utility package that the rest of the legacy CLI doesn't need.
func splitLines(b []byte) []string {
	out := []string{}
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			out = append(out, string(b[start:i]))
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, string(b[start:]))
	}
	return out
}

func trimAny(s, cut string) string {
	for len(s) > 0 {
		drop := false
		for _, c := range cut {
			if rune(s[0]) == c {
				s = s[1:]
				drop = true
				break
			}
		}
		if !drop {
			return s
		}
	}
	return s
}

func hasPrefixA(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

func trimQuotes(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}
