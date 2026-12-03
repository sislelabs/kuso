// MCP `diagnose` tool: one read of everything kuso knows about why a
// service isn't up — the failed build and its fix, the last container
// death, and the recent kube events.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type diagnoseArgs struct {
	Project string `json:"project"`
	Service string `json:"service,omitempty" jsonschema:"service short name"`
	Addon   string `json:"addon,omitempty" jsonschema:"an addon instead of a service"`
	Env     string `json:"env,omitempty" jsonschema:"environment; empty = production"`
	Build   string `json:"build,omitempty" jsonschema:"explain this build; default: the newest one that failed"`
}

type remediation struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

func (r *remediation) text() string {
	if r == nil {
		return ""
	}
	var parts []string
	for _, s := range []string{r.Title, r.Detail, r.Fix} {
		if s != "" {
			parts = append(parts, clip(s, 2000))
		}
	}
	return strings.Join(parts, "\n")
}

func registerDiagnose(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Diagnose service", effect: reads}, &mcp.Tool{
		Name:        "diagnose",
		Description: "Why a service isn't up or regressed, in one call: the failed build's cause and fix, the last container death, recent events, what changed since the last good build, and one next action. With addon: its state, pods, events, last log lines. Read-only. Use when status, build_status or wait isn't healthy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args diagnoseArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || (args.Service == "") == (args.Addon == "") {
			return nil, struct{}{}, errors.New("project and one of service or addon are required")
		}
		if args.Addon != "" {
			return textResult(diagnoseAddon(ctx, client, args.Project, args.Addon)), struct{}{}, nil
		}
		sections := []string{
			diagnoseBuild(ctx, client, args),
			diagnoseCrash(ctx, client, args),
			diagnoseEvents(ctx, client, args),
		}
		if brief := diagnoseBrief(ctx, client, args); brief != "" {
			sections = append(sections, brief)
		}
		return textResult(strings.Join(sections, "\n")), struct{}{}, nil
	})
}

func diagnoseBuild(ctx context.Context, client *kusoclient.Client, args diagnoseArgs) string {
	var builds []struct {
		buildSummary
		FailureClass *struct {
			Kind        string       `json:"kind"`
			Summary     string       `json:"summary"`
			LineHint    string       `json:"lineHint"`
			Remediation *remediation `json:"remediation"`
		} `json:"failureClass"`
	}
	path := apiPath("api", "projects", args.Project, "services", args.Service, "builds")
	if err := client.GetJSON(ctx, path, &builds); err != nil {
		return "build: " + err.Error()
	}
	for _, b := range builds {
		failed := b.Status == "failed" || b.Status == "release-failed" || b.Status == "error" || b.Status == "timeout"
		if args.Build != "" && b.ID != args.Build || args.Build == "" && !failed {
			continue
		}
		out := fmt.Sprintf("build %s: status=%s branch=%s commit=%s", b.ID, b.Status, b.Branch, b.CommitSha)
		if b.ID != builds[0].ID {
			out += fmt.Sprintf("\n  (the newest build is %s: status=%s)", builds[0].ID, builds[0].Status)
		}
		out += promotionNotes(b.buildSummary)
		var raw []string
		if fc := b.FailureClass; fc != nil {
			if fc.Kind != "" {
				out += "\n  failure class: " + fc.Kind
			}
			for _, s := range []string{fc.Summary, fc.LineHint, fc.Remediation.text()} {
				if s != "" {
					raw = append(raw, clip(s, 3000))
				}
			}
		}
		if b.ErrorMessage != "" {
			raw = append(raw, clip(b.ErrorMessage, 4000))
		}
		if len(raw) > 0 {
			// Cause and fix are derived from the build's own output.
			out += "\n" + wrapUntrusted(strings.Join(raw, "\n"))
		}
		return out
	}
	if args.Build != "" {
		return "build: " + args.Build + " is not a build of this service"
	}
	if len(builds) == 0 {
		return "build: no builds yet"
	}
	return fmt.Sprintf("build: none failed; the newest is %s, status=%s%s", builds[0].ID, builds[0].Status, promotionNotes(builds[0].buildSummary))
}

func envQuery(path, env string) string {
	if env = strings.TrimSpace(env); env == "" {
		return path
	}
	return path + "?" + url.Values{"env": {env}}.Encode()
}

func diagnoseCrash(ctx context.Context, client *kusoclient.Client, args diagnoseArgs) string {
	var out struct {
		Crash *struct {
			Pod            string   `json:"pod"`
			Restarts       int32    `json:"restarts"`
			Reason         string   `json:"reason"`
			ExitCode       int32    `json:"exitCode"`
			FinishedAt     string   `json:"finishedAt"`
			Log            []string `json:"log"`
			Classification *struct {
				Summary     string       `json:"summary"`
				Remediation *remediation `json:"remediation"`
			} `json:"classification"`
		} `json:"crash"`
		Waiting *struct {
			Pod       string `json:"pod"`
			Container string `json:"container"`
			Reason    string `json:"reason"`
			Message   string `json:"message"`
		} `json:"waiting"`
	}
	path := envQuery(apiPath("api", "projects", args.Project, "services", args.Service, "crash"), args.Env)
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return "crash: " + err.Error()
	}
	stuck := ""
	if w := out.Waiting; w != nil {
		stuck = fmt.Sprintf("cannot start: pod %s container %s is %s\n", w.Pod, w.Container, w.Reason) + wrapUntrusted(clip(w.Message, 2000)) + "\n"
	}
	c := out.Crash
	if c == nil {
		if stuck != "" {
			return "crash: " + stuck
		}
		return "crash: no container has died"
	}
	var lines []string
	for _, ln := range c.Log {
		lines = append(lines, clip(ln, 1000))
	}
	body, _ := tailLines(lines, 6000)
	if cl := c.Classification; cl != nil {
		body += clip(cl.Summary, 1000) + "\n" + cl.Remediation.text()
	}
	return "crash: " + stuck + fmt.Sprintf("pod %s exited with code %d (%s) at %s, %d restart(s)\n", c.Pod, c.ExitCode, c.Reason, c.FinishedAt, c.Restarts) + wrapUntrusted(body)
}

