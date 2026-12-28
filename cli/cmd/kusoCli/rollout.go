package kusoCli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
)

// rolloutError is a deploy that isn't serving: the env's state and why.
type rolloutError struct {
	state string
	msg   string
}

func (e *rolloutError) Error() string     { return e.msg }
func (e *rolloutError) ErrorCode() string { return e.state }

// lastRollout is what the newest poll of a wait saw.
var lastRollout []rolloutResult

// rolloutResult is one env in the "result" of 'rollout wait -o json'.
type rolloutResult struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	State       string `json:"state"`
	// base is the service a copy belongs to (Service for any other).
	base string
	// Verdict is the deploy check of the change, once it has one.
	Verdict *rolloutVerdictResult `json:"verdict,omitempty"`
	// ServingSince is when the env's current version finished rolling out.
	ServingSince string `json:"-"`
}

const (
	rolloutSettled = "settled"
	rolloutWaiting = "waiting"
	rolloutFailing = "failing"
)

// rolloutVerdict reads one env's status. A failing verdict is provisional
// (a slow starter fails its first health checks); rolloutFailHold decides
// when it stands.
func rolloutVerdict(status map[string]any) string {
	state, pending := asString(status["state"]), asString(status["rolloutPending"])
	if pending == "applying" {
		return rolloutWaiting
	}
	if asString(status["applyError"]) != "" {
		return rolloutFailing
	}
	if servesDespiteReleaseFailure(status) {
		if pending == "" {
			return rolloutSettled
		}
		return rolloutWaiting
	}
	switch state {
	case "rollout_failing", "crashlooping", "stuck", "release_failed", "build_failed", "no_image":
		return rolloutFailing
	case "stopped":
		// A volume backup stops the env and starts it again. Older servers
		// also said "scaled to 0 replicas" for a start the Deployment had
		// not caught up with yet; a real stop says "kuso stop".
		if d := asString(status["stateDetail"]); strings.Contains(d, "kuso starts it again") || d == "scaled to 0 replicas" {
			return rolloutWaiting
		}
		return rolloutFailing
	case "sleeping":
		return rolloutSettled
	case "running":
		if pending == "" {
			return rolloutSettled
		}
	}
	return rolloutWaiting
}

// servesDespiteReleaseFailure reports an env whose newest build was held back
// by its release hook. It runs the build before, with every change made since.
func servesDespiteReleaseFailure(status map[string]any) bool {
	return asString(status["state"]) == "release_failed" && asString(status["stateDetail"]) == "last green build still serving"
}

// notApplied reports an env the operator hasn't rendered the change for:
// still applying it, or a new service with no Deployment at all yet.
func notApplied(status map[string]any) bool {
	return asString(status["rolloutPending"]) == "applying" ||
		asString(status["state"]) == "unknown" && asString(status["stateDetail"]) == ""
}

// rolloutFailHold is how long a failing state must last before the wait
// gives up on it.
func rolloutFailHold(status map[string]any) time.Duration {
	switch asString(status["state"]) {
	case "stopped", "no_image":
		return 0
	case "build_failed", "release_failed":
		if asString(status["stateDetail"]) == "nothing is running" || asString(status["stateDetail"]) == "no replicas are ready" {
			// It may be starting: the state is an older build's.
			return time.Minute
		}
		return 0
	}
	if asString(mapAt(status, "rollout")["kind"]) == "healthcheck" {
		return time.Minute
	}
	return 20 * time.Second
}

// rolloutReason is the text a failed wait ends with.
func rolloutReason(status map[string]any, now time.Time) string {
	if e := asString(status["applyError"]); e != "" {
		return "kuso could not apply the change: " + truncate(oneLine(e), 300)
	}
	out := envStatusReason(status)
	if facts := envStatusFacts(status, now); len(facts) > 0 {
		out += " (" + strings.Join(facts, "; ") + ")"
	}
	return out
}

