package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// indexNewline returns the index of the first '\n' or '\r' in s, or -1.
// Used to clip multi-line failure reasons down to their first line for
// table rendering — the full text is still available via `-o json`.
func indexNewline(s string) int {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return i
	}
	return -1
}

// `kuso build` — trigger and inspect builds.
//
//   kuso build trigger <project> <service> [--branch main]
//   kuso build list <project> <service> [-o json]
//
// `kuso redeploy <project> <service>` is the same as `build trigger` —
// kept as an alias because that's the verb people reach for.

var buildCmd = &cobra.Command{
	Use:   "build",
	Short: "Trigger and inspect builds",
}

var (
	buildTriggerBranch      string
	buildTriggerRef         string
	buildTriggerDryRun      bool
	buildTriggerCompileOnly bool
	buildTriggerFollow      bool
	buildTriggerEnv         string
	buildWaitTimeout        time.Duration
	buildSkipRollout        bool
	buildWaitCommit         string
	buildAppearTimeout      time.Duration
)

// buildSummaryRow is the slice of the builds list a wait needs.
type buildSummaryRow struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	// WaitingFor and QueuePosition say why a build isn't moving.
	WaitingFor    string      `json:"waitingFor,omitempty"`
	QueuePosition int         `json:"queuePosition,omitempty"`
	Stalled       *buildStall `json:"stalled,omitempty"`
}

// buildStall is why an in-flight build's pod hasn't started, e.g. no node
// has room for it.
type buildStall struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// progress is the line a wait prints when it changes.
func (b buildSummaryRow) progress() string {
	s := b.Status
	if b.QueuePosition > 0 {
		s += fmt.Sprintf(" (queue position %d)", b.QueuePosition)
	}
	if b.WaitingFor != "" {
		s += " (waiting for " + b.WaitingFor + ")"
	}
	if b.Stalled != nil && b.Stalled.Summary != "" {
		s += " (stalled: " + b.Stalled.Summary + ")"
	}
	return s
}

// classifyBuildStatus decides whether a build summary status is terminal.
// Unknown or empty statuses keep the wait going.
func classifyBuildStatus(id string, b buildSummaryRow) (terminal bool, err error) {
	switch b.Status {
	case "succeeded":
		return true, nil
	case "release-failed":
		// The image built but the release hook (migration) failed, so the
		// env was not promoted and the last green build stays live.
		if b.ErrorMessage != "" {
			return true, fmt.Errorf("build %s %s: %s", id, b.Status, b.ErrorMessage)
		}
		return true, fmt.Errorf("build %s %s (release hook failed; image not promoted)", id, b.Status)
	case "failed", "error", "cancelled", "superseded", "timeout":
		if b.ErrorMessage != "" {
			return true, fmt.Errorf("build %s %s: %s", id, b.Status, b.ErrorMessage)
		}
		return true, fmt.Errorf("build %s %s", id, b.Status)
	}
	return false, nil
}

// buildMissingGrace is how long a wait tolerates the build being absent
// from the list (pruned, wrong id) before failing instead of polling to
// the deadline. A build that was never listed gets the shorter
// buildUnknownGrace, enough for the server's cache to show a new one.
const (
	buildMissingGrace = time.Minute
	buildUnknownGrace = 10 * time.Second
)

// maxSupersedeFollows bounds how many superseding builds one wait follows.
const maxSupersedeFollows = 5

var supersededByRe = regexp.MustCompile(`superseded by (\S+)`)

// buildSupersededBy is the build that replaced b, when b was cancelled because
// a newer build of its branch took over. The builds list carries that only
// in the build's message ("superseded by <build>").
func buildSupersededBy(b buildSummaryRow) string {
	if b.Status != "cancelled" && b.Status != "superseded" {
		return ""
	}
	if m := supersededByRe.FindStringSubmatch(b.ErrorMessage); m != nil {
		return m[1]
	}
	return ""
}

// pollBuildToTerminal polls the builds list until build buildID reaches a
// terminal status, printing each status change, and returns the build it
// ended on and that status. A build superseded by a newer build of its
// branch is followed to that build, whose image carries its changes too.
// Transport errors and 5xx (the server restarting mid-deploy) are retried
// for about two minutes.
func pollBuildToTerminal(project, service, buildID string, timeout time.Duration) (string, string, error) {
	last, shown := "", ""
	follows := 0
	var missingSince time.Time
	grace := buildUnknownGrace
	p := newPoller(5*time.Second, timeout, 24)
	err := p.run("poll builds", func() (*resty.Response, error) {
		return api.ListBuilds(project, service)
	}, func(body []byte) (bool, error) {
		var items []buildSummaryRow
		if err := json.Unmarshal(body, &items); err != nil {
			return false, fmt.Errorf("decode builds: %w", err)
		}
		for _, b := range items {
			if b.ID != buildID {
				continue
			}
			missingSince, grace = time.Time{}, buildMissingGrace
			if line := b.progress(); line != shown {
				fmt.Printf("  build %s: %s\n", buildID, line)
				shown = line
			}
			last = b.Status
			if newer := buildSupersededBy(b); newer != "" && newer != buildID && follows < maxSupersedeFollows {
				follows++
				fmt.Printf("build %s was superseded by %s, a newer build of the same branch that includes its changes; following %s\n", buildID, newer, newer)
				buildID, shown, last = newer, "", ""
				return false, nil
			}
			return classifyBuildStatus(buildID, b)
		}
		if missingSince.IsZero() {
			missingSince = p.now()
		} else if p.now().Sub(missingSince) >= grace {
			return false, fmt.Errorf("build %s not found in %s/%s — check `kuso build list %s %s`", buildID, project, service, project, service)
		}
		return false, nil
	})
	if errors.Is(err, errPollTimeout) {
		return buildID, "", fmt.Errorf("build %s did not finish within %s (last status %q); re-attach with `kuso build wait %s %s %s`", buildID, timeout, last, project, service, buildID)
	}
	return buildID, last, err
}

