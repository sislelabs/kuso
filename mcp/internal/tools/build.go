// MCP `build` + `build_status` tools.
//
//   build         trigger a build of a service from a branch or commit SHA (mutating)
//   build_status  the newest build's status for a service (read-only)
//
// build wraps POST /api/projects/{p}/services/{s}/builds; build_status
// wraps GET on the same path (there is no GET-single-build route) and
// surfaces the newest entry. Together with apply + status they let an
// agent ship a change and watch it land without kubectl.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type buildArgs struct {
	Project     string `json:"project"`
	Service     string `json:"service" jsonschema:"service short name"`
	Branch      string `json:"branch,omitempty" jsonschema:"branch to build; defaults to the service's default branch"`
	Ref         string `json:"ref,omitempty" jsonschema:"full 40-char commit SHA to build; overrides branch (for a branch head use branch)"`
	Env         string `json:"env,omitempty" jsonschema:"build for one environment (staging, preview-pr-N): uses its branch and build-time env vars; default production"`
	CompileOnly bool   `json:"compileOnly,omitempty" jsonschema:"run a real build on the shared builder but push and promote nothing"`
	Cancel      string `json:"cancel,omitempty" jsonschema:"stop a build instead: its id, or running"`
	Confirm     bool   `json:"confirm,omitempty" jsonschema:"must be true — a build without compileOnly PROMOTES a new image to the live environment (a production deploy)"`
}

type buildStatusArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Env     string `json:"env,omitempty" jsonschema:"only builds for this environment; default: all"`
	Branch  string `json:"branch,omitempty" jsonschema:"only builds of this branch"`
}

// buildRequest mirrors the server's builds.CreateBuildRequest.
type buildRequest struct {
	Branch string `json:"branch,omitempty"`
	Ref    string `json:"ref,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	Env    string `json:"env,omitempty"`
}

// buildSummary mirrors the handler's wire shape (newest-first in the list).
type buildSummary struct {
	ID            string `json:"id"`
	ServiceName   string `json:"serviceName"`
	Branch        string `json:"branch,omitempty"`
	CommitSha     string `json:"commitSha,omitempty"`
	CommitMessage string `json:"commitMessage,omitempty"`
	ImageTag      string `json:"imageTag,omitempty"`
	Status        string `json:"status"`
	StartedAt     string `json:"startedAt,omitempty"`
	FinishedAt    string `json:"finishedAt,omitempty"`
	ErrorMessage  string `json:"errorMessage,omitempty"`
	// The promotion fields below explain "built but not live": without
	// them a held or unpromoted build reads as deployed.
	FailureClass      *failureClass `json:"failureClass,omitempty"`
	PromoteHold       string        `json:"promoteHold,omitempty"`
	WaitingFor        string        `json:"waitingFor,omitempty"`
	NotPromotedReason string        `json:"notPromotedReason,omitempty"`
	QueuePosition     int           `json:"queuePosition,omitempty"`
	LiveEnvs          []string      `json:"liveEnvs,omitempty"`
	// ServingEnvs: envs whose ready pods run this build; nil when the
	// server doesn't report it.
	ServingEnvs []string `json:"servingEnvs"`
	// Existing is set on a trigger response that coalesced into a build
	// already in flight instead of starting a new one.
	Existing bool `json:"existing,omitempty"`
}

// buildTriggerText is the build tool's text result. A coalesced trigger
// must not read as a fresh start: the in-flight build may not be the
// deploy the caller asked for.
func buildTriggerText(out buildSummary) string {
	text := fmt.Sprintf("build %s triggered (status=%s)", out.ID, out.Status)
	if out.Existing {
		text = fmt.Sprintf("build already in progress (coalesced into %s, status=%s); no new build was started", out.ID, out.Status)
	}
	if out.Branch != "" {
		text += "\n  branch: " + out.Branch
	}
	return text
}

// failureClass mirrors the server's failures.Classification (subset).
type failureClass struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// fenced returns a copy safe for structuredContent: the commit message,
// the error scraped from build logs and the failure summary derived from
// them are attacker-controllable, so they go out inside the untrusted
// fence like the text output.
func (s buildSummary) fenced() buildSummary {
	s.CommitMessage = fenceUntrusted(s.CommitMessage)
	s.ErrorMessage = fenceUntrusted(s.ErrorMessage)
	if s.FailureClass != nil {
		fc := *s.FailureClass
		fc.Summary = fenceUntrusted(fc.Summary)
		s.FailureClass = &fc
	}
	return s
}

// promotionNotes renders the "why isn't this live" fields, one per line.
func promotionNotes(s buildSummary) string {
	var b strings.Builder
	if s.QueuePosition > 0 {
		fmt.Fprintf(&b, "\n  queue position: %d", s.QueuePosition)
	}
	if s.WaitingFor != "" {
		b.WriteString("\n  waiting for: " + s.WaitingFor)
	}
	if s.PromoteHold != "" {
		b.WriteString("\n  promotion held: " + s.PromoteHold)
	}
	if s.NotPromotedReason != "" {
		b.WriteString("\n  not promoted: " + s.NotPromotedReason)
	}
	if s.ServingEnvs == nil && len(s.LiveEnvs) > 0 {
		b.WriteString("\n  deployed to: " + strings.Join(s.LiveEnvs, ", "))
	}
	if len(s.ServingEnvs) > 0 {
		b.WriteString("\n  serving on: " + strings.Join(s.ServingEnvs, ", "))
	}
	for _, e := range s.LiveEnvs {
		if s.ServingEnvs != nil && !slices.Contains(s.ServingEnvs, e) {
			b.WriteString("\n  deployed to " + e + " but NOT SERVING there; call wait or diagnose")
		}
	}
	if s.FailureClass != nil && s.FailureClass.Kind != "" {
		b.WriteString("\n  failure class: " + s.FailureClass.Kind)
	}
	return b.String()
}

// envCopies are service's env-group copies (staging of web runs as its own
// service, web-staging), short name by environment; an env's builds are
// its copy's, as `kuso build list --env` reads them.
func envCopies(ctx context.Context, client *kusoclient.Client, project, service string) (map[string]string, error) {
	var items []struct {
		Metadata struct {
			Name        string            `json:"name"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := client.GetJSON(ctx, apiPath("api", "projects", project, "services"), &items); err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	base := shortServiceName(service, project)
	out := map[string]string{}
	for _, it := range items {
		group := it.Metadata.Labels["kuso.sislelabs.com/env"]
		if group == "" || group == "production" {
			continue
		}
		name := shortServiceName(it.Metadata.Name, project)
		src := shortServiceName(it.Metadata.Annotations["kuso.sislelabs.com/env-group-source-service"], project)
		if src == base || src == "" && name == base+"-"+group {
			out[group] = name
		}
	}
	return out, nil
}