// waitRollout blocks until every matching env of project serves its last
// change, or one of them has failed to. services and groups narrow the
// match; empty means all.
func waitRollout(project string, services, groups []string, timeout time.Duration) error {
	target := project
	if len(services) == 1 {
		target += "/" + displayService(services[0])
	}
	shown := map[string]string{}
	failingSince := map[string]time.Time{}
	okPolls, superseded := 0, 0
	last := ""
	unapplied := false // what last names never reached the cluster
	p := newPoller(3*time.Second, timeout, 24)
	// The first read must not predate the change being waited for.
	p.sleep(2 * time.Second)
	err := p.run("poll rollout", func() (*resty.Response, error) {
		return api.GetEnvironments(project)
	}, func(body []byte) (bool, error) {
		var envs []map[string]any
		if err := json.Unmarshal(body, &envs); err != nil {
			return false, fmt.Errorf("decode environments: %w", err)
		}
		matched, waiting := 0, 0
		result := []rolloutResult{}
		defer func() { lastRollout = result }()
		for _, e := range envs {
			svc, group := short(asString(mapAt(e, "spec")["service"]), project), envGroupOf(e)
			base := envBaseService(e, project)
			if !envMatches(base, group, project, services, groups) && !namesCopy(svc, base, project, services) {
				continue
			}
			matched++
			status := mapAt(e, "status")
			key := base + " (" + group + ")"
			verdict := rolloutVerdict(status)
			line := rolloutLine(status, verdict)
			if shown[key] != line {
				fmt.Printf("  %s: %s\n", key, line)
				shown[key] = line
			}
			result = append(result, rolloutResult{Service: svc, Environment: group, State: asString(status["state"]), base: base, ServingSince: asString(status["rolloutCompletedAt"])})
			switch verdict {
			case rolloutSettled:
				delete(failingSince, key)
				if other := supersededBy(e, rolloutWant); other != "" {
					// Once may be a replica that hasn't seen the deploy yet.
					if superseded++; superseded < 3 {
						waiting++
						last, unapplied = key+": still on "+other, false
						continue
					}
					return false, &rolloutError{state: "superseded", msg: fmt.Sprintf("%s runs %s, not %s: another image was deployed after it", key, other, rolloutWant.Image)}
				}
			case rolloutWaiting:
				delete(failingSince, key)
				waiting++
				last, unapplied = key+": "+line, notApplied(status)
			case rolloutFailing:
				waiting++
				if failingSince[key].IsZero() {
					failingSince[key] = p.now()
				}
				if p.now().Sub(failingSince[key]) >= rolloutFailHold(status) {
					return false, rolloutFailure(project, base, group, asString(mapAt(e, "spec")["runtime"]), status, p.now())
				}
				last, unapplied = key+": "+line, false
			}
		}
		if matched == 0 {
			return false, &apiError{msg: fmt.Sprintf("%s has no %s environment; list them with: kuso environment list %s", target, strings.Join(groups, "/"), project), status: 404, code: "not_found"}
		}
		if waiting > 0 {
			okPolls = 0
			return false, nil
		}
		okPolls++
		return okPolls >= 2, nil
	})
	if errors.Is(err, errPollTimeout) {
		msg := fmt.Sprintf("%s is not serving after %s: %s", target, timeout, last)
		if unapplied {
			msg += "; nothing picked the change up, so check that kuso-operator is running: kuso health"
		}
		return &rolloutError{state: "timeout", msg: msg}
	}
	return err
}

// rolloutDone is the line a successful wait ends with: served, unless an
// env it waited for is asleep. Then nothing has run the change yet, so it
// is not verified.
func rolloutDone(project, served string) string {
	var asleep []string
	for _, r := range lastRollout {
		if r.State == "sleeping" {
			asleep = append(asleep, fmt.Sprintf("not verified: asleep. %s (%s) starts the change on its next request; nothing has run it yet.\n  check it now: kuso project service wake %s %s --env %s && kuso rollout wait %s %s --env %s",
				r.base, r.Environment, project, r.base, r.Environment, project, r.base, r.Environment))
		}
	}
	if len(asleep) == 0 {
		return served
	}
	return strings.Join(asleep, "\n")
}

