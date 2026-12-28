// MCP `wait` tool: block until a deploy serves, a build or a run ends, or
// the time is up. Without it an agent polls status in a loop and can't
// tell "deployed" from "deployed and crashing".

package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type waitArgs struct {
	Project        string `json:"project"`
	Service        string `json:"service,omitempty" jsonschema:"service short name; not needed with run"`
	Env            string `json:"env,omitempty" jsonschema:"environment; empty = production (with build/commit: every env it deploys to)"`
	Build          string `json:"build,omitempty" jsonschema:"wait for this build first, then for its pods"`
	Commit         string `json:"commit,omitempty" jsonschema:"git sha (7+ hex) just pushed: wait for its build, then as build"`
	Run            string `json:"run,omitempty" jsonschema:"wait for this one-shot run instead"`
	Domain         string `json:"domain,omitempty" jsonschema:"a hostname of service: wait for its certificate"`
	Addon          string `json:"addon,omitempty" jsonschema:"wait until this addon is up"`
	Job            string `json:"job,omitempty" jsonschema:"with addon: a manage_backup job; with cron: its run"`
	Cron           string `json:"cron,omitempty" jsonschema:"cron name (service: its service)"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" jsonschema:"default 45, max 50"`
	SkipCheck      bool   `json:"skipCheck,omitempty" jsonschema:"skip the deploy check"`
}

const (
	waitDefault = 45 * time.Second
	waitMax     = 50 * time.Second
)

// Swapped by tests.
var (
	waitPoll = 3 * time.Second
	waitHold = func(d time.Duration) time.Duration { return d }
)

func registerWait(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Wait for deploy, build or run", effect: reads}, &mcp.Tool{
		Name:        "wait",
		Description: "Block until the last change serves and passed its ~2 min deploy check (build: built, serving, checked; run or job: ended; domain: has a certificate; addon: up). Read-only. Answers HEALTHY, SERVING NOT VERIFIED, REGRESSED (evidence, way back), FAILED (why) or STILL WAITING: call again. Use after any change.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args waitArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" && args.Run == "" && args.Addon == "" && args.Cron == "" || args.Domain != "" && args.Service == "" || args.Job != "" && (args.Addon == "") == (args.Cron == "") || args.Cron != "" && args.Job == "" {
			return nil, struct{}{}, errors.New("project and service (or run, addon, or cron and job) are required; domain needs service, job needs addon or cron")
		}
		if args.Commit != "" {
			if args.Build != "" || args.Service == "" {
				return nil, struct{}{}, errors.New("commit needs service, and goes without build")
			}
			sha := strings.ToLower(strings.TrimSpace(args.Commit))
			if len(sha) < 7 || strings.Trim(sha, "0123456789abcdef") != "" {
				return nil, struct{}{}, fmt.Errorf("commit wants a git sha of at least 7 hex characters, got %q", args.Commit)
			}
			args.Commit = sha
		}
		d := waitDefault
		if args.TimeoutSeconds > 0 {
			d = min(time.Duration(args.TimeoutSeconds)*time.Second, waitMax)
		}
		w := &waiter{client: client, args: args, deadline: time.Now().Add(d), failingSince: map[string]time.Time{}, servingSince: map[string]string{}}
		text, err := w.run(ctx)
		if err != nil {
			return nil, struct{}{}, err
		}
		if len(w.followed) > 0 {
			text += "\nbuild " + strings.Join(w.followed, "\nbuild ")
		}
		r := textResult(text)
		for _, bad := range []string{"FAILED", "REGRESSED"} {
			if strings.HasPrefix(text, bad) {
				r.IsError, r.StructuredContent = true, map[string]any{"verdict": bad}
			}
		}
		return r, struct{}{}, nil
	})
}

type waiter struct {
	client       *kusoclient.Client
	args         waitArgs
	deadline     time.Time
	last         string
	failingSince map[string]time.Time
	// asleep lists the envs of the last rollout read that are asleep.
	asleep []string
	// servingSince is each env's rolloutCompletedAt from the last read.
	servingSince map[string]string
	// buildOf is the service whose builds hold args.Build, once found.
	buildOf string
	// followed notes each superseded build the wait moved past.
	followed []string
}