// newestBuild finds the newest build matching args. An env goes through
// the server's env-aware latest-per-service view (it knows each env's
// branch); a branch filters the newest-first list.
func newestBuild(ctx context.Context, client *kusoclient.Client, args buildStatusArgs) (buildSummary, bool, error) {
	if args.Env != "" && args.Env != "production" {
		copies, err := envCopies(ctx, client, args.Project, args.Service)
		if err != nil {
			return buildSummary{}, false, err
		}
		if c, ok := copies[args.Env]; ok {
			args.Service, args.Env = c, ""
		}
	}
	if args.Env != "" {
		var latest map[string]buildSummary
		path := apiPath("api", "projects", args.Project, "builds", "latest") + "?" + url.Values{"env": {args.Env}}.Encode()
		if err := client.GetJSON(ctx, path, &latest); err != nil {
			return buildSummary{}, false, fmt.Errorf("latest builds: %w", err)
		}
		b, ok := latest[args.Service]
		if ok && args.Branch != "" && b.Branch != args.Branch {
			return buildSummary{}, false, nil
		}
		return b, ok, nil
	}
	var list []buildSummary
	path := apiPath("api", "projects", args.Project, "services", args.Service, "builds")
	if err := client.GetJSON(ctx, path, &list); err != nil {
		return buildSummary{}, false, fmt.Errorf("list builds: %w", err)
	}
	for _, b := range list {
		if args.Branch == "" || b.Branch == args.Branch {
			return b, true, nil
		}
	}
	return buildSummary{}, false, nil
}