// envMatches reports whether an env is one being waited for. With no env
// named, a clone (web-staging for web) is not the service itself.
func envMatches(svc, group, project string, services, groups []string) bool {
	if len(groups) > 0 && !slices.Contains(groups, group) {
		return false
	}
	if len(services) == 0 {
		return true
	}
	// A name given with the project's prefix, or one that starts like the
	// project (ux6-app-staging in ux6-app).
	return slices.ContainsFunc(services, func(s string) bool {
		return slices.ContainsFunc([]string{s, stripPrefix(s, project+"-")}, func(s string) bool {
			return svc == s || svc == s+"-"+group
		})
	})
}

// envBaseService is the service env belongs to as a user sees it: for an
// env group's copy (web-staging), the service it copies (web).
func envBaseService(e map[string]any, project string) string {
	if src := asString(mapAt(mapAt(e, "metadata"), "annotations")[annGroupSource]); src != "" {
		return short(src, project)
	}
	return short(asString(mapAt(e, "spec")["service"]), project)
}

// namesCopy reports whether services names the copy svc itself: a copy
// has one environment, so whichever env the command defaulted to, that
// one is meant.
func namesCopy(svc, base, project string, services []string) bool {
	return svc != base && slices.ContainsFunc(services, func(s string) bool {
		return s == svc || stripPrefix(s, project+"-") == svc
	})
}

func rolloutLine(status map[string]any, verdict string) string {
	switch asString(status["rolloutPending"]) {
	case "applying":
		return "applying the change"
	case "starting":
		if verdict == rolloutWaiting {
			return "starting the new pods"
		}
	}
	label := serviceStatusLabel(asString(status["state"]))
	switch verdict {
	case rolloutFailing:
		// No ages here: the line is printed again whenever it changes.
		return label + ": " + cmp.Or(truncate(oneLine(asString(status["applyError"])), 300), envStatusReason(status))
	case rolloutSettled:
		if asString(status["state"]) == "sleeping" {
			return "Sleeping (the new version starts on the next request)"
		}
	}
	return label
}

// failingRolloutHints are the commands for a failing rollout of svc in
// group. Every one names the env: without --env they act on production.
// back is empty when there is nothing to roll back to (a first deploy; for
// an image service, nothing still serving for rollout revert to go back to).
func failingRolloutHints(project, svc, group, runtime string, canPrevious bool) (look, back string) {
	env := ""
	if group != "" && group != "production" {
		env = " --env " + group
	}
	look = fmt.Sprintf("kuso service crash %s %s%s", project, svc, env)
	switch {
	case !canPrevious:
	case runtime == "image":
		back = fmt.Sprintf("kuso rollout revert %s %s%s", project, svc, env)
	default:
		back = fmt.Sprintf("kuso build rollback %s %s --previous%s", project, svc, env)
	}
	return look, back
}

// canGoBack: rollout revert needs a version still serving; build rollback
// needs an earlier build.
func canGoBack(project, svc, group, runtime string, status map[string]any) bool {
	if runtime != "image" {
		return hasPreviousBuild(project, svc, group)
	}
	if b, _ := mapAt(status, "rollout")["previousServing"].(bool); b {
		return true
	}
	ready, _ := mapAt(status, "replicas")["ready"].(float64)
	return ready > 0
}

// hasPreviousBuild reports whether `build rollback --previous` has a
// build to go back to on group. Unknown (no session, API error) reads as
// yes so the hint is not lost to a transient failure.
func hasPreviousBuild(project, svc, group string) bool {
	if api == nil {
		return true
	}
	resp, err := api.ListBuilds(project, svc)
	if checkRespErr(resp, err) != nil {
		return true
	}
	var items []buildRow
	if json.Unmarshal(resp.Body(), &items) != nil {
		return true
	}
	_, err = previousBuild(items, defaultEnv(group))
	return err == nil
}

