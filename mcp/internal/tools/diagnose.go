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
	Service string `json:"service" jsonschema:"service short name"`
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
		Description: "Why a service isn't up or regressed, in one call: the newest failed build (or the one named) with its cause and fix, the last container death, recent kube events, and what changed since the last good build (commits, files, variable names, image, addons) and one next action. Read-only. Use it when status, build_status or wait shows anything but healthy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args diagnoseArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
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
	}
	path := envQuery(apiPath("api", "projects", args.Project, "services", args.Service, "crash"), args.Env)
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return "crash: " + err.Error()
	}
	c := out.Crash
	if c == nil {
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
	return fmt.Sprintf("crash: pod %s exited with code %d (%s) at %s, %d restart(s)\n", c.Pod, c.ExitCode, c.Reason, c.FinishedAt, c.Restarts) + wrapUntrusted(body)
}

func diagnoseEvents(ctx context.Context, client *kusoclient.Client, args diagnoseArgs) string {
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
	path := envQuery(apiPath("api", "projects", args.Project, "services", args.Service, "events"), args.Env)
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