func (w *waiter) run(ctx context.Context) (string, error) {
	switch {
	case w.args.Run != "":
		return w.poll(ctx, w.runStep)
	case w.args.Domain != "":
		return w.poll(ctx, w.domainStep)
	case w.args.Cron != "":
		return w.poll(ctx, w.cronStep)
	case w.args.Job != "":
		return w.poll(ctx, w.jobStep)
	case w.args.Addon != "":
		ok := 0
		return w.poll(ctx, func(ctx context.Context) (string, bool, error) {
			text, up, err := w.addonStep(ctx)
			if err != nil || text != "" {
				return text, true, err
			}
			if !up {
				ok = 0
				return "", false, nil
			}
			// One good read can predate the change; two in a row don't.
			if ok++; ok < 2 {
				return "", false, nil
			}
			return "SERVING: addon " + w.args.Addon + " is up", true, nil
		})
	}
	var envs []string
	if w.args.Env != "" || w.args.Build == "" && w.args.Commit == "" {
		envs = []string{fallback(strings.TrimSpace(w.args.Env), "production")}
	}
	if w.args.Commit != "" {
		if text, err := w.poll(ctx, w.commitStep); err != nil || text != "" {
			return text, err
		}
	}
	if w.args.Build != "" {
		text, err := w.poll(ctx, func(ctx context.Context) (string, bool, error) {
			text, done, live, err := w.buildStep(ctx)
			if len(envs) == 0 {
				envs = live
			} else if done && text == "" && !slices.Contains(live, envs[0]) {
				text = fmt.Sprintf("FAILED: build %s was not deployed to %s", w.args.Build, envs[0])
			}
			return text, done, err
		})
		if err != nil || text != "" {
			return text, err
		}
	}
	ok := 0
	text, err := w.poll(ctx, func(ctx context.Context) (string, bool, error) {
		text, settled, err := w.rolloutStep(ctx, envs)
		if err != nil || text != "" {
			return text, true, err
		}
		if !settled {
			ok = 0
			return "", false, nil
		}
		// One good read can predate the change; two in a row don't.
		if ok++; ok < 2 {
			return "", false, nil
		}
		if len(w.asleep) > 0 {
			return fmt.Sprintf("ASLEEP (unverified): %s/%s (%s) is asleep, so nothing has run the change yet. To verify it, manage_service action=wake env=%s, then wait again.",
				w.args.Project, w.args.Service, strings.Join(w.asleep, ", "), w.asleep[0]), true, nil
		}
		return "", true, nil
	})
	if err != nil || text != "" || w.args.Service == "" {
		return text, err
	}
	serving := fmt.Sprintf("SERVING: %s/%s (%s)", w.args.Project, w.args.Service, strings.Join(envs, ", "))
	if w.args.SkipCheck {
		return serving, nil
	}
	text, err = w.poll(ctx, func(ctx context.Context) (string, bool, error) { return w.verdictStep(ctx, envs) })
	if err != nil {
		return "", err
	}
	if text == "" {
		return serving, nil
	}
	if strings.HasPrefix(text, "STILL WAITING") {
		return serving + "; " + strings.TrimPrefix(text, "STILL WAITING: "), nil
	}
	return text, nil
}

// poll runs step until it is done or the time is up. A done step with no
// text means "go on to the next one".
func (w *waiter) poll(ctx context.Context, step func(context.Context) (text string, done bool, err error)) (string, error) {
	for {
		text, done, err := step(ctx)
		switch {
		case kusoclient.Busy(err):
			w.last = "the server is busy"
		case err != nil:
			return "", err
		case done:
			return text, nil
		}
		if !time.Now().Add(waitPoll).Before(w.deadline) {
			return "STILL WAITING: " + w.last + "; call wait again with the same arguments", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(waitPoll):
		}
	}
}