func rolloutFailure(project, svc, group, runtime string, status map[string]any, now time.Time) error {
	state := asString(status["state"])
	if asString(status["applyError"]) != "" {
		state = "apply_failed"
	}
	msg := fmt.Sprintf("%s/%s (%s) is not serving the new version. %s: %s", project, svc, group,
		serviceStatusLabel(asString(status["state"])), rolloutReason(status, now))
	switch state {
	case "rollout_failing", "crashlooping", "stuck":
		look, back := failingRolloutHints(project, svc, group, runtime, canGoBack(project, svc, group, runtime, status))
		// No container ran, so there is no crash to look at.
		if asString(mapAt(status, "stuck")["reason"]) == "unschedulable" {
			look = roomHint(project, svc+envFlag(group))
		}
		msg += "\n  look:      " + look
		if back != "" {
			msg += fmt.Sprintf("\n  roll back: %s, or kuso revision undo %s %s%s for a config change", back, project, svc, envFlag(group))
		} else if runtime == "image" {
			msg += fmt.Sprintf("\n  roll back: no earlier version is serving to go back to; deploy a tag that works (kuso deploy image %s %s%s --tag <tag>), or kuso revision undo %s %s%s undoes a config change", project, svc, envFlag(group), project, svc, envFlag(group))
		} else {
			msg += fmt.Sprintf("\n  roll back: no earlier build to go back to; kuso revision undo %s %s%s undoes a config change", project, svc, envFlag(group))
		}
	case "stopped":
		msg += fmt.Sprintf("\n  start it: kuso project service start %s %s", project, svc)
	}
	return &rolloutError{state: state, msg: msg}
}

// waitBuildServing waits for a succeeded build's environments to serve it.
func waitBuildServing(project, service, id, env string, timeout time.Duration) error {
	until := pollNow().Add(timeout)
	var groups []string
	reason := ""
	p := newPoller(3*time.Second, min(30*time.Second, timeout), 24)
	err := p.run("poll builds", func() (*resty.Response, error) {
		return api.ListBuilds(project, service)
	}, func(body []byte) (bool, error) {
		var items []buildRow
		if err := json.Unmarshal(body, &items); err != nil {
			return false, fmt.Errorf("decode builds: %w", err)
		}
		for _, b := range items {
			if b.ID == id {
				groups, reason = b.LiveEnvs, b.NotPromotedReason
			}
		}
		return len(groups) > 0 || reason != "", nil
	})
	if err != nil && !errors.Is(err, errPollTimeout) {
		return err
	}
	if env != "" {
		if !slices.Contains(groups, env) {
			return &rolloutError{state: "not_promoted", msg: fmt.Sprintf("build %s was not deployed to %s%s", id, env, prefixed(": ", reason))}
		}
		groups = []string{env}
	}
	if len(groups) == 0 {
		if reason != "" {
			fmt.Printf("build %s is not deployed: %s\n", id, reason)
			return nil
		}
		return &rolloutError{state: "not_promoted", msg: fmt.Sprintf("build %s succeeded but no environment runs it: a newer build or a rollback was deployed instead (kuso build list %s %s)", id, project, service)}
	}
	fmt.Printf("waiting for %s/%s (%s) to serve build %s\n", project, displayService(service), strings.Join(groups, ", "), id)
	if err := waitRollout(project, []string{service}, groups, until.Sub(pollNow())); err != nil {
		return err
	}
	fmt.Println(rolloutDone(project, fmt.Sprintf("build %s is serving on %s", id, strings.Join(groups, ", "))))
	if noVerify {
		return nil
	}
	return waitVerdicts(project, until)
}

// servedWhat names the env the last wait of service saw, so a copy reads
// as an environment of its service: project/web (staging).
func servedWhat(project, service, group string) string {
	if len(lastRollout) == 1 {
		return fmt.Sprintf("%s/%s (%s)", project, lastRollout[0].base, lastRollout[0].Environment)
	}
	return fmt.Sprintf("%s/%s (%s)", project, displayService(service), group)
}

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// addRolloutWait gives a command that changes a service's pods --wait.
// args[0] and args[1] are the project and service; envFlag is the
// command's env flag, "" when it changes every environment. Without an env
// it waits for production.
const rolloutWaitUsage = "block until the change is serving and has passed its deploy check; non-zero exit if its pods fail or it regressed"