func diagnoseEvents(ctx context.Context, client *kusoclient.Client, args diagnoseArgs) string {
	return eventsSection(ctx, client, envQuery(apiPath("api", "projects", args.Project, "services", args.Service, "events"), args.Env))
}

func eventsSection(ctx context.Context, client *kusoclient.Client, path string) string {
	var out struct {
		Events []struct {
			Type     string `json:"type"`
			Reason   string `json:"reason"`
			Message  string `json:"message"`
			Summary  string `json:"summary"`
			Object   string `json:"object"`
			Count    int32  `json:"count"`
			LastSeen string `json:"lastSeen"`
		} `json:"events"`
	}
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return "events: " + err.Error()
	}
	if len(out.Events) == 0 {
		return "events: none recently"
	}
	var lines []string
	for _, e := range out.Events {
		lines = append(lines, fmt.Sprintf("  %s %s %s %s x%d: %s", e.LastSeen, e.Type, e.Reason, e.Object, e.Count, clip(fallback(e.Summary, e.Message), 400)))
	}
	body, shown := headLines(lines, 6000)
	note := ""
	if shown < len(lines) {
		note = fmt.Sprintf("[truncated: %d of %d events shown]\n", shown, len(lines))
	}
	// Kubelet messages quote image names, commands and probe answers.
	return "events:\n" + wrapUntrusted(body) + note
}

// diagnoseAddon is what the CLI's project addon pods, events and logs show,
// in one read.
func diagnoseAddon(ctx context.Context, client *kusoclient.Client, project, addon string) string {
	short := strings.TrimPrefix(addon, project+"-")
	state := "addon " + short + ": not found in " + project
	for _, ln := range addonStates(ctx, client, project) {
		if strings.HasPrefix(ln, "  addon "+short+" ") || strings.HasPrefix(ln, "  addons:") {
			state = strings.TrimSpace(ln)
		}
	}
	base := []string{"api", "projects", project, "addons", short}
	return strings.Join([]string{
		state,
		addonPodsSection(ctx, client, apiPath(append(base, "pods")...)),
		eventsSection(ctx, client, apiPath(append(base, "events")...)),
		addonLogsSection(ctx, client, apiPath(append(base, "logs")...)+"?tail=40"),
	}, "\n")
}

func addonPodsSection(ctx context.Context, client *kusoclient.Client, path string) string {
	var out struct {
		Pods []struct {
			Name      string `json:"name"`
			Ready     bool   `json:"ready"`
			Phase     string `json:"phase"`
			Component string `json:"component"`
			Restarts  int32  `json:"restarts"`
			Message   string `json:"message"`
			Summary   string `json:"summary"`
		} `json:"pods"`
		RunningVersion string `json:"runningVersion"`
	}
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return "pods: " + err.Error()
	}
	if len(out.Pods) == 0 {
		return "pods: none, so connections to the addon are refused"
	}
	lines := []string{"pods:"}
	if out.RunningVersion != "" {
		lines[0] = "pods (running version " + out.RunningVersion + "):"
	}
	for _, p := range out.Pods {
		ln := fmt.Sprintf("  %s %s ready=%v restarts=%d", p.Name, fallback(p.Component, "main"), p.Ready, p.Restarts)
		if p.Phase != "" {
			ln += " phase=" + p.Phase
		}
		if why := fallback(p.Summary, p.Message); why != "" {
			ln += "\n    " + clip(why, 600)
		}
		lines = append(lines, ln)
	}
	body, _ := headLines(lines, 4000)
	return strings.TrimRight(body, "\n")
}

func addonLogsSection(ctx context.Context, client *kusoclient.Client, path string) string {
	var out struct {
		Logs []struct {
			Pod       string   `json:"pod"`
			Container string   `json:"container"`
			Previous  bool     `json:"previous"`
			Lines     []string `json:"lines"`
			Error     string   `json:"error"`
		} `json:"logs"`
	}
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return "logs: " + err.Error()
	}
	if len(out.Logs) == 0 {
		return "logs: no pods, so no logs"
	}
	var b strings.Builder
	for _, l := range out.Logs {
		run := ""
		if l.Previous {
			run = " (before its last restart)"
		}
		fmt.Fprintf(&b, "==> %s %s%s\n", l.Pod, l.Container, run)
		if l.Error != "" {
			b.WriteString(clip(l.Error, 400) + "\n")
		}
		var lines []string
		for _, ln := range l.Lines {
			lines = append(lines, clip(ln, 500))
		}
		tail, _ := tailLines(lines, 3000)
		b.WriteString(tail)
	}
	// A datastore logs the statements that fail, with their values.
	return "logs:\n" + wrapUntrusted(cutBytes(b.String(), 9000))
}