func (w *waiter) buildStep(ctx context.Context) (text string, done bool, live []string, err error) {
	b, err := w.findBuild(ctx)
	if err != nil {
		return "", false, nil, err
	}
	w.last = "build " + b.ID + " is " + b.Status + strings.ReplaceAll(promotionNotes(b), "\n  ", "; ")
	if newer := supersededBy(b); newer != "" && newer != b.ID && len(w.followed) < maxSupersedeFollows {
		w.followed = append(w.followed, b.ID+" was superseded by "+newer+", a newer build of the same branch that includes its changes; followed "+newer)
		w.args.Build = newer
		return "", false, nil, nil
	}
	switch b.Status {
	case "succeeded":
		if len(b.LiveEnvs) > 0 {
			return "", true, b.LiveEnvs, nil
		}
		if b.NotPromotedReason != "" {
			return "BUILT, not deployed: " + b.NotPromotedReason, true, nil, nil
		}
		return "", false, nil, nil
	case "failed", "error", "cancelled", "superseded", "timeout", "release-failed":
		text := "FAILED: build " + b.ID + " " + b.Status + "; diagnose explains it"
		if b.ErrorMessage != "" {
			text += "\n" + wrapUntrusted(clip(b.ErrorMessage, 4000))
		}
		return text, true, nil, nil
	}
	return "", false, nil, nil
}

// maxSupersedeFollows bounds how many superseding builds one wait follows,
// as `kuso build wait` does.
const maxSupersedeFollows = 5

var supersededByRe = regexp.MustCompile(`superseded by (\S+)`)

// supersededBy is the build that replaced b, when b was cancelled because
// a newer build of its branch took over. The builds list carries that only
// in the build's message ("superseded by <build>").
func supersededBy(b buildSummary) string {
	if b.Status != "cancelled" && b.Status != "superseded" {
		return ""
	}
	if m := supersededByRe.FindStringSubmatch(b.ErrorMessage); m != nil {
		return m[1]
	}
	return ""
}

// commitAppear is how long a commit's build may take to show up, counted
// from the first wait for it, as `kuso build wait --appear-timeout`.
var commitAppear = 3 * time.Minute

// commitAsked is when this process was first asked about each commit, so
// the appear time spans the agent's repeated calls.
var commitAsked = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

func firstAsked(key string, now time.Time) time.Time {
	commitAsked.Lock()
	defer commitAsked.Unlock()
	for k, t := range commitAsked.at {
		if now.Sub(t) > time.Hour {
			delete(commitAsked.at, k)
		}
	}
	if t, ok := commitAsked.at[key]; ok {
		return t
	}
	commitAsked.at[key] = now
	return now
}

// commitStep finds the build of args.Commit (see commitBuild) and goes on
// as a wait for that build, as `kuso build wait --commit` does.
func (w *waiter) commitStep(ctx context.Context) (string, bool, error) {
	var list []buildSummary
	if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "services", w.args.Service, "builds"), &list); err != nil {
		return "", false, fmt.Errorf("list builds: %w", err)
	}
	if b, ok := commitBuild(list, w.args.Commit, fallback(strings.TrimSpace(w.args.Env), "production")); ok {
		w.args.Build = b.ID
		return "", true, nil
	}
	short := w.args.Commit[:min(len(w.args.Commit), 12)]
	since := firstAsked(w.args.Project+"/"+w.args.Service+"@"+w.args.Commit, time.Now())
	if waited := time.Since(since); waited >= commitAppear {
		return fmt.Sprintf("FAILED: no build of %s for %s/%s after %s; is the branch tracked and did the push touch this service's path? list_builds shows what was built.",
			short, w.args.Project, w.args.Service, waited.Round(time.Second)), true, nil
	}
	w.last = "no build of " + short + " yet"
	return "", false, nil
}

