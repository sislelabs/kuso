package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// revisionRow is one revision as GET .../revisions/{kind}/{name} returns it.
type revisionRow struct {
	ID          string          `json:"id"`
	Project     string          `json:"project"`
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	Summary     string          `json:"summary"`
	Actor       string          `json:"actor"`
	CreatedAt   string          `json:"createdAt"`
	Snapshot    json.RawMessage `json:"snapshot"`
	ChangedKeys []string        `json:"changedKeys,omitempty"`
	Undoable    bool            `json:"undoable,omitempty"`
}

type revisionSnapshot struct {
	Patch         map[string]json.RawMessage `json:"patch"`
	Op            string                     `json:"op"`
	Informational bool                       `json:"informational"`
	RevertOf      string                     `json:"revertOf"`
	// Before: the values the change replaced, so it can be undone exactly.
	Before json.RawMessage `json:"before"`
}

func (r revisionRow) snapshot() revisionSnapshot {
	var s revisionSnapshot
	_ = json.Unmarshal(r.Snapshot, &s)
	return s
}

// revisionChangedKeys is what a revision changed: the top-level keys of a
// PATCH snapshot, or "op:<op>" for a whole-list snapshot. nil = not
// replayable. Mirrors changedKeys in web/src/features/revisions/previous.ts.
func revisionChangedKeys(r revisionRow) []string {
	s := r.snapshot()
	if s.Informational {
		return nil
	}
	if len(s.Patch) > 0 {
		keys := make([]string, 0, len(s.Patch))
		for k := range s.Patch {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}
	if s.Op != "" {
		return []string{"op:" + s.Op}
	}
	return nil
}

// changeWords is keys as a person reads them: "op:service.domains" is the
// domains change.
func changeWords(keys []string) string {
	out := make([]string, len(keys))
	for i, k := range keys {
		k = strings.TrimPrefix(k, "op:")
		if _, after, ok := strings.Cut(k, "."); ok {
			k = after
		}
		out[i] = k
	}
	return strings.Join(out, ", ")
}

// revisionChangedText is the CHANGED cell: the fields a patch touched or
// the env keys a secret write named, plus the revision it rolled back.
func revisionChangedText(r revisionRow) string {
	var out string
	switch {
	case len(r.ChangedKeys) > 0:
		out = "env " + strings.Join(r.ChangedKeys, ", ")
	default:
		if keys := revisionChangedKeys(r); len(keys) > 0 {
			out = strings.Join(keys, ", ")
		}
	}
	if of := r.snapshot().RevertOf; of != "" {
		if len(of) > 8 {
			of = of[:8]
		}
		out = strings.TrimSpace(out + " (revert of " + of + ")")
	}
	return truncate(out, 40)
}

func sortRevisionsNewestFirst(revs []revisionRow) []revisionRow {
	out := make([]revisionRow, 0, len(revs))
	for _, r := range revs {
		if _, err := time.Parse(time.RFC3339, r.CreatedAt); err == nil {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339, out[i].CreatedAt)
		b, _ := time.Parse(time.RFC3339, out[j].CreatedAt)
		return a.After(b)
	})
	return out
}

// Fields a service starts without, and how a PATCH puts each back.
// Mirrors DEFAULTS in previous.ts.
var revisionDefaults = map[string]struct {
	apply func(*kusoApi.PatchServiceRequest)
	label string
}{
	"healthcheck": {func(r *kusoApi.PatchServiceRequest) { r.Healthcheck = &kusoApi.Healthcheck{} }, "the default TCP port check"},
	"command":     {func(r *kusoApi.PatchServiceRequest) { r.Command = &[]string{} }, "the image's own start command"},
	"release":     {func(r *kusoApi.PatchServiceRequest) { r.Release = &kusoApi.PatchReleaseRequest{Clear: true} }, "no release command"},
}

// undoPlan is what `revision undo` does about the newest config change:
// put back the values it replaced (exact) or, for a change recorded
// before those were kept, replay the newest older revision that set exactly the same fields
// (target), or, when there is none, PATCH those fields back to their
// defaults. Mirrors useRolloutRevert in the web.
type undoPlan struct {
	change       revisionRow
	undoVars     bool
	exact        bool
	target       *revisionRow
	defaultPatch *kusoApi.PatchServiceRequest
	defaultLabel string
	// reapplies: change was itself a revert or undo, so undoing it puts
	// back what it took back. Names that change ("revision <id>" when it
	// is no longer listed).
	reapplies string
}