// pickBuildToWait returns the build `kuso build wait` attaches to when no
// id is given: the newest build that hasn't finished, else the newest.
func pickBuildToWait(items []buildSummaryRow) (buildSummaryRow, bool) {
	for _, b := range items {
		if terminal, _ := classifyBuildStatus(b.ID, b); !terminal && b.Status != "skipped" {
			return b, true
		}
	}
	if len(items) > 0 {
		return items[0], true
	}
	return buildSummaryRow{}, false
}

var buildWaitCmd = &cobra.Command{
	Use:   "wait <project> <service> [build-id]",
	Short: "Block until a build is deployed and serving (default: the service's in-flight build)",
	Long: `Attach to a build that is already running, e.g. one started by a git
push, and block until it has built and the environments it deploys to
serve it. Exits non-zero when the build fails, is cancelled or its release
hook fails, when its pods crash, fail their health check or can't start,
and on timeout. --no-rollout stops at the end of the build. Without a
build id it waits on the newest unfinished build, or the newest build when
none is running. --commit waits for the build of that commit, e.g. right
after git push, and fails when none shows up within --appear-timeout.`,
	Example: `  kuso build wait shop web
  kuso build wait shop web --commit $(git rev-parse HEAD)
  kuso build wait shop web shop-web-1a2b3c4d5e6f-x7k2 --timeout 30m`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		id := ""
		if len(args) == 3 {
			id = args[2]
		}
		timeout := buildWaitTimeout
		if buildWaitCommit != "" {
			if id != "" {
				return asUsage(fmt.Errorf("give a build id or --commit, not both"))
			}
			if serviceRunsImage(args[0], args[1]) {
				return fmt.Errorf("%s/%s runs a prebuilt image, so no commit gets built; wait for its deploy with: kuso rollout wait %s %s", args[0], args[1], args[0], args[1])
			}
			// --timeout is the whole wait, the build showing up included.
			start := pollNow()
			var err error
			if id, err = buildForCommit(args[0], args[1], buildWaitCommit, min(buildAppearTimeout, timeout)); err != nil {
				return err
			}
			timeout -= pollNow().Sub(start)
		}
		return waitBuild(args[0], args[1], id, buildSkipRollout, timeout)
	},
}

// waitBuild is `build wait`: the build id, or with none the newest
// unfinished build (else the newest), until it is built and, unless
// skipRollout, served.
func waitBuild(project, service, id string, skipRollout bool, timeout time.Duration) error {
	if id == "" {
		resp, err := api.ListBuilds(project, service)
		if _, verr := pollVerdict("list builds", resp, err); verr != nil {
			return verr
		}
		var items []buildSummaryRow
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode builds: %w", err)
		}
		b, ok := pickBuildToWait(items)
		if !ok {
			return fmt.Errorf("%s/%s has no builds", project, service)
		}
		id = b.ID
	}
	fmt.Printf("waiting on build %s\n", id)
	until := pollNow().Add(timeout)
	res := buildWaitResult{Build: id}
	defer func() { jsonResult = res }()
	id, status, err := pollBuildToTerminal(project, service, id, timeout)
	res.Build, res.Status = id, status
	if err != nil {
		return err
	}
	fmt.Printf("build %s %s\n", id, status)
	if skipRollout || status != "succeeded" {
		return nil
	}
	lastRollout = nil
	err = waitBuildServing(project, service, id, "", until.Sub(pollNow()))
	res.Environments = lastRollout
	return err
}

// buildWaitResult is the result of build wait -o json: the build and the
// environments it waited on, not every environment of the project.
type buildWaitResult struct {
	Build        string          `json:"build"`
	Status       string          `json:"status,omitempty"`
	Environments []rolloutResult `json:"environments,omitempty"`
}

// buildForCommit is the id of the newest build of commit sha (a prefix),
// polling until one appears: a push's webhook can land after the push
// returns.
func buildForCommit(project, service, sha string, appear time.Duration) (string, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) < 7 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", asUsage(fmt.Errorf("--commit wants a commit sha of at least 7 hex characters, got %q", sha))
	}
	id := ""
	fmt.Printf("waiting for a build of %s\n", shortSha(sha))
	err := newPoller(5*time.Second, appear, 24).run("list builds", func() (*resty.Response, error) {
		return api.ListBuilds(project, service)
	}, func(body []byte) (bool, error) {
		var items []buildRow
		if err := json.Unmarshal(body, &items); err != nil {
			return false, fmt.Errorf("decode builds: %w", err)
		}
		if b, ok := commitBuild(items, sha, "production"); ok {
			id = b.ID
			return true, nil
		}
		return false, nil
	})
	if errors.Is(err, errPollTimeout) {
		return "", fmt.Errorf("no build of %s for %s/%s after %s; is the branch tracked and did the push touch this service's path? check `kuso build list %s %s`", shortSha(sha), project, service, appear, project, service)
	}
	return id, err
}