// commitBuild picks the build of sha to follow. A commit can have one build
// per env it was built for (a staging build of it besides production's), so
// the one live in env wins, then one still on its way, then the newest.
func commitBuild(list []buildSummary, sha, env string) (buildSummary, bool) {
	var match []buildSummary
	for _, b := range list {
		if strings.HasPrefix(strings.ToLower(b.CommitSha), sha) {
			match = append(match, b)
		}
	}
	if len(match) == 0 {
		return buildSummary{}, false
	}
	if i := slices.IndexFunc(match, func(b buildSummary) bool { return slices.Contains(b.LiveEnvs, env) }); i >= 0 {
		return match[i], true
	}
	if i := slices.IndexFunc(match, func(b buildSummary) bool { return len(b.LiveEnvs) == 0 && b.NotPromotedReason == "" }); i >= 0 {
		return match[i], true
	}
	return match[0], true
}

// findBuild looks for the build among the service's, then among its env
// copies': a build of web in staging belongs to web-staging.
func (w *waiter) findBuild(ctx context.Context) (buildSummary, error) {
	services := []string{w.args.Service}
	if w.buildOf != "" {
		services = []string{w.buildOf}
	}
	for i := 0; i < len(services); i++ {
		var list []buildSummary
		if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "services", services[i], "builds"), &list); err != nil {
			return buildSummary{}, fmt.Errorf("list builds: %w", err)
		}
		if j := slices.IndexFunc(list, func(b buildSummary) bool { return b.ID == w.args.Build }); j >= 0 {
			w.buildOf = services[i]
			return list[j], nil
		}
		if i == 0 && w.buildOf == "" {
			copies, err := envCopies(ctx, w.client, w.args.Project, w.args.Service)
			if err != nil {
				return buildSummary{}, err
			}
			if c, ok := copies[w.args.Env]; ok {
				services = append(services, c)
			} else if w.args.Env == "" {
				for _, g := range slices.Sorted(maps.Keys(copies)) {
					services = append(services, copies[g])
				}
			}
		}
	}
	return buildSummary{}, fmt.Errorf("build %s is not a build of %s/%s", w.args.Build, w.args.Project, w.args.Service)
}

