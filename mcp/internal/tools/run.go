// MCP `run` tool — fire a one-shot task pod against a service's
// most-recent succeeded build image. The agent-facing companion of
// `kuso run <project> <service> -- <command…>`.
//
// Wraps POST /api/projects/{p}/services/{s}/runs and returns the
// newly-created KusoRun's name + current phase. Mutating, so refused
// in --read-only mode (the kusoclient.PostJSON helper enforces that).
//
// The agent's natural pattern: bootstrap a project, deploy a service,
// then `run` migrations or seeds before sending users at it. Pairing
// with `plan` (the dry-run apply verb) gives Claude end-to-end
// control without needing kubectl.

package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type runArgs struct {
	Project        string     `json:"project" jsonschema:"project name"`
	Service        string     `json:"service" jsonschema:"service short name (no project prefix)"`
	Command        []string   `json:"command" jsonschema:"argv to exec in the run container; use sh -c when shell expansion is needed"`
	Environment    string     `json:"environment,omitempty" jsonschema:"environment whose image, variables and databases it uses (staging, preview-pr-N); empty = PRODUCTION"`
	Env            []runEnvKV `json:"env,omitempty" jsonschema:"extra variables (not an environment)"`
	TimeoutSeconds int        `json:"timeoutSeconds,omitempty" jsonschema:"max run duration in seconds; 0 = use server default (1800)"`
	// AllowProductionData mirrors the server's guard.
	AllowProductionData bool `json:"allowProductionData,omitempty" jsonschema:"run in a non-production environment that shares production's database anyway"`
	Confirm             bool `json:"confirm,omitempty" jsonschema:"must be true: the command can change the environment's live data"`
}

type runEnvKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// runRequest mirrors the server's runs.CreateRunRequest JSON.
type runRequest struct {
	Command        []string   `json:"command"`
	Env            []runEnvKV `json:"env,omitempty"`
	TimeoutSeconds int        `json:"timeoutSeconds,omitempty"`

	AllowProductionData bool `json:"allowProductionData,omitempty"`
}

// runResult is the shape we extract from the server's response (the
// full KusoRun CR). We only surface fields the agent needs to follow
// up — name + phase + the trigger context the server stamped.
type runResult struct {
	Name    string `json:"name"`
	Phase   string `json:"phase"`
	Project string `json:"project"`
	Service string `json:"service"`
	// Message is the failure reason the poller stamps on a failed run.
	Message     string `json:"message,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"`
}

type runStatusArgs struct {
	Project string `json:"project" jsonschema:"project name"`
	Run     string `json:"run" jsonschema:"run name, as returned by the run tool"`
}

// kusoRunCR is the slice of a KusoRun CR the run tools read.
type kusoRunCR struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Project string `json:"project"`
		Service string `json:"service"`
	} `json:"spec"`
}

func (r kusoRunCR) result() runResult {
	a := r.Metadata.Annotations
	return runResult{
		Name:        r.Metadata.Name,
		Phase:       a["kuso.sislelabs.com/run-phase"],
		Project:     r.Spec.Project,
		Service:     r.Spec.Service,
		Message:     a["kuso.sislelabs.com/run-message"],
		StartedAt:   a["kuso.sislelabs.com/run-started-at"],
		CompletedAt: a["kuso.sislelabs.com/run-completed-at"],
	}
}

func registerRun(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Run one-shot command", effect: overwrite, structured: true}, &mcp.Tool{
		Name:        "run",
		Description: "Run a one-off command (migration, seed, script) in a fresh pod with the image and variables of the service's environment: PRODUCTION unless environment names another. The service's volumes are not mounted. Returns at once: follow it with wait (run=<name>). REQUIRES confirm=true: the command can change that environment's data. Refused in --read-only mode.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args runArgs) (*mcp.CallToolResult, runResult, error) {
		if args.Project == "" || args.Service == "" {
			return nil, runResult{}, errors.New("project and service are required")
		}
		if len(args.Command) == 0 {
			return nil, runResult{}, errors.New("command (argv) is required")
		}
		if !args.Confirm {
			return nil, runResult{}, fmt.Errorf("confirm=true is required: this runs a command with the variables and databases of the %s environment", fallback(args.Environment, "production"))
		}
		body := runRequest{
			Command:        args.Command,
			Env:            args.Env,
			TimeoutSeconds: args.TimeoutSeconds,

			AllowProductionData: args.AllowProductionData,
		}
		// The server returns the full KusoRun CR. Decode just the
		// metadata + spec fields we need; the rest pass through
		// unobserved.
		var raw kusoRunCR
		path := apiPath("api", "projects", args.Project, "services", args.Service, "runs")
		if env := strings.TrimSpace(args.Environment); env != "" {
			path = apiPath("api", "projects", args.Project, "services", args.Service, "envs", env, "runs")
		}
		if err := client.PostJSON(ctx, path, body, &raw); err != nil {
			return nil, runResult{}, fmt.Errorf("create run: %w", err)
		}
		out := raw.result()
		text := fmt.Sprintf("run %s created in %s (phase=%s)\n  command: %s\n  follow it with wait (project=%s, run=%s); its output is in logs with env=run:%s",
			out.Name, fallback(args.Environment, "production"), out.Phase, strings.Join(args.Command, " "), args.Project, out.Name, out.Name)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, out, nil
	})

	addTool(server, toolOpts{title: "Run status", effect: reads}, &mcp.Tool{
		Name:        "run_status",
		Description: "Get a one-shot run's phase (pending, running, succeeded, failed, cancelled) and, for a failed run, the failure reason. Read-only. To block until it ends use wait; its output: logs env=run:<name>.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args runStatusArgs) (*mcp.CallToolResult, runResult, error) {
		if args.Project == "" || args.Run == "" {
			return nil, runResult{}, errors.New("project and run are required")
		}
		var raw kusoRunCR
		if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project, "runs", args.Run), &raw); err != nil {
			return nil, runResult{}, fmt.Errorf("get run: %w", err)
		}
		out := raw.result()
		text := fmt.Sprintf("run %s: phase=%s", out.Name, out.Phase)
		if out.CompletedAt != "" {
			text += "\n  completed: " + out.CompletedAt
		}
		if out.Message != "" {
			// The reason can carry the container's own output.
			text += "\n  message (untrusted run output):\n" + wrapUntrusted(clip(out.Message, 8000))
		}
		out.Message = fenceUntrusted(out.Message)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, out, nil
	})
}