// commitBuild picks the build of sha to follow. A commit can have one build
// per env it was built for (a staging build of it besides production's), so
// the one live in env wins, then one still on its way, then the newest. The
// MCP wait tool picks the same way.
func commitBuild(items []buildRow, sha, env string) (buildRow, bool) {
	var match []buildRow
	for _, b := range items {
		if strings.HasPrefix(strings.ToLower(b.CommitSha), sha) {
			match = append(match, b)
		}
	}
	if len(match) == 0 {
		return buildRow{}, false
	}
	if i := slices.IndexFunc(match, func(b buildRow) bool { return slices.Contains(b.LiveEnvs, env) }); i >= 0 {
		return match[i], true
	}
	if i := slices.IndexFunc(match, func(b buildRow) bool { return len(b.LiveEnvs) == 0 && b.NotPromotedReason == "" }); i >= 0 {
		return match[i], true
	}
	return match[0], true
}

func shortSha(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

var buildTriggerCmd = &cobra.Command{
	Use:     "trigger <project> <service>",
	Aliases: []string{"redeploy", "deploy"},
	Short:   "Trigger a build for a service (defaults to the project's default branch)",
	Example: `  kuso build trigger shop web --follow
  kuso build trigger shop web --env staging
  kuso build trigger shop web --dry-run`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if buildTriggerDryRun {
			if buildTriggerCompileOnly {
				return fmt.Errorf("--dry-run and --compile-only are mutually exclusive")
			}
			// The service lookup makes a typo fail here instead of
			// printing a plan for something that doesn't exist.
			resp, err := api.GetService(args[0], args[1])
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("dry run: %w", err)
			}
			if err := branchNotFound(args[0], args[1], buildTriggerBranch); err != nil {
				return fmt.Errorf("dry run: %w", err)
			}
			fmt.Println(buildPlanLine(args[0], args[1], buildTriggerBranch, buildTriggerRef, buildTriggerEnv))
			return nil
		}
		req := kusoApi.CreateBuildRequest{
			Branch: buildTriggerBranch,
			Ref:    strings.ToLower(strings.TrimSpace(buildTriggerRef)),
			DryRun: buildTriggerCompileOnly,
			Env:    buildTriggerEnv,
		}
		resp, err := api.CreateBuild(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			if berr := branchNotFound(args[0], args[1], buildTriggerBranch); berr != nil {
				return fmt.Errorf("trigger build: %w", berr)
			}
			return fmt.Errorf("trigger build: %w", err)
		}
		line, id, err := triggerResultLine(resp.Body(), time.Now())
		if err != nil {
			return err
		}
		fmt.Println(line)
		if buildTriggerFollow && !buildTriggerCompileOnly && id != "" {
			id, status, ferr := pollBuildToTerminal(args[0], args[1], id, buildWaitTimeout)
			if ferr != nil {
				return ferr // non-zero exit on failed/timeout so CI/scripts catch it
			}
			fmt.Printf("build %s %s\n", id, status)
			if buildSkipRollout || status != "succeeded" {
				return nil
			}
			return waitBuildServing(args[0], args[1], id, buildTriggerEnv, buildWaitTimeout)
		}
		return nil
	},
}

// serviceRunsImage is true only when the service is readable and is
// runtime=image.
func serviceRunsImage(project, service string) bool {
	resp, err := api.GetService(project, service)
	if err != nil || resp.StatusCode() >= 300 {
		return false
	}
	var svc map[string]any
	return json.Unmarshal(resp.Body(), &svc) == nil && asString(mapAt(svc, "spec")["runtime"]) == "image"
}

// branchNotFound says so when the repo's branch list is readable, complete
// and lacks branch. Any doubt (no branch named, list unreadable) is nil.
func branchNotFound(project, service, branch string) error {
	if branch == "" {
		return nil
	}
	resp, err := api.RawGet(servicePath(project, service, "branches"))
	if err != nil || resp.StatusCode() >= 300 {
		return nil
	}
	var r struct {
		Branches  []string `json:"branches"`
		Truncated bool     `json:"truncated"`
	}
	if json.Unmarshal(resp.Body(), &r) != nil || r.Truncated || len(r.Branches) == 0 || slices.Contains(r.Branches, branch) {
		return nil
	}
	return fmt.Errorf("branch %s not found in the repo; kuso service branches %s %s lists them", branch, project, service)
}