func registerBuild(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Build and deploy", effect: overwrite, structured: true}, &mcp.Tool{
		Name:        "build",
		Description: "Trigger a build of a service from a branch head or a full commit SHA (ref). REQUIRES confirm=true — a build without compileOnly promotes a new image to the live environment (a production deploy). Returns the build id; pass it to wait, which says whether its pods serve. cancel=running stops the build in flight instead.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args buildArgs) (*mcp.CallToolResult, buildSummary, error) {
		if args.Project == "" || args.Service == "" {
			return nil, buildSummary{}, errors.New("project and service are required")
		}
		if args.Cancel != "" {
			return cancelBuild(ctx, client, args)
		}
		if !args.Confirm {
			return nil, buildSummary{}, errors.New("confirm=true is required — a build promotes a new image to the live environment (production deploy)")
		}
		body := buildRequest{Branch: args.Branch, Ref: strings.ToLower(strings.TrimSpace(args.Ref)), DryRun: args.CompileOnly, Env: args.Env}
		var out buildSummary
		path := apiPath("api", "projects", args.Project, "services", args.Service, "builds")
		if err := client.PostJSON(ctx, path, body, &out); err != nil {
			return nil, buildSummary{}, fmt.Errorf("trigger build: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: buildTriggerText(out)}},
		}, out.fenced(), nil
	})

	addTool(server, toolOpts{title: "Build status", effect: reads}, &mcp.Tool{
		Name:        "build_status",
		Description: "The newest build of a service, optionally of one env or branch: status, failure cause, and the environments whose pods run it. Read-only. succeeded means built, not serving: use wait for that.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args buildStatusArgs) (*mcp.CallToolResult, buildSummary, error) {
		if args.Project == "" || args.Service == "" {
			return nil, buildSummary{}, errors.New("project and service are required")
		}
		out, ok, err := newestBuild(ctx, client, args)
		if err != nil {
			return nil, buildSummary{}, err
		}
		if !ok {
			if args.Env != "" {
				if _, err := findServiceEnv(ctx, client, args.Project, args.Service, args.Env); err != nil {
					return nil, buildSummary{}, err
				}
			}
			what := args.Service
			if args.Env != "" {
				what += " in env " + args.Env
			}
			if args.Branch != "" {
				what += " on branch " + args.Branch
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "no builds yet for " + what}},
			}, buildSummary{}, nil
		}
		text := fmt.Sprintf("build %s: status=%s", out.ID, out.Status)
		if out.Branch != "" {
			text += "\n  branch: " + out.Branch
		}
		if out.CommitSha != "" {
			text += "\n  commit: " + out.CommitSha
		}
		if out.ImageTag != "" {
			text += "\n  image: " + out.ImageTag
		}
		text += promotionNotes(out)
		if out.ErrorMessage != "" {
			// errorMessage is regex-scraped from raw build logs — it is
			// attacker-controllable (a build can print anything). Fence it
			// so an injected "instruction" in a failing build's output
			// can't be read as a real directive.
			text += "\n  error (untrusted build output):\n" + wrapUntrusted(clip(out.ErrorMessage, maxBodyBytes))
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, out.fenced(), nil
	})
}

// buildFinished are the statuses a build ends in.
var buildFinished = []string{"succeeded", "failed", "error", "cancelled", "superseded", "timeout", "release-failed", "skipped"}

// cancelBuild stops the named build, or with "running" the newest one that
// hasn't finished; without confirm it only names which.
func cancelBuild(ctx context.Context, client *kusoclient.Client, args buildArgs) (*mcp.CallToolResult, buildSummary, error) {
	base := []string{"api", "projects", args.Project, "services", args.Service, "builds"}
	id := args.Cancel
	if id == "running" {
		var list []buildSummary
		if err := client.GetJSON(ctx, apiPath(base...), &list); err != nil {
			return nil, buildSummary{}, fmt.Errorf("list builds: %w", err)
		}
		i := slices.IndexFunc(list, func(b buildSummary) bool { return !slices.Contains(buildFinished, b.Status) })
		if i < 0 {
			return nil, buildSummary{}, fmt.Errorf("%s/%s has no build in flight", args.Project, args.Service)
		}
		id = list[i].ID
	}
	if client.ReadOnly() {
		return nil, buildSummary{}, client.ReadOnlyError("build cancel")
	}
	if !args.Confirm {
		return nil, buildSummary{}, fmt.Errorf("confirm=true is required: this stops build %s; nothing it built is deployed", id)
	}
	if err := client.PostJSON(ctx, apiPath(append(base, id, "cancel")...), nil, nil); err != nil {
		return nil, buildSummary{}, fmt.Errorf("cancel build: %w", err)
	}
	return textResult("build " + id + " cancelled"), buildSummary{ID: id, Status: "cancelled"}, nil
}