func revertedChange(change revisionRow, revs []revisionRow) string {
	of := change.snapshot().RevertOf
	if of == "" {
		return ""
	}
	for _, r := range revs {
		if r.ID != of {
			continue
		}
		if keys := revisionChangedKeys(r); keys != nil {
			return fmt.Sprintf("the %s change from %s ago", changeWords(keys), relativeAge(r.CreatedAt))
		}
		if r.Summary != "" {
			return fmt.Sprintf("the change from %s ago (%s)", relativeAge(r.CreatedAt), r.Summary)
		}
	}
	if len(of) > 8 {
		of = of[:8]
	}
	return "revision " + of
}

func isServiceChange(r revisionRow) bool {
	return revisionChangedKeys(r) != nil || r.snapshot().Op == "service.envSecret"
}

func isEnvVarChange(r revisionRow) bool {
	return r.snapshot().Op == "environment.overrides"
}

// newestAt is when the newest revision match accepts was made; ok is
// false when there is none.
func newestAt(revs []revisionRow, match func(revisionRow) bool) (at time.Time, ok bool) {
	for _, r := range sortRevisionsNewestFirst(revs) {
		if match(r) {
			at, _ = time.Parse(time.RFC3339, r.CreatedAt)
			return at, true
		}
	}
	return time.Time{}, false
}

func planUndo(revs []revisionRow) (*undoPlan, error) {
	sorted := sortRevisionsNewestFirst(revs)
	idx := -1
	for i, r := range sorted {
		if isServiceChange(r) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("no config change to undo")
	}
	change := sorted[idx]
	if change.Undoable {
		return &undoPlan{change: change, undoVars: true}, nil
	}
	if revisionChangedKeys(change) == nil {
		return nil, fmt.Errorf("the newest change set %s, and its earlier value is no longer stored; put it back with 'kuso env set'", strings.Join(change.ChangedKeys, ", "))
	}
	if len(change.snapshot().Before) > 0 {
		return &undoPlan{change: change, exact: true}, nil
	}
	keys := revisionChangedKeys(change)
	same := func(a, b []string) bool {
		return strings.Join(a, "\x00") == strings.Join(b, "\x00")
	}
	for _, r := range sorted[idx+1:] {
		if k := revisionChangedKeys(r); k != nil && same(k, keys) {
			r := r
			return &undoPlan{change: change, target: &r}, nil
		}
	}
	if slices.Contains(keys, "image") {
		e := &noEarlierImageError{keys: keys}
		if idx > 0 {
			e.newer = sorted[0]
		}
		return nil, e
	}
	patch := &kusoApi.PatchServiceRequest{}
	var labels []string
	for _, k := range keys {
		d, ok := revisionDefaults[k]
		if !ok {
			return nil, fmt.Errorf("the newest change (%s) has no earlier value and no default to go back to; pick a revision with 'kuso revision revert'", changeWords(keys))
		}
		d.apply(patch)
		labels = append(labels, d.label)
	}
	return &undoPlan{change: change, defaultPatch: patch, defaultLabel: strings.Join(labels, " and ")}, nil
}

// noEarlierImageError: the newest config change set the image (often the
// service's creation) and nothing older says which image came before.
// Deploys and promotes are not config changes, so undo passes them by.
type noEarlierImageError struct {
	keys  []string
	newer revisionRow
}

func (e *noEarlierImageError) Error() string { return e.with("<project>", "<service>") }

func (e *noEarlierImageError) with(project, service string) string {
	msg := ""
	if e.newer.ID != "" {
		what := e.newer.Summary
		if what == "" {
			what = "a deploy"
		}
		msg = fmt.Sprintf("undo takes back config changes, and the newest change (%s, %s ago) is a deploy, not one. ", what, relativeAge(e.newer.CreatedAt))
	}
	return msg + fmt.Sprintf("The newest config change (%s) has no earlier image to go back to. Deploy the image you want back with: kuso deploy image %s %s --tag <earlier tag> (the service's Releases tab lists the tags it ran)",
		changeWords(e.keys), project, service)
}