// buildPlanLine is the --dry-run output. The server has no plan-only
// build mode (its dryRun still compiles on the shared buildkitd), so the
// plan is assembled client-side and nothing is created.
func buildPlanLine(project, service, branch, ref, env string) string {
	if branch == "" {
		branch = "(the env's / project's default branch)"
	}
	if ref == "" {
		ref = "(branch HEAD)"
	}
	if env == "" {
		env = "production"
	}
	return fmt.Sprintf("dry run: would build %s/%s branch=%s ref=%s env=%s — no build created (--compile-only runs a compile check on the builder)",
		project, service, branch, ref, env)
}

// triggerResultLine renders the trigger response. The server returns the
// flat BuildSummary shape (NOT the raw KusoBuild CR) plus `existing`,
// which is true when the trigger coalesced into an in-flight build for
// the same service+branch — that must not read as a fresh start.
func triggerResultLine(body []byte, now time.Time) (line, id string, err error) {
	var data struct {
		ID        string `json:"id"`
		Branch    string `json:"branch"`
		Status    string `json:"status"`
		StartedAt string `json:"startedAt"`
		CreatedAt string `json:"createdAt"`
		Existing  bool   `json:"existing"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return "", "", fmt.Errorf("decode response: %w", err)
	}
	if !data.Existing {
		return fmt.Sprintf("build %s started (branch=%s, status=%s)", data.ID, data.Branch, data.Status), data.ID, nil
	}
	since := data.StartedAt
	if since == "" {
		since = data.CreatedAt
	}
	age := ""
	if t, perr := time.Parse(time.RFC3339, since); perr == nil {
		age = " (started " + ageBetween(t, now) + " ago)"
	}
	return fmt.Sprintf("build %s already in progress%s — not starting another", data.ID, age), data.ID, nil
}

var (
	buildListLimit  int
	buildListOffset int
)

// buildRow is the server's flat BuildSummary wire shape. The old code
// decoded []KusoBuild and printed an empty table because
// metadata/spec/status were never populated.
type buildRow struct {
	ID           string `json:"id"`
	Branch       string `json:"branch"`
	CommitSha    string `json:"commitSha"`
	ImageTag     string `json:"imageTag"`
	Status       string `json:"status"`
	StartedAt    string `json:"startedAt"`
	FinishedAt   string `json:"finishedAt"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	// QueuePosition is the 1-based place in the cluster-wide
	// build queue; only set while status=queued.
	QueuePosition int `json:"queuePosition,omitempty"`
	// PromoteHold: the atomic same-repo promotion gate's hold
	// reason — Job green, image not rolled until every sibling
	// build of this commit is green. Set only while held.
	PromoteHold string `json:"promoteHold,omitempty"`
	// LiveEnvs: env groups this build is currently promoted to.
	LiveEnvs []string `json:"liveEnvs,omitempty"`
	// PromotedFrom: the env-group copy the build was made for, listed
	// because an env of this service runs or ran it by promotion.
	PromotedFrom string `json:"promotedFrom,omitempty"`
	// ServingEnvs: env groups whose ready pods run this build. nil on a
	// server that doesn't report it.
	ServingEnvs       []string `json:"servingEnvs"`
	WaitingFor        string   `json:"waitingFor,omitempty"`
	NotPromotedReason string   `json:"notPromotedReason,omitempty"`
	CancelReason      string   `json:"cancelReason,omitempty"`
	ReleaseJob        string   `json:"releaseJob,omitempty"`
	ReleaseLogTail    string   `json:"releaseLogTail,omitempty"`
	// Stalled explains an in-flight build whose pod hasn't started a
	// minute in (unschedulable, builder image pull failure, ...).
	Stalled *struct {
		Kind    string `json:"kind"`
		Summary string `json:"summary"`
	} `json:"stalled,omitempty"`
	// DeployChecks: how the build did on each env it served.
	DeployChecks []buildDeployCheck `json:"deployChecks,omitempty"`
}

type buildDeployCheck struct {
	Environment string `json:"environment"`
	State       string `json:"state"`
	Summary     string `json:"summary,omitempty"`
	Guard       string `json:"guard,omitempty"`
}

// deployCheck is the state of the build's deploy check on env. A check starts
// once the build's pods serve, so "" means it never did (or predates checks).
func (b buildRow) deployCheck(env string) string {
	for _, c := range b.DeployChecks {
		if c.Environment == env {
			return c.State
		}
	}
	return ""
}

// liveText is the LIVE cell: the envs serving the build, then the ones it
// was deployed to whose pods don't run it (yet).
func liveText(b buildRow) string {
	if b.ServingEnvs == nil {
		return strings.Join(b.LiveEnvs, ",")
	}
	out := slices.Clone(b.ServingEnvs)
	for _, e := range b.LiveEnvs {
		if !slices.Contains(b.ServingEnvs, e) {
			out = append(out, e+" (not serving)")
		}
	}
	return strings.Join(out, ",")
}

// rowReason is the one-line "why" for a build row, or "".
func rowReason(b buildRow) string {
	for _, r := range []string{b.ErrorMessage, b.PromoteHold, b.NotPromotedReason} {
		if r != "" {
			return r
		}
	}
	if b.Stalled != nil && b.Stalled.Summary != "" {
		return "stalled: " + b.Stalled.Summary
	}
	if b.WaitingFor != "" {
		return "waiting for " + b.WaitingFor
	}
	if b.PromotedFrom != "" {
		return "promoted from " + b.PromotedFrom
	}
	return ""
}

// previousBuild picks the rollback target for `build rollback --previous`:
// the newest succeeded build of the same branch that served env without a
// regression, older than the one live on it; without such a build, the newest
// succeeded one. items must be newest-first (the server's order).
func previousBuild(items []buildRow, env string) (string, error) {
	live := -1
	for i, b := range items {
		for _, e := range b.LiveEnvs {
			if e == env {
				live = i
				break
			}
		}
		if live >= 0 {
			break
		}
	}
	if len(items) == 0 {
		return "", fmt.Errorf("the service has no builds; an image service goes back with: kuso deploy image <project> <service> --tag <earlier tag> --env %s", env)
	}
	if live < 0 {
		return "", fmt.Errorf("no build is live on %s — name the build to roll back to", env)
	}
	branch := items[live].Branch
	// A build promoted from a copy is of the copy's branch; what the env
	// ran before is any earlier build (the server checks it ran there).
	promoted := items[live].PromotedFrom != ""
	newest := ""
	for _, b := range items[live+1:] {
		if b.Status != "succeeded" || b.ImageTag == "" || (!promoted && b.Branch != branch) {
			continue
		}
		if c := b.deployCheck(env); c != "" && c != "regressed" {
			return b.ID, nil
		}
		if newest == "" {
			newest = b.ID
		}
	}
	if newest != "" {
		return newest, nil
	}
	return "", fmt.Errorf("no earlier succeeded build of branch %q to roll %s back to", branch, env)
}

var buildListCmd = &cobra.Command{
	Use:     "list <project> <service>",
	Aliases: []string{"ls"},
	Short:   "List recent builds for a service (newest first)",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListBuildsPage(args[0], args[1], buildListLimit, buildListOffset)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list builds: %w", err)
		}
		// Truncation signal (X-Kuso-Truncated header). Stderr so
		// `-o json` stdout stays machine-parseable.
		if resp.Header().Get("X-Kuso-Truncated") == "true" {
			if next := resp.Header().Get("X-Kuso-Next-Offset"); next != "" {
				fmt.Fprintf(os.Stderr, "note: result truncated — more builds exist; continue with --offset %s\n", next)
			}
		}
		var items []buildRow
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		// Keep the server's newest-first order. Re-sorting on the startedAt
		// string sank queued builds (no startedAt yet) to the bottom.
		switch outputFormat {
		case "json":
			return jsonOut(items)
		case "table", "":
			printBuildTable(items)
			// An environment's copy of the service builds on its own; its
			// builds are that environment's.
			if buildListOffset == 0 {
				if copies, _, err := envCopiesOf(args[0]); err == nil {
					printCopyBuilds(args[0], stripPrefix(args[1], args[0]+"-"), copies)
				}
			}
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", outputFormat)
		}
	},
}

