// MCP `requests` tool: the ingress request log.

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type requestsArgs struct {
	Project  string `json:"project" jsonschema:"project name"`
	Service  string `json:"service,omitempty" jsonschema:"service short name; empty = the whole project"`
	Env      string `json:"env,omitempty" jsonschema:"environment; empty = every one"`
	Status   string `json:"status,omitempty" jsonschema:"e.g. 500, 5xx or 4xx"`
	Method   string `json:"method,omitempty" jsonschema:"HTTP method"`
	Path     string `json:"path,omitempty" jsonschema:"path contains this"`
	MinMs    int64  `json:"minMs,omitempty" jsonschema:"only requests at least this slow"`
	Since    string `json:"since,omitempty" jsonschema:"1h, 7d or an RFC3339 time"`
	Limit    int    `json:"limit,omitempty" jsonschema:"default 50, max 200"`
	BeforeID int64  `json:"beforeId,omitempty" jsonschema:"next (older) page, from the previous result"`
}

func registerRequests(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Request log", effect: reads}, &mcp.Tool{
		Name:        "requests",
		Description: "HTTP requests that reached a service through the ingress, newest first: time, method, path, status, duration. Errors are all kept, successes may be sampled. Read-only.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args requestsArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Project == "" {
			return nil, struct{}{}, errors.New("project is required")
		}
		seg := []string{"api", "projects", args.Project}
		if args.Service != "" {
			seg = append(seg, "services", args.Service)
		}
		q := url.Values{"limit": {strconv.Itoa(min(fallbackInt(args.Limit, 50), 200))}}
		for k, v := range map[string]string{"env": args.Env, "status": args.Status, "method": args.Method, "path": args.Path, "since": args.Since} {
			if v != "" {
				q.Set(k, v)
			}
		}
		for k, v := range map[string]int64{"minMs": args.MinMs, "beforeId": args.BeforeID} {
			if v > 0 {
				q.Set(k, strconv.FormatInt(v, 10))
			}
		}
		var out struct {
			Requests []struct {
				ID         int64  `json:"id"`
				Ts         string `json:"ts"`
				Service    string `json:"service"`
				Env        string `json:"env"`
				Host       string `json:"host"`
				Method     string `json:"method"`
				Path       string `json:"path"`
				Status     int    `json:"status"`
				DurationMs int64  `json:"durationMs"`
			} `json:"requests"`
			Collection *struct {
				Enabled bool   `json:"enabled"`
				Reason  string `json:"reason"`
			} `json:"collection"`
			NextBeforeID int64 `json:"nextBeforeId"`
		}
		if err := client.GetJSON(ctx, apiPath(append(seg, "requests")...)+"?"+q.Encode(), &out); err != nil {
			return nil, struct{}{}, fmt.Errorf("request log: %w", err)
		}
		note := ""
		if c := out.Collection; c != nil && !c.Enabled {
			note = "\nrequests are not being recorded on this instance (" + c.Reason + ")"
		}
		if len(out.Requests) == 0 {
			return textResult("no matching requests" + note), struct{}{}, nil
		}
		lines := make([]string, 0, len(out.Requests))
		for _, r := range out.Requests {
			lines = append(lines, fmt.Sprintf("%s %s/%s %s %s%s -> %d %dms", r.Ts, shortServiceName(r.Service, args.Project), r.Env, r.Method, r.Host, clip(r.Path, 400), r.Status, r.DurationMs))
		}
		body, shown := headLines(lines, maxBodyBytes)
		next := out.NextBeforeID
		if shown < len(lines) {
			next = out.Requests[max(shown-1, 0)].ID
		}
		// Paths and hosts are whatever a client sent.
		text := fmt.Sprintf("%d request(s), newest first:%s\n", shown, note) + wrapUntrusted(body)
		if next > 0 {
			text += fmt.Sprintf("[truncated: older requests exist; repeat with beforeId=%d]", next)
		}
		return textResult(text), struct{}{}, nil
	})
}