func addRolloutWait(c *cobra.Command, envFlag string) {
	var wait bool
	var timeout time.Duration
	c.Flags().BoolVar(&wait, "wait", false, rolloutWaitUsage)
	c.Flags().DurationVar(&timeout, "wait-timeout", 10*time.Minute, "with --wait, how long to wait")
	c.Flags().BoolVar(&noVerify, "no-verify", false, "with --wait, return once it serves, without waiting for the deploy check's verdict")
	run := c.RunE
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if err := run(cmd, args); err != nil || !wait {
			return err
		}
		if f := cmd.Flags().Lookup("dry-run"); f != nil && f.Value.String() == "true" {
			return nil
		}
		group := defaultEnv("")
		if envFlag != "" {
			group = defaultEnv(cmd.Flags().Lookup(envFlag).Value.String())
		}
		return progressToStderr(cmd, func() error {
			if err := waitRollout(args[0], []string{args[1]}, []string{group}, timeout); err != nil {
				return err
			}
			fmt.Println(rolloutDone(args[0], servedWhat(args[0], args[1], group)+" is serving the change"))
			if noVerify {
				return nil
			}
			return waitVerdicts(args[0], time.Time{})
		})
	}
}

// progressToStderr runs a wait that follows a command's own JSON answer
// with its text on stderr, so stdout stays one JSON document. runAsJSON
// already folds the text of the commands it wraps into their answer.
func progressToStderr(cmd *cobra.Command, wait func() error) error {
	f := cmd.Flags().Lookup("output")
	if f == nil || f.Value.String() != "json" || cmd.Annotations[genericWrapped] != "" {
		return wait()
	}
	stdout := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = stdout }()
	return wait()
}

func init() {
	var env string
	var timeout time.Duration
	rolloutCmd := &cobra.Command{
		Use:   "rollout [project] [service]",
		Short: "Wait for a deploy to be serving (same as rollout wait)",
	}
	waitCmd := &cobra.Command{
		Use:   "wait <project> [service]",
		Short: "Block until the last change is serving, or say why it isn't",
		Long: `Block until every pod of the service's environment runs its last change
(build, config, variables, restart, rollback) and is ready. Exits non-zero
with the reason when the new pods crash, fail their health check, can't
pull their image or can't be scheduled, and on timeout. Without a service
it waits for every service in the environment.

Use it after any command that changes pods; 'build trigger --follow',
'build wait' and the --wait flag on env set, service set, restart,
rollback, undo and apply already include it. A sleeping service exits 0
but says "not verified: asleep" (nothing has run the change yet); a stopped
one fails.

Once it serves, it waits for the deploy check (2 minutes unless the
service sets another window): healthy, not verified (too little traffic
to tell), or regressed, which exits non-zero with the evidence and the
command that goes back. A service whose traffic before the deploy is too
little to judge returns once it serves ("live; not enough traffic to
verify errors"). --no-verify returns as soon as it serves.`,
		Example: `  kuso rollout wait shop web
  kuso rollout wait shop web --env staging --timeout 5m
  kuso rollout wait shop`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			group := env
			if group == "" {
				group = "production"
			}
			var services []string
			if len(args) == 2 {
				services = []string{args[1]}
			}
			err := waitRollout(args[0], services, []string{group}, timeout)
			jsonResult = lastRollout
			if err != nil {
				return err
			}
			what := args[0] + " (" + group + ")"
			if len(args) == 2 {
				what = servedWhat(args[0], args[1], group)
			}
			fmt.Println(rolloutDone(args[0], what+" is serving"))
			if noVerify {
				return nil
			}
			err = waitVerdicts(args[0], time.Time{})
			jsonResult = lastRollout
			return err
		},
	}
	// Bare 'kuso rollout <p> <s> --env staging' is rollout wait.
	for _, c := range []*cobra.Command{waitCmd, rolloutCmd} {
		c.Flags().StringVar(&env, "env", "", "environment to wait for (default production)")
		c.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait")
		c.Flags().BoolVar(&noVerify, "no-verify", false, "return once it serves, without waiting for the deploy check's verdict")
	}
	rolloutCmd.Args = cobra.MaximumNArgs(2)
	rolloutCmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return waitCmd.RunE(cmd, args)
	}
	rolloutCmd.AddCommand(waitCmd)
	rootCmd.AddCommand(rolloutCmd)
}