// printBuildTable renders one service's builds, newest first.
func printBuildTable(items []buildRow) {
	// Empty list: print a one-line "no builds" so polling scripts
	// can grep `^no builds` to detect the empty case instead of
	// trying to parse an empty-body table. Returning the
	// header-only frame was scriptable but ugly.
	if len(items) == 0 {
		emptyList(os.Stdout, "no builds yet — try `kuso build trigger <project> <service>`")
		return
	}
	// Add a REASON column only when at least one row has a failure
	// message — keeps successful-only listings narrow on small terms,
	// surfaces the actual cause when a build's failed so users don't
	// have to ssh to the cluster to find out why.
	showReason := false
	for _, b := range items {
		if rowReason(b) != "" {
			showReason = true
			break
		}
	}
	t := tablewriter.NewWriter(os.Stdout)
	header := []string{"ID", "BRANCH", "SHA", "TAG", "STATUS", "LIVE", "AGE"}
	if showReason {
		header = append(header, "REASON")
	}
	t.SetHeader(header)
	for _, b := range items {
		sha := displaySha(b.CommitSha)
		status := b.Status
		if b.Status == "queued" && b.QueuePosition > 0 {
			status = fmt.Sprintf("queued (#%d)", b.QueuePosition)
		}
		if b.PromoteHold != "" && (b.Status == "running" || b.Status == "pending") {
			// Only rewrite non-terminal rows: a stale annotation on
			// a terminal build must not masquerade as held.
			status = "held"
		}
		row := []string{
			b.ID,
			b.Branch,
			sha,
			b.ImageTag,
			status,
			liveText(b),
			relativeAge(b.StartedAt),
		}
		if showReason {
			reason := rowReason(b)
			// Cap to one line; the full text is in `-o json` for
			// scripts and in the archived build log for humans.
			if i := indexNewline(reason); i >= 0 {
				reason = reason[:i]
			}
			if len(reason) > 80 {
				reason = reason[:77] + "..."
			}
			row = append(row, reason)
		}
		t.Append(row)
	}
	t.Render()
}

