// MCP `undo` tool: take back a service's newest config or variable change.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type undoArgs struct {
	Project string `json:"project"`
	Service string `json:"service" jsonschema:"service short name"`
	Env     string `json:"env,omitempty" jsonschema:"undo the variable change made on this environment alone"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to undo; without it the refusal names the change"`
}

type revision struct {
	ID        string          `json:"id"`
	Summary   string          `json:"summary"`
	CreatedAt string          `json:"createdAt"`
	Undoable  bool            `json:"undoable"`
	Snapshot  json.RawMessage `json:"snapshot"`
}

// change describes a revision that changed config, or "" for one that
// didn't. exact: the values it replaced are stored.
func (r revision) change() (what string, exact bool) {
	var snap struct {
		Patch         map[string]json.RawMessage `json:"patch"`
		Op            string                     `json:"op"`
		Informational bool                       `json:"informational"`
		Before        json.RawMessage            `json:"before"`
	}
	_ = json.Unmarshal(r.Snapshot, &snap)
	switch {
	case r.Undoable:
		return fallback(r.Summary, "variables"), true
	case snap.Op == "service.envSecret":
		return fallback(r.Summary, "variables"), false
	case snap.Informational:
		return "", false
	case len(snap.Patch) > 0:
		var keys []string
		for k, v := range snap.Patch {
			// Undoing a start stops every environment, which the bare field
			// name doesn't say.
			switch {
			case k == "stopped" && string(v) == "true":
				k = "the stop (undone, every environment STARTS)"
			case k == "stopped":
				k = "the start (undone, every environment STOPS)"
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		what = strings.Join(keys, ", ")
	case snap.Op != "":
		what = fallback(r.Summary, snap.Op)
	}
	return what, len(snap.Before) > 0 && string(snap.Before) != "null"
}

// reverted names the change r itself took back, when r is a revert or an
// undo: undoing r puts that change back, which "undo" alone doesn't say.
func (r revision) reverted(revs []revision) (desc string, ok bool) {
	var snap struct {
		RevertOf string `json:"revertOf"`
	}
	_ = json.Unmarshal(r.Snapshot, &snap)
	if snap.RevertOf == "" {
		return "", false
	}
	for _, o := range revs {
		if o.ID != snap.RevertOf {
			continue
		}
		if what, _ := o.change(); what != "" {
			return fmt.Sprintf("%s from %s", what, o.CreatedAt), true
		}
	}
	id := snap.RevertOf
	if len(id) > 8 {
		id = id[:8]
	}
	return "revision " + id, true
}

// envVars: a variable change recorded on one environment.
func (r revision) envVars() bool {
	var snap struct {
		Op string `json:"op"`
	}
	_ = json.Unmarshal(r.Snapshot, &snap)
	return snap.Op == "environment.overrides"
}

func registerUndo(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Undo config change", effect: overwrite}, &mcp.Tool{
		Name:        "undo",
		Description: "Take back a service's newest settings or variable change (port, command, scale, health check, image, domains, addon subscriptions, variables, secrets): the values it replaced are put back, secrets included, and every environment rolls (with env, only that one). For a bad build use rollback. Call it without confirm to see which change it would undo. REQUIRES confirm=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args undoArgs) (*mcp.CallToolResult, struct{}, error) {
		if client.ReadOnly() {
			return nil, struct{}{}, client.ReadOnlyError("undo")
		}
		if args.Project == "" || args.Service == "" {
			return nil, struct{}{}, errors.New("project and service are required")
		}
		path, rolls := apiPath("api", "projects", args.Project, "revisions", "service", args.Service), "every environment"
		if args.Env != "" {
			path, rolls = path+"?"+url.Values{"env": {args.Env}}.Encode(), args.Env
		}
		var revs []revision
		if err := client.GetJSON(ctx, path, &revs); err != nil {
			return nil, struct{}{}, fmt.Errorf("list changes: %w", err)
		}
		slices.SortStableFunc(revs, func(a, b revision) int { return strings.Compare(b.CreatedAt, a.CreatedAt) })
		for _, r := range revs {
			what, exact := r.change()
			if what == "" || args.Env != "" && !r.envVars() {
				continue
			}
			if !exact {
				return nil, struct{}{}, fmt.Errorf("the newest change (%s, %s) stored no earlier value; set it back by hand or use `kuso revision revert`", what, r.CreatedAt)
			}
			verb, done := fmt.Sprintf("undo %s from %s", what, r.CreatedAt), fmt.Sprintf("undid %s from %s", what, r.CreatedAt)
			if back, ok := r.reverted(revs); ok {
				verb = fmt.Sprintf("RE-APPLY %s, which was undone at %s (the newest change is itself an undo or revert, so undoing it puts that change back)", back, r.CreatedAt)
				done = fmt.Sprintf("re-applied %s, which had been undone at %s", back, r.CreatedAt)
			}
			if !args.Confirm {
				return nil, struct{}{}, fmt.Errorf("confirm=true is required: this would %s and roll %s", verb, rolls)
			}
			if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "revisions", r.ID, "revert")+"?mode=undo", nil, nil); err != nil {
				return nil, struct{}{}, fmt.Errorf("undo: %w", err)
			}
			return textResult(done + "; call wait to see it serving"), struct{}{}, nil
		}
		return nil, struct{}{}, errors.New("no config change to undo")
	})
}