// planEnvUndo is planUndo for one environment: only its own variable
// changes can be taken back there.
func planEnvUndo(revs []revisionRow, env string) (*undoPlan, error) {
	for _, r := range sortRevisionsNewestFirst(revs) {
		if !isEnvVarChange(r) {
			continue
		}
		if !r.Undoable {
			return nil, fmt.Errorf("the newest variable change on %s (%s) no longer has its earlier values stored; put them back with 'kuso env set --env %s'", env, r.Summary, env)
		}
		return &undoPlan{change: r, undoVars: true}, nil
	}
	return nil, fmt.Errorf("no variable change on %s to undo", env)
}

// planCopyUndo is the plan for an environment made by 'kuso environment
// create': its settings live on its own copy of the service (svcRevs) and
// its variables on that copy's environment (envRevs), so the newest change
// of either kind is the one to undo.
func planCopyUndo(svcRevs, envRevs []revisionRow, env string) (*undoPlan, error) {
	svcAt, svcOK := newestAt(svcRevs, isServiceChange)
	envAt, envOK := newestAt(envRevs, isEnvVarChange)
	switch {
	case svcOK && (!envOK || svcAt.After(envAt)):
		return planUndo(svcRevs)
	case envOK:
		return planEnvUndo(envRevs, env)
	}
	return nil, fmt.Errorf("no change on %s to undo", env)
}

// valueLines is what a dry run shows the plan would put back, one
// "  field: now → back" line per field. Fields that can carry variable
// values or file contents are named only.
func (p *undoPlan) valueLines() []string {
	now := p.change.snapshot().Patch
	var back map[string]json.RawMessage
	switch {
	case p.exact:
		_ = json.Unmarshal(p.change.snapshot().Before, &back)
	case p.target != nil:
		back = p.target.snapshot().Patch
	default:
		return nil
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(now)) {
		if revisionValueHidden(k) {
			out = append(out, "  "+k+": changed back (values not shown)")
			continue
		}
		out = append(out, "  "+printableText(k+": "+revisionValueText(now[k])+" → "+revisionValueText(back[k])))
	}
	return out
}

func revisionValueHidden(field string) bool {
	f := strings.ToLower(field)
	return strings.Contains(f, "env") || strings.Contains(f, "secret") || strings.Contains(f, "file") || strings.Contains(f, "buildarg")
}

func revisionValueText(v json.RawMessage) string {
	if len(v) == 0 {
		return "(unset)"
	}
	return truncate(string(v), 80)
}

// describe reads after "undo" / "undid": "the healthcheck change from 2m
// ago by re-applying revision <id> (17h ago)".
func (p *undoPlan) describe() string {
	if p.reapplies == "" {
		return p.describeChange()
	}
	return p.describeChange() + " (it was itself an undo of " + p.reapplies + ", so this RE-APPLIES that change)"
}

func (p *undoPlan) describeChange() string {
	if p.undoVars {
		what := p.change.Summary
		if what == "" {
			what = "variables changed"
		}
		return fmt.Sprintf("the variable change from %s ago (%s)", relativeAge(p.change.CreatedAt), what)
	}
	what := fmt.Sprintf("the %s change from %s ago", changeWords(revisionChangedKeys(p.change)), relativeAge(p.change.CreatedAt))
	if p.exact {
		return what + " by putting back the values it replaced"
	}
	if p.target != nil {
		return fmt.Sprintf("%s by re-applying revision %s (%s ago)", what, p.target.ID, relativeAge(p.target.CreatedAt))
	}
	return fmt.Sprintf("%s by going back to %s", what, p.defaultLabel)
}

var (
	revisionUndoYes    bool
	revisionUndoDryRun bool
	revisionUndoEnv    string
)

