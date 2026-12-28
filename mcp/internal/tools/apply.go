// MCP `apply` tool — apply a desired-state kuso.yml to a live project.
//
// The committing companion of `plan`: same /apply endpoint, without
// ?dryRun=1, so the server reconciles the YAML against the live project
// (create/update/delete services + addons). Mutating, so refused in
// --read-only mode (PostRaw with readOnlyOk=false).
//
// Agent flow: plan (see the blast radius) → apply (commit) → wait. Pair with bootstrap_project / add_service for greenfield, or
// just author a full kuso.yml and apply it.

package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type applyArgs struct {
	Project string `json:"project" jsonschema:"project name; must match the project: field in the YAML"`
	YAML    string `json:"yaml" jsonschema:"the full kuso.yml as a string"`
	NoBuild bool   `json:"noBuild,omitempty" jsonschema:"don't build created services yet, e.g. to set secrets first"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true for prune: true or a destructive change"`
}

// yamlSetsPruneTrue reports whether the kuso.yml sets the top-level
// `prune: true`, decoding it the way the server does (yaml.v3, first
// document, into spec.File's `prune` bool) so flow mappings, JSON,
// quoted keys, tags and anchors can't slip past a text heuristic. The
// server has no prune confirmation of its own, so anything that doesn't
// decode cleanly fails closed and needs confirm too.
func yamlSetsPruneTrue(y string) bool {
	var f struct {
		Prune bool `yaml:"prune"`
	}
	if err := yaml.Unmarshal([]byte(y), &f); err != nil {
		return true
	}
	return f.Prune
}

// applyResult mirrors spec.ApplyResult: the executed plan + per-step
// errors. The plan reuses the planResult projection (services + addons
// + crons + wouldDelete) so plan and apply report the same shape.
type applyResult struct {
	Plan   planResult  `json:"plan"`
	Errors []stepError `json:"errors,omitempty"`
	// FirstBuilds is by created service. Absent on older servers.
	FirstBuilds map[string]firstBuildState `json:"firstBuilds,omitempty"`
}

// firstBuildText says which created services now build and what is left to
// do for the others.
func (r applyResult) firstBuildText(noBuild bool) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(r.FirstBuilds)) {
		if fb := r.FirstBuilds[name]; fb.Triggered {
			fmt.Fprintf(&b, "%s: first build started; don't build it again, call wait\n", name)
		} else {
			fmt.Fprintf(&b, "%s: its first build did NOT start: %s. Fix that, then call build\n", name, fb.Error)
		}
	}
	var rest []string
	for _, name := range r.Plan.ServicesToCreate {
		failed := slices.ContainsFunc(r.Errors, func(e stepError) bool { return e.Resource == "service:"+name })
		if _, ok := r.FirstBuilds[name]; !ok && !failed {
			rest = append(rest, name)
		}
	}
	switch names := strings.Join(rest, ", "); {
	case len(rest) == 0:
	case noBuild:
		fmt.Fprintf(&b, "No first build was started for %s (noBuild); call build when it is ready\n", names)
	default:
		fmt.Fprintf(&b, "No first build was started for %s: an image or worker service needs none; for one built from a repo call build\n", names)
	}
	return b.String()
}

// stepError mirrors spec.StepError.
type stepError struct {
	Resource string `json:"resource"` // "service:api" / "addon:db" / "cron:nightly"
	Op       string `json:"op"`       // "create" / "update" / "delete" / …
	Message  string `json:"message"`
}

func registerApply(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Apply kuso.yml", effect: overwrite, idempotent: true}, &mcp.Tool{
		Name:        "apply",
		Description: "Apply a desired-state kuso.yml to a live project: creates and updates the services, addons and crons it names. A setting left out of one goes back to its default. Services it creates from a repo start building. Call plan first. Needs confirm=true when the YAML sets prune: true (which DELETES live services, addons and crons absent from it) or the plan has a destructive field change (volume or domain removal, release hook cleared, scale to 0). One bad resource doesn't stop the others; any per-step error marks the result as an error.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args applyArgs) (*mcp.CallToolResult, applyResult, error) {
		if args.Project == "" {
			return nil, applyResult{}, errors.New("project is required")
		}
		if strings.TrimSpace(args.YAML) == "" {
			return nil, applyResult{}, errors.New("yaml is required")
		}
		// prune: true deletes every live service/addon/cron missing from
		// the YAML. Gate that behind confirm=true, matching the
		// confirm-convention of the other mutating tools (bootstrap_project,
		// update_project, manage_addon delete). Run plan first to see what
		// would be removed.
		if !args.Confirm {
			var plan planResult
			planPath := apiPath("api", "projects", args.Project, "apply") + "?dryRun=1"
			if err := client.PostRaw(ctx, planPath, "application/x-yaml", []byte(args.YAML), true, &plan); err != nil {
				return nil, applyResult{}, fmt.Errorf("plan: %w", err)
			}
			if yamlSetsPruneTrue(args.YAML) {
				what := "nothing would be deleted now"
				if gone := plan.deletions(); len(gone) > 0 {
					what = fmt.Sprintf("this apply DELETES %d resource(s): %s", len(gone), strings.Join(gone, ", "))
				}
				if d := plan.destructiveChanges(); len(d) > 0 {
					what += fmt.Sprintf("; it also makes %d destructive change(s): %s", len(d), strings.Join(d, ", "))
				}
				return nil, applyResult{}, fmt.Errorf("this YAML sets prune: true, which deletes live resources absent from it; %s — retry with confirm=true (run plan to see the diff)", what)
			}
			if d := plan.destructiveChanges(); len(d) > 0 {
				return nil, applyResult{}, fmt.Errorf("this apply makes %d destructive change(s) (data or traffic loss): %s — retry with confirm=true (run plan to see the diff)", len(d), strings.Join(d, ", "))
			}
		}
		var out applyResult
		path := apiPath("api", "projects", args.Project, "apply")
		if !args.NoBuild {
			path += "?firstBuild=1"
		}
		if err := client.PostRaw(ctx, path, "application/x-yaml", []byte(args.YAML), false, &out); err != nil {
			return nil, applyResult{}, fmt.Errorf("apply: %w", err)
		}
		var b strings.Builder
		writePlanSections(&b, out.Plan)
		// The server intentionally returns per-step errors with HTTP
		// 200 (it doesn't abort on one bad resource). For the calling
		// agent a partial failure IS a failure: mark the tool result
		// IsError so it can't be mistaken for a clean apply. The
		// structured payload still carries the executed plan + errors.
		if len(out.Errors) > 0 {
			failed := map[string]bool{}
			for _, e := range out.Errors {
				failed[e.Resource] = true
			}
			if len(failed) >= out.Plan.changeCount() {
				fmt.Fprintf(&b, "Apply FAILED: every planned change failed, %d step error(s):\n", len(out.Errors))
			} else {
				fmt.Fprintf(&b, "Apply PARTIALLY FAILED: %d of %d planned change(s) failed, the others were applied:\n", len(failed), out.Plan.changeCount())
			}
			for _, e := range out.Errors {
				fmt.Fprintf(&b, "  ✖ %s (%s): %s\n", e.Resource, e.Op, e.Message)
			}
			b.WriteString(out.firstBuildText(args.NoBuild))
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: b.String()}},
			}, out, nil
		}
		if b.Len() == 0 {
			b.WriteString("Applied: no changes — live state already matched the YAML.\n")
		} else {
			b.WriteString("Applied.\n" + out.firstBuildText(args.NoBuild))
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: b.String()}},
		}, out, nil
	})
}