// rolloutStep reads the envs once. text is the failure that ends the wait.
// Mirrors rolloutVerdict in cli/cmd/kusoCli/rollout.go.
func (w *waiter) rolloutStep(ctx context.Context, want []string) (text string, settled bool, err error) {
	var envs []struct {
		Metadata struct {
			Name        string            `json:"name"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Service string `json:"service"`
			Kind    string `json:"kind"`
		} `json:"spec"`
		Status map[string]any `json:"status"`
	}
	if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "envs"), &envs); err != nil {
		return "", false, fmt.Errorf("list environments: %w", err)
	}
	matched, waiting := 0, false
	w.asleep = nil
	for _, e := range envs {
		env := fallback(e.Metadata.Labels["kuso.sislelabs.com/env"], envShortName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind))
		svc := shortServiceName(e.Spec.Service, w.args.Project)
		mine := shortServiceName(w.args.Service, w.args.Project)
		// The copy an environment made of a service keeps its name when the
		// service is renamed.
		src := shortServiceName(e.Metadata.Annotations["kuso.sislelabs.com/env-group-source-service"], w.args.Project)
		if !slices.Contains(want, env) || svc != mine && src != mine && (src != "" || svc != mine+"-"+env) {
			continue
		}
		matched++
		str := func(k string) string { s, _ := e.Status[k].(string); return s }
		state, pending, detail := str("state"), str("rolloutPending"), str("stateDetail")
		w.servingSince[env] = str("rolloutCompletedAt")
		applyErr := str("applyError")
		failing := applyErr != "" || slices.Contains([]string{"rollout_failing", "crashlooping", "stuck", "release_failed", "build_failed", "no_image"}, state) ||
			state == "stopped" && !strings.Contains(detail, "kuso starts it again") && detail != "scaled to 0 replicas"
		if state == "release_failed" && detail == "last green build still serving" && applyErr == "" {
			// Only the newest build was held back; the build before runs,
			// with every change made since.
			failing, state = false, "running"
		}
		switch {
		case pending == "applying":
			waiting = true
			delete(w.failingSince, env)
			w.last = env + ": applying the change"
		case failing:
			waiting = true
			if w.failingSince[env].IsZero() {
				w.failingSince[env] = time.Now()
			}
			w.last = env + " is " + state + ": " + clip(fallback(applyErr, detail), 300)
			rollout, _ := e.Status["rollout"].(map[string]any)
			hold := 15 * time.Second
			switch {
			case slices.Contains([]string{"stopped", "no_image", "build_failed", "release_failed"}, state):
				hold = 0
			case rollout["kind"] == "healthcheck":
				// A slow starter fails its first checks; a call that ends
				// before this says STILL WAITING with the state.
				hold = 35 * time.Second
			}
			if time.Since(w.failingSince[env]) >= waitHold(hold) {
				return fmt.Sprintf("FAILED: %s/%s (%s) does not serve the new version. %s: %s\ndiagnose shows why; undo takes back a config or variable change, rollback an earlier build.",
					w.args.Project, mine, env, state, clip(fallback(applyErr, detail), 600)), false, nil
			}
		case state == "sleeping":
			w.asleep = append(w.asleep, env)
		case state == "running" && pending == "":
			delete(w.failingSince, env)
		default:
			waiting = true
			delete(w.failingSince, env)
			w.last = env + " is " + fallback(state, "unknown")
			if pending != "" {
				w.last += ", new pods starting"
			}
		}
	}
	if matched == 0 {
		return "", false, fmt.Errorf("%s/%s has no environment %s", w.args.Project, w.args.Service, strings.Join(want, ", "))
	}
	return "", !waiting, nil
}

func (w *waiter) runStep(ctx context.Context) (string, bool, error) {
	var raw kusoRunCR
	if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "runs", w.args.Run), &raw); err != nil {
		return "", false, fmt.Errorf("get run: %w", err)
	}
	out := raw.result()
	w.last = "run " + out.Name + " is " + out.Phase
	if out.Message != "" && out.Phase == "pending" {
		// Why its command hasn't started: an addon it waits for, a Secret
		// it can't mount, no node to run on.
		w.last += ", not started:\n" + wrapUntrusted(clip(out.Message, 1000)) + "\n"
	}
	switch out.Phase {
	case "succeeded", "failed", "cancelled":
		text := strings.ToUpper(out.Phase) + ": run " + out.Name
		if code := raw.Metadata.Annotations["kuso.sislelabs.com/run-exit-code"]; code != "" {
			text += ", exit code " + code
		}
		text += "; its output: logs env=run:" + out.Name
		if out.Message != "" {
			text += "\n" + wrapUntrusted(clip(out.Message, 4000))
		}
		return text, true, nil
	}
	return "", false, nil
}

// domainStep reads the host's DNS and certificate once.
func (w *waiter) domainStep(ctx context.Context) (string, bool, error) {
	var out struct {
		Domains []struct {
			Host string `json:"host"`
			DNS  struct {
				Status string `json:"status"`
			} `json:"dns"`
			TLS struct {
				Status  string `json:"status"`
				Cause   string `json:"cause"`
				Message string `json:"message"`
			} `json:"tls"`
		} `json:"domains"`
	}
	env := fallback(strings.TrimSpace(w.args.Env), "production")
	path := apiPath("api", "projects", w.args.Project, "services", w.args.Service, "envs", env, "domains", "status") + "?fresh=1"
	if err := w.client.GetJSON(ctx, path, &out); err != nil {
		return "", false, fmt.Errorf("domain status: %w", err)
	}
	host := strings.ToLower(strings.TrimSpace(w.args.Domain))
	for _, d := range out.Domains {
		if d.Host != host {
			continue
		}
		w.last = host + ": dns=" + d.DNS.Status + " tls=" + d.TLS.Status
		switch {
		case d.TLS.Status == "ready" || d.TLS.Status == "external":
			return "SERVING: " + host + " has a valid certificate", true, nil
		case d.TLS.Cause == "caa" || d.TLS.Cause == "cert_manager_missing":
			return "FAILED: " + host + " can't get a certificate (" + d.TLS.Cause + "): " + clip(d.TLS.Message, 400), true, nil
		case d.DNS.Status == "mismatch" || d.DNS.Status == "unresolved":
			w.last += "; its DNS must point at the cluster (domain_status shows where)"
		}
		return "", false, nil
	}
	w.last = host + " is not served by " + w.args.Service + " [" + env + "] yet"
	return "", false, nil
}

// jobStep reads a backup or restore job of the addon once.
func (w *waiter) jobStep(ctx context.Context) (string, bool, error) {
	var run jobRun
	if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "addons", w.args.Addon, "backups", "jobs", w.args.Job), &run); err != nil {
		return "", false, fmt.Errorf("backup job: %w", err)
	}
	w.last = "job " + w.args.Job + " is " + fallback(run.Phase, "unknown")
	switch run.Phase {
	case "Succeeded":
		return "SUCCEEDED: job " + w.args.Job, true, nil
	case "Failed":
		text := "FAILED: job " + w.args.Job + " failed"
		if run.Message != "" {
			text += "; reason (from the job's log):\n" + wrapUntrusted(clip(run.Message, 4000))
		}
		return text, true, nil
	}
	return "", false, nil
}

// cronStep reads the cron's runs once, as `kuso cron run --wait` does.
func (w *waiter) cronStep(ctx context.Context) (string, bool, error) {
	var list struct {
		Runs []jobRun `json:"runs"`
	}
	if err := w.client.GetJSON(ctx, cronPath(w.args.Project, w.args.Service, w.args.Cron, "runs"), &list); err != nil {
		return "", false, fmt.Errorf("cron runs: %w", err)
	}
	i := slices.IndexFunc(list.Runs, func(r jobRun) bool { return r.Name == w.args.Job })
	if i < 0 {
		return "", false, fmt.Errorf("run %s of cron %s is gone (deleted, or pushed out by newer runs)", w.args.Job, w.args.Cron)
	}
	r := list.Runs[i]
	w.last = "run " + r.Name + " is " + fallback(r.Phase, "unknown")
	if r.Phase == "Running" || r.Phase == "" {
		if r.Message != "" {
			w.last += ":\n" + wrapUntrusted(clip(r.Message, 1000)) + "\n"
		}
		return "", false, nil
	}
	text := strings.ToUpper(r.Phase) + ": run " + r.Name + " of cron " + w.args.Cron
	if r.ExitCode != nil {
		text += fmt.Sprintf(", exit code %d", *r.ExitCode)
	}
	text += "; its output: list_crons name=" + w.args.Cron + " run=" + r.Name
	if r.Phase != "Succeeded" && r.Message != "" {
		text += "\n" + wrapUntrusted(clip(r.Message, 4000))
	}
	return text, true, nil
}

// addonStep reads the addon's state once; text ends the wait.
func (w *waiter) addonStep(ctx context.Context) (text string, up bool, err error) {
	var addons []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status map[string]any `json:"status"`
	}
	if err := w.client.GetJSON(ctx, apiPath("api", "projects", w.args.Project, "addons"), &addons); err != nil {
		return "", false, fmt.Errorf("list addons: %w", err)
	}
	short := strings.TrimPrefix(w.args.Addon, w.args.Project+"-")
	for _, a := range addons {
		if strings.TrimPrefix(a.Metadata.Name, w.args.Project+"-") != short {
			continue
		}
		state, _ := a.Status["state"].(string)
		detail, _ := a.Status["stateDetail"].(string)
		w.last = "addon " + short + " is " + fallback(state, "unknown")
		switch state {
		case "live", "external":
			return "", true, nil
		case "stuck", "failing":
			return "FAILED: addon " + short + " is " + state + ": " + clip(detail, 600) + "\ndiagnose addon=" + short + " shows why.", false, nil
		}
		return "", false, nil
	}
	return "", false, fmt.Errorf("%s has no addon %s", w.args.Project, short)
}
