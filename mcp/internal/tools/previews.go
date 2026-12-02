package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// ---------- list_previews ----------

type listPreviewsArgs struct {
	Project string `json:"project"`
}

type previewService struct {
	Service string `json:"service"`
	Env     string `json:"env"`
	URL     string `json:"url,omitempty"`
}

type preview struct {
	Name        string           `json:"name"`
	Kind        string           `json:"kind"`
	PullRequest int              `json:"pullRequest,omitempty"`
	Branch      string           `json:"branch,omitempty"`
	Services    []previewService `json:"services"`
	LastPushAt  string           `json:"lastPushAt,omitempty"`
	ExpiresAt   string           `json:"expiresAt,omitempty"`
	ReclaimAt   string           `json:"reclaimAt,omitempty"`
}

func runListPreviews(ctx context.Context, client *kusoclient.Client, args listPreviewsArgs) ([]preview, error) {
	if args.Project == "" {
		return nil, errors.New("project is required")
	}
	var out []preview
	if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project, "previews"), &out); err != nil {
		return nil, fmt.Errorf("list previews: %w", err)
	}
	return out, nil
}

func previewLine(p preview) string {
	what := "PR #" + fmt.Sprint(p.PullRequest)
	if p.Kind == "branch" {
		what = "branch " + p.Branch
	}
	parts := []string{p.Name + " (" + what + ")"}
	for _, s := range p.Services {
		parts = append(parts, s.Service+" "+s.URL)
	}
	if p.LastPushAt != "" {
		parts = append(parts, "last push "+p.LastPushAt)
	}
	if p.ExpiresAt != "" {
		parts = append(parts, "expires "+p.ExpiresAt)
	}
	if p.ReclaimAt != "" {
		parts = append(parts, "removed if no push by "+p.ReclaimAt)
	}
	return "  " + strings.Join(parts, " | ")
}

func registerListPreviews(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "List previews", effect: reads}, &mcp.Tool{
		Name:        "list_previews",
		Description: "A project's PR previews and branch envs: URLs, last push, removal time.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listPreviewsArgs) (*mcp.CallToolResult, struct{}, error) {
		out, err := runListPreviews(ctx, client, args)
		if err != nil {
			return nil, struct{}{}, err
		}
		if len(out) == 0 {
			return textResult("no previews or branch environments in " + args.Project), struct{}{}, nil
		}
		lines := make([]string, 0, len(out))
		for _, p := range out {
			lines = append(lines, previewLine(p))
		}
		// Branch names come from whoever can push to the repo.
		return textResult(fmt.Sprintf("%d preview(s):\n", len(out)) + wrapUntrusted(listText(lines, "ask about one preview by name"))), struct{}{}, nil
	})
}