func printCopyBuilds(project, service string, copies map[string]envCopy) {
	var groups []envCopy
	for _, c := range copies {
		if c.base == service {
			groups = append(groups, c)
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].group < groups[j].group })
	for _, c := range groups {
		resp, err := api.ListBuildsPage(project, c.name, buildListLimit, 0)
		if checkRespErr(resp, err) != nil {
			continue
		}
		var items []buildRow
		if json.Unmarshal(resp.Body(), &items) != nil {
			continue
		}
		fmt.Printf("\n%s environment:\n", c.group)
		printBuildTable(items)
	}
}

// buildLatestRows decodes the /builds/latest payload (map keyed by
// service short-name → build summary) into sorted table rows of
// {service, id, branch, sha12, tag, status, age}. ok=false means the
// body wasn't that shape and the caller should fall back to JSON so a
// differently-shaped response is never silently dropped. The service
// key — the thing that makes the map useful — becomes the first column,
// which is why `-o table` is renderable here at all.
func buildLatestRows(body []byte) ([][]string, bool) {
	var m map[string]struct {
		ID        string `json:"id"`
		Branch    string `json:"branch"`
		CommitSha string `json:"commitSha"`
		ImageTag  string `json:"imageTag"`
		Status    string `json:"status"`
		StartedAt string `json:"startedAt"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, false
	}
	services := make([]string, 0, len(m))
	for s := range m {
		services = append(services, s)
	}
	sort.Strings(services)
	rows := make([][]string, 0, len(m))
	for _, s := range services {
		b := m[s]
		sha := b.CommitSha
		if len(sha) > 12 {
			sha = sha[:12]
		}
		rows = append(rows, []string{s, b.ID, b.Branch, sha, b.ImageTag, b.Status, relativeAge(b.StartedAt)})
	}
	return rows, true
}

// displaySha shortens a commit SHA for the table. For manual/branch
// builds the server reports the synthesized ref (e.g. "main-ms1z0ez8")
// as commitSha; show "-" rather than pass that off as a commit.
func displaySha(s string) string {
	if len(s) < 7 {
		return "-"
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return "-"
		}
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// relativeAge converts an ISO8601 timestamp to "<n>m" / "<n>h" / "<n>d".
func relativeAge(iso string) string {
	if iso == "" {
		return "-"
	}
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	return ageBetween(t, time.Now())
}

func ageBetween(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func init() {
	rootCmd.AddCommand(buildCmd)

	buildCmd.AddCommand(buildTriggerCmd)
	buildCmd.AddCommand(buildWaitCmd)
	buildWaitCmd.Flags().DurationVar(&buildWaitTimeout, "timeout", 20*time.Minute, "how long the whole wait may take: the build, its rollout and the deploy check")
	buildWaitCmd.Flags().BoolVar(&buildSkipRollout, "no-rollout", false, "stop when the build finishes instead of when its pods serve it")
	buildWaitCmd.Flags().BoolVar(&noVerify, "no-verify", false, "stop when its pods serve it, without waiting for the deploy check's verdict")
	buildWaitCmd.Flags().StringVar(&buildWaitCommit, "commit", "", "wait for the build of this `sha` (short or full), e.g. after git push")
	buildWaitCmd.Flags().DurationVar(&buildAppearTimeout, "appear-timeout", 3*time.Minute, "with --commit, how long to wait for its build to show up")
	buildTriggerCmd.Flags().StringVar(&buildTriggerBranch, "branch", "", "branch to build (default: project default branch)")
	buildTriggerCmd.Flags().StringVar(&buildTriggerRef, "ref", "", "full 40-character commit SHA to build (use --branch for a branch head)")
	buildTriggerCmd.Flags().BoolVar(&buildTriggerDryRun, "dry-run", false, "print what would build without creating a build")
	buildTriggerCmd.Flags().BoolVar(&buildTriggerCompileOnly, "compile-only", false, "run a real build on the shared builder (compile + assemble image) but skip push and env promotion")
	buildTriggerCmd.Flags().BoolVarP(&buildTriggerFollow, "follow", "f", false, "block until the build is built, deployed and serving; non-zero exit when it or its pods fail")
	buildTriggerCmd.Flags().DurationVar(&buildWaitTimeout, "timeout", 20*time.Minute, "with --follow, how long to wait for the build, and again for its rollout")
	buildTriggerCmd.Flags().BoolVar(&buildSkipRollout, "no-rollout", false, "with --follow, stop when the build finishes")
	buildTriggerCmd.Flags().BoolVar(&noVerify, "no-verify", false, "with --follow, stop when it serves, without waiting for the deploy check's verdict")
	buildTriggerCmd.Flags().StringVar(&buildTriggerEnv, "env", "", "build for this environment (staging, preview-pr-N): uses its branch and its build-time env vars")

	buildCmd.AddCommand(buildListCmd)
	buildListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	buildListCmd.Flags().IntVar(&buildListLimit, "limit", 0, "max builds to return (0 = server default; the archive keeps only the newest 100)")
	buildListCmd.Flags().IntVar(&buildListOffset, "offset", 0, "builds to skip (from X-Kuso-Next-Offset when a page was truncated)")

	// `kuso build latest <project>` — the newest build per service in a
	// project. Server returns a map keyed by service short-name →
	// build summary; `--env` filters to an env-group's branch.
	var buildLatestEnv string
	buildLatestCmd := &cobra.Command{
		Use:   "latest <project>",
		Short: "Show the latest build per service in a project",
		Long: `Return the newest build for each service in a project (map keyed by
service short-name). Pass --env to filter to an env-group's branch
(e.g. production, staging, preview-pr-7); omit it for the newest build
per service regardless of branch.`,
		Args: cobra.ExactArgs(1),
		Example: `  kuso build latest shop -o json
  kuso build latest shop --env production`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			path := "/api/projects/" + url.PathEscape(args[0]) + "/builds/latest"
			if buildLatestEnv != "" {
				path += "?env=" + url.PathEscape(buildLatestEnv)
			}
			resp, err := api.RawGet(path)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("build latest: %w", err)
			}
			// Server returns map[service]buildSummary.
			switch outputFormat {
			case "json":
				var out map[string]any
				if err := json.Unmarshal(resp.Body(), &out); err != nil {
					return fmt.Errorf("decode response: %w", err)
				}
				return jsonOut(out)
			case "table", "":
				rows, ok := buildLatestRows(resp.Body())
				if !ok {
					// Unexpected shape — emit JSON rather than silently
					// dropping data (same fallback rule as `db sql`).
					var out any
					if err := json.Unmarshal(resp.Body(), &out); err != nil {
						return fmt.Errorf("decode response: %w", err)
					}
					return jsonOut(out)
				}
				if len(rows) == 0 {
					emptyList(os.Stdout, "no builds yet — try `kuso build trigger <project> <service>`")
					return nil
				}
				t := tablewriter.NewWriter(os.Stdout)
				t.SetHeader([]string{"SERVICE", "ID", "BRANCH", "SHA", "TAG", "STATUS", "AGE"})
				for _, r := range rows {
					t.Append(r)
				}
				t.Render()
				return nil
			default:
				return fmt.Errorf("unsupported output format %q", outputFormat)
			}
		},
	}
	buildLatestCmd.Flags().StringVar(&buildLatestEnv, "env", "", "env-group filter (production, staging, preview-pr-N)")
	// Its own Example documents `-o json`, which errored with
	// "unknown shorthand flag" because the flag was never registered.
	buildLatestCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	buildCmd.AddCommand(buildLatestCmd)

	var (
		buildRollbackEnv      string
		buildRollbackPrevious bool
		buildRollbackForce    bool
		buildRollbackYes      bool
	)
	rollbackCmd := &cobra.Command{
		Use:   "rollback <project> <service> [build]",
		Short: "Re-point an environment at a previous successful build's image",
		Long: `Re-point an environment at a previous successful build's image.

Defaults to the production env. Pass --env to roll back a named env
(staging, qa, preview-pr-N) instead — without it a rollback aimed at
staging would silently roll PRODUCTION back.

--previous picks the build for you: the newest older build of the same
branch that served the env without a regression. Unless --force (project
admin), the server refuses a build from a different branch than the env
deploys, and one made for a pull request or another env.

The env's pods roll to the older image right away, so it asks for
confirmation; pass --yes to skip it.`,
		Example: `  kuso build rollback shop api shop-api-3abf9b99
  kuso build rollback shop api shop-api-3abf9b99 --env staging
  kuso build rollback shop api --previous`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			target := defaultEnv(buildRollbackEnv)
			var build string
			switch {
			case len(args) == 3 && buildRollbackPrevious:
				return fmt.Errorf("pass a build or --previous, not both")
			case len(args) == 3:
				build = args[2]
			case buildRollbackPrevious:
				resp, err := api.ListBuilds(args[0], args[1])
				if err := checkRespErr(resp, err); err != nil {
					return fmt.Errorf("list builds: %w", err)
				}
				var items []buildRow
				if err := json.Unmarshal(resp.Body(), &items); err != nil {
					return fmt.Errorf("decode builds: %w", err)
				}
				if build, err = previousBuild(items, target); err != nil {
					return err
				}
			default:
				return fmt.Errorf("name the build to roll back to, or pass --previous")
			}
			if err := confirmDestructive(buildRollbackYes, fmt.Sprintf(
				"Roll %s/%s (%s) back to build %s? Its pods restart on the older image.", args[0], displayService(args[1]), target, build)); err != nil {
				return err
			}
			resp, err := api.RollbackBuild(args[0], args[1], build, buildRollbackEnv, buildRollbackForce)
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			fmt.Printf("rolled %s/%s (%s) back to build %s\n", args[0], displayService(args[1]), target, build)
			if f := cmd.Flags().Lookup("wait"); f == nil || f.Value.String() != "true" {
				fmt.Fprintf(os.Stderr, "  it is rolling out now; wait until it serves with: kuso rollout wait %s %s%s\n",
					args[0], displayService(args[1]), envFlag(target))
			}
			return nil
		},
	}
	rollbackCmd.Flags().StringVar(&buildRollbackEnv, "env", "", "environment to roll back (default production)")
	rollbackCmd.Flags().BoolVar(&buildRollbackPrevious, "previous", false, "roll back to the build before the one live on the env")
	rollbackCmd.Flags().BoolVar(&buildRollbackForce, "force", false, "allow a build from a different branch, pull request or env (project admin)")
	rollbackCmd.Flags().BoolVarP(&buildRollbackYes, "yes", "y", false, "skip the confirmation prompt")
	addRolloutWait(rollbackCmd, "env")
	buildCmd.AddCommand(rollbackCmd)

	var retryFollow bool
	var retryTimeout time.Duration
	retryReleaseCmd := &cobra.Command{
		Use:   "retry-release <project> <service> <build>",
		Short: "Re-run a release-failed build's release hook and promote it on success",
		Long: `Re-run the release hook (migration) of a build whose image built fine
but whose release hook failed. On success the image is promoted exactly
as a fresh green build would be. --follow waits for the hook and the
rollout.`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			resp, err := api.RetryRelease(args[0], args[1], args[2])
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("retry release: %w", err)
			}
			var out struct {
				Job string `json:"job"`
			}
			_ = json.Unmarshal(resp.Body(), &out)
			fmt.Printf("release hook of %s queued for retry (job %s)\n", args[2], out.Job)
			if !retryFollow {
				return nil
			}
			// The retry sets the build running before it answers, so the
			// wait can't read the old release-failed state.
			return waitBuild(args[0], args[1], args[2], false, retryTimeout)
		},
	}
	retryReleaseCmd.Flags().BoolVarP(&retryFollow, "follow", "f", false, "wait for the release hook and the rollout; non-zero exit if either fails")
	retryReleaseCmd.Flags().DurationVar(&retryTimeout, "timeout", 30*time.Minute, "with --follow, how long to wait")
	buildCmd.AddCommand(retryReleaseCmd)

	cancelCmd := &cobra.Command{
		Use:   "cancel <project> <service> [build]",
		Short: "Stop an in-flight build (default: the newest one running)",
		Long: "Stop a running or pending build. The build CR is preserved with " +
			"phase=cancelled so it stays visible in `kuso build list`. Returns " +
			"409 when the build already reached a terminal phase. Without a build " +
			"id it stops the newest build that hasn't finished.",
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			id := ""
			if len(args) == 3 {
				id = args[2]
			} else {
				resp, err := api.ListBuilds(args[0], args[1])
				if err := checkRespErr(resp, err); err != nil {
					return fmt.Errorf("list builds: %w", err)
				}
				var items []buildSummaryRow
				if err := json.Unmarshal(resp.Body(), &items); err != nil {
					return fmt.Errorf("decode builds: %w", err)
				}
				b, ok := pickBuildToWait(items)
				if done, _ := classifyBuildStatus(b.ID, b); !ok || done || b.Status == "skipped" {
					return fmt.Errorf("%s/%s has no build in flight", args[0], args[1])
				}
				id = b.ID
			}
			resp, err := api.CancelBuild(args[0], args[1], id)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("cancel build: %w", err)
			}
			fmt.Printf("build %s cancelled\n", id)
			return nil
		},
	}
	buildCmd.AddCommand(cancelCmd)

	// `kuso redeploy <project> <service>` shortcut at top level.
	redeployCmd := &cobra.Command{
		Use:   "redeploy <project> <service>",
		Short: "Trigger a fresh build + deploy of a service",
		Args:  cobra.ExactArgs(2),
		RunE:  buildTriggerCmd.RunE,
	}
	// redeploy reuses buildTriggerCmd.RunE verbatim, so it must bind
	// EVERY flag that RunE reads — it reads buildTriggerDryRun and
	// buildTriggerFollow too. Binding only branch/ref made
	// `kuso redeploy p api --follow` fail with "unknown flag" despite
	// the two commands being documented as equivalent. The flags must
	// also MATCH trigger's registrations: an earlier revision dropped
	// the -f shorthand and described --follow as "stream build logs",
	// which the shared RunE has never done (it polls to a terminal
	// state) — keep shorthand + help text identical to trigger's.
	redeployCmd.Flags().StringVar(&buildTriggerBranch, "branch", "", "branch to deploy")
	redeployCmd.Flags().StringVar(&buildTriggerRef, "ref", "", "full 40-character commit SHA to build (use --branch for a branch head)")
	redeployCmd.Flags().BoolVar(&buildTriggerDryRun, "dry-run", false, "print what would build without creating a build")
	redeployCmd.Flags().BoolVar(&buildTriggerCompileOnly, "compile-only", false, "run a real build on the shared builder (compile + assemble image) but skip push and env promotion")
	redeployCmd.Flags().BoolVarP(&buildTriggerFollow, "follow", "f", false, "block until the build is built, deployed and serving; non-zero exit when it or its pods fail")
	redeployCmd.Flags().DurationVar(&buildWaitTimeout, "timeout", 20*time.Minute, "with --follow, how long to wait for the build, and again for its rollout")
	redeployCmd.Flags().BoolVar(&buildSkipRollout, "no-rollout", false, "with --follow, stop when the build finishes")
	redeployCmd.Flags().BoolVar(&noVerify, "no-verify", false, "with --follow, stop when it serves, without waiting for the deploy check's verdict")
	redeployCmd.Flags().StringVar(&buildTriggerEnv, "env", "", "build for this environment (staging, preview-pr-N): uses its branch and its build-time env vars")
	rootCmd.AddCommand(redeployCmd)
}