var revisionUndoCmd = &cobra.Command{
	Use:   "undo <project> <service>",
	Short: "Undo a service's newest config change (Revert to previous / Revert to default)",
	Long: `Undo the newest replayable config change on a service: the dashboard's
"Revert to previous" / "Revert to default" on a failing rollout.

A variable change is undone exactly: every variable it set, changed or
removed goes back to its earlier value, secrets included. Any other change
goes back to the values it replaced, also when it was the first one. (For
a change recorded by an older server, an older revision that set exactly
the same fields is replayed, or the fields go back to their defaults.)
It's a service setting, so every environment rolls.
--env <name> undoes a change made on that environment alone; only it
rolls. On an environment made by 'kuso environment create' that is its
newest change of any kind ('kuso service set --env', 'kuso env set --env');
on any other environment, its newest variable change.
--dry-run prints the plan without changing anything.`,
	Example: `  kuso revision undo shop api --dry-run
  kuso revision undo shop api --yes
  kuso revision undo shop api --env staging --yes`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, service := args[0], args[1]
		env := strings.TrimSpace(revisionUndoEnv)
		if env == "" && envCopyTarget != nil {
			env = envCopyTarget.group
		}
		var svcRevs, envRevs []revisionRow
		if env == "" || envCopyTarget != nil {
			if err := listRevisionRows(&svcRevs, func() (*resty.Response, error) { return api.ListRevisions(project, "service", service) }); err != nil {
				return err
			}
		}
		if env != "" {
			if err := listRevisionRows(&envRevs, func() (*resty.Response, error) { return api.ListEnvRevisions(project, service, env) }); err != nil {
				return err
			}
		}
		revs := append(slices.Clone(svcRevs), envRevs...)
		var plan *undoPlan
		var err error
		switch {
		case env != "" && envCopyTarget != nil:
			plan, err = planCopyUndo(svcRevs, envRevs, env)
		case env != "":
			plan, err = planEnvUndo(envRevs, env)
		default:
			plan, err = planUndo(svcRevs)
		}
		if ie := (*noEarlierImageError)(nil); errors.As(err, &ie) {
			return errors.New(ie.with(project, displayService(service)))
		}
		if err != nil {
			return err
		}
		plan.reapplies = revertedChange(plan.change, revs)
		if revisionUndoDryRun {
			fmt.Printf("would undo %s\n", plan.describe())
			for _, l := range plan.valueLines() {
				fmt.Println(l)
			}
		}
		if plan.undoVars && (revisionUndoDryRun || !revisionUndoYes) {
			// Before the prompt too: removing a key this change added (a
			// generated secret) is what a bare "undo?" hides.
			resp, err := api.PlanUndoRevision(project, plan.change.ID)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("plan undo: %w", err)
			}
			var planned struct {
				Changes []varUndoChange `json:"changes"`
			}
			if err := json.Unmarshal(resp.Body(), &planned); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			for _, c := range planned.Changes {
				fmt.Println("  " + printableText(describeVarUndo(c, "by this change or a later one")))
			}
		}
		if revisionUndoDryRun {
			return nil
		}
		rolls := "Every environment rolls."
		if env != "" {
			rolls = "Only " + env + " rolls."
		}
		shown := displayService(service)
		if err := confirmDestructive(revisionUndoYes, fmt.Sprintf("%s/%s: undo %s? %s", project, shown, plan.describe(), rolls)); err != nil {
			return err
		}
		var resp *resty.Response
		if plan.undoVars || plan.exact {
			resp, err = api.UndoRevision(project, plan.change.ID)
		} else if plan.target != nil {
			resp, err = api.RevertRevision(project, plan.target.ID)
		} else {
			resp, err = api.PatchService(project, service, *plan.defaultPatch)
		}
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("undo: %w", err)
		}
		waitCmd := fmt.Sprintf("kuso rollout wait %s %s", project, shown)
		if env != "" {
			waitCmd += " --env " + env
		}
		fmt.Printf("%s/%s: undid %s; check the rollout with '%s'\n", project, shown, plan.describe(), waitCmd)
		return nil
	},
}

func listRevisionRows(out *[]revisionRow, list func() (*resty.Response, error)) error {
	resp, err := list()
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("list revisions: %w", err)
	}
	if err := json.Unmarshal(resp.Body(), out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

func init() {
	addRolloutWait(revisionUndoCmd, "env")
	revisionCmd.AddCommand(revisionUndoCmd)
	revisionUndoCmd.Flags().StringVar(&revisionUndoEnv, "env", "", "undo the newest change made on this `environment` only")
	revisionUndoCmd.Flags().BoolVarP(&revisionUndoYes, "yes", "y", false, "skip the confirmation prompt")
	revisionUndoCmd.Flags().BoolVar(&revisionUndoDryRun, "dry-run", false, "print what would be undone and change nothing")
}
