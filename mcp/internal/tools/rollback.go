// MCP `list_builds` + `rollback` tools.
//
//   list_builds  recent builds for a service, newest first (read-only)
//   rollback     re-point an environment at a previous build's image
//                (mutating)
//
// Why these exist: an agent could deploy through MCP but could not undo
// a deploy through MCP — rollback existed only in the CLI. That forced a
// surface switch at exactly the wrong moment, during an incident the
// agent itself caused. list_builds is its companion: rollback needs a
// build id, and without a listing tool the agent had no way to discover
// one.
//
// Rollback is promotion-only. It re-points the environment at an image
// an earlier build already pushed; it does not rebuild, and it cannot
// resurrect a build whose image aged out of the retention window (the
// server returns 400 in that case, which surfaces here as a tool error).

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type listBuildsArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max builds to return (default 10, max 50)"`
	Offset  int    `json:"offset,omitempty" jsonschema:"skip this many newer builds (the next page is named in the result)"`
}

// listBuildsResult wraps the build list in an object — the MCP SDK
// requires tool output schemas to be objects, not bare arrays.
type listBuildsResult struct {
	Builds []buildSummary `json:"builds"`
	// More is true when older builds exist beyond the returned window.
	More bool `json:"more,omitempty"`
}

// rollbackResult is the slice of the KusoEnvironment CR the rollback
// endpoint returns (it is the re-pointed env, not a build summary).
type rollbackResult struct {
	Environment string `json:"environment"`
	ImageRepo   string `json:"imageRepository,omitempty"`
	ImageTag    string `json:"imageTag,omitempty"`
}

// rollbackEnvWire decodes the server's KusoEnvironment response.
type rollbackEnvWire struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Image *struct {
			Repository string `json:"repository"`
			Tag        string `json:"tag"`
		} `json:"image"`
	} `json:"spec"`
}

func (w rollbackEnvWire) result() rollbackResult {
	r := rollbackResult{Environment: w.Metadata.Name}
	if w.Spec.Image != nil {
		r.ImageRepo = w.Spec.Image.Repository
		r.ImageTag = w.Spec.Image.Tag
	}
	return r
}

type rollbackArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Build   string `json:"build" jsonschema:"the build id to roll back TO — get one from list_builds; it must have status=succeeded and still have its image"`
	Env     string `json:"env,omitempty" jsonschema:"environment; empty = production"`
	Force   bool   `json:"force,omitempty" jsonschema:"allow a build of another branch than the environment deploys (project admin); only when the user asked for that build"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true: it deploys to a live environment"`
}

func registerRollback(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "List builds", effect: reads}, &mcp.Tool{
		Name: "list_builds",
		Description: "List recent builds for a service, newest first. Read-only. " +
			"Use this to find a rollback target: pick a build with status=succeeded that " +
			"predates the bad deploy, then pass its id to rollback.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listBuildsArgs) (*mcp.CallToolResult, listBuildsResult, error) {
		if args.Project == "" || args.Service == "" {
			return nil, listBuildsResult{}, errors.New("project and service are required")
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 10
		}
		if limit > 50 {
			limit = 50
		}
		var out []buildSummary
		q := url.Values{"limit": {strconv.Itoa(limit)}}
		if args.Offset > 0 {
			q.Set("offset", strconv.Itoa(args.Offset))
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "builds") + "?" + q.Encode()
		hdr, err := client.GetJSONHeader(ctx, path, &out)
		if err != nil {
			return nil, listBuildsResult{}, fmt.Errorf("list builds: %w", err)
		}
		next := hdr.Get("X-Kuso-Next-Offset")
		if len(out) > limit {
			// A server without paging answers with everything.
			out, next = out[:limit], strconv.Itoa(args.Offset+limit)
		}
		more := next != ""
		var b strings.Builder
		if len(out) == 0 {
			b.WriteString("No builds found for this service.")
		} else {
			fmt.Fprintf(&b, "%d build(s), newest first:\n", len(out))
			for _, s := range out {
				fmt.Fprintf(&b, "  %s  %-10s %s", s.ID, s.Status, s.Branch)
				if s.CommitSha != "" {
					fmt.Fprintf(&b, " @%s", s.CommitSha)
				}
				if s.FinishedAt != "" {
					fmt.Fprintf(&b, "  (%s)", s.FinishedAt)
				}
				if notes := promotionNotes(s); notes != "" {
					b.WriteString(strings.ReplaceAll(notes, "\n  ", "\n      "))
				}
				b.WriteString("\n")
			}
			if more {
				fmt.Fprintf(&b, "[truncated: older builds exist; pass offset=%s for the next page]\n", next)
			}
			b.WriteString("Only a build with status=succeeded can be a rollback target.")
		}
		for i := range out {
			out[i] = out[i].fenced()
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: b.String()}},
		}, listBuildsResult{Builds: out, More: more}, nil
	})

	addTool(server, toolOpts{title: "Roll back", effect: overwrite, idempotent: true, structured: true}, &mcp.Tool{
		Name: "rollback",
		Description: "Roll an environment back to a previous build's image, chosen with list_builds. It does NOT rebuild, and fails if " +
			"the build never succeeded or its image was pruned. An image service has no builds: use deploy_image. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args rollbackArgs) (*mcp.CallToolResult, rollbackResult, error) {
		if args.Project == "" || args.Service == "" || args.Build == "" {
			return nil, rollbackResult{}, errors.New("project, service and build are required")
		}
		if !args.Confirm {
			return nil, rollbackResult{}, errors.New(
				"confirm=true is required — rollback re-points a live environment at an older image " +
					"(a production deploy). Run list_builds first to confirm the target build succeeded")
		}
		if client.ReadOnly() {
			return nil, rollbackResult{}, errors.New("kuso-mcp is running in --read-only mode; rollback is refused")
		}
		path := apiPath("api", "projects", args.Project, "services", args.Service, "builds", args.Build, "rollback")
		q := url.Values{}
		if env := strings.TrimSpace(args.Env); env != "" {
			q.Set("env", env)
		}
		if args.Force {
			q.Set("force", "true")
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		var wire rollbackEnvWire
		if err := client.PostJSON(ctx, path, struct{}{}, &wire); err != nil {
			return nil, rollbackResult{}, fmt.Errorf("rollback: %w", err)
		}
		out := wire.result()
		target := args.Env
		if target == "" {
			target = "production"
		}
		text := fmt.Sprintf("Rolled %s/%s (%s) back to build %s", args.Project, args.Service, target, args.Build)
		if out.Environment != "" {
			text += fmt.Sprintf(" (env CR %s)", out.Environment)
		}
		if out.ImageTag != "" {
			text += fmt.Sprintf(" — now serving image tag %s", out.ImageTag)
		}
		text += ".\nCall wait to see it serving."
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, out, nil
	})
}
