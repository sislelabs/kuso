package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/redact"
)

// elicitConfirm asks the user, through a client that supports elicitation,
// to approve a write the tool refused for want of confirm, and runs it again
// with confirm when they accept. Without elicitation, or when the user
// declines, the refusal stands and the agent asks in the chat.
func elicitConfirm() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			call, ok := req.(*mcp.CallToolRequest)
			r, isTool := res.(*mcp.CallToolResult)
			if !ok || !isTool || err != nil || r == nil || !r.IsError || call.Params == nil || call.Session == nil {
				return res, err
			}
			if sc, _ := r.StructuredContent.(map[string]any); sc["code"] != "confirm_required" {
				return res, err
			}
			args := map[string]any{}
			if len(call.Params.Arguments) > 0 && json.Unmarshal(call.Params.Arguments, &args) != nil {
				return res, err
			}
			if args["confirm"] == true {
				return res, err
			}
			if p := call.Session.InitializeParams(); p == nil || p.Capabilities == nil || p.Capabilities.Elicitation == nil {
				return res, err
			}
			var text strings.Builder
			for _, c := range r.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					text.WriteString(tc.Text)
				}
			}
			why := strings.TrimSpace(strings.TrimPrefix(text.String(), "confirm=true is required"))
			answer, eerr := call.Session.Elicit(ctx, &mcp.ElicitParams{
				Message:         "Allow kuso " + call.Params.Name + " to make this change?\n" + strings.TrimLeft(why, ":— ") + "\n" + summarizeArgs(call.Params.Name, args),
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			})
			if eerr != nil {
				return res, err
			}
			if answer.Action != "accept" {
				for _, c := range r.Content {
					if tc, ok := c.(*mcp.TextContent); ok {
						tc.Text += "\nThe user was asked and did not approve (" + answer.Action + "); don't retry it."
						break
					}
				}
				r.StructuredContent = map[string]any{"code": "declined"}
				return res, err
			}
			args["confirm"] = true
			raw, merr := json.Marshal(args)
			if merr != nil {
				return res, err
			}
			params := *call.Params
			params.Arguments = raw
			return next(ctx, method, &mcp.CallToolRequest{Session: call.Session, Params: &params, Extra: call.Extra})
		}
	}
}

// Bounds of the approval prompt: one argument, and all of them.
const (
	maxPromptArg  = 1500
	maxPromptArgs = 6000
)

// summarizeArgs shows what the user is approving: every argument of the
// call, with credentials masked and long ones cut (clip says by how much).
// What the call targets comes first.
func summarizeArgs(tool string, args map[string]any) string {
	shown, _ := redact.Value(args, strings.Contains(tool, "secret")).(map[string]any)
	first := []string{"project", "service", "addon", "env", "environment", "action", "method", "path", "query", "body", "name", "host", "command"}
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(shown)), func(k string) bool { return slices.Contains(first, k) })
	var parts []string
	for _, k := range append(first, keys...) {
		v, ok := shown[k]
		if !ok || v == nil || v == "" || k == "confirm" {
			continue
		}
		s, isText := v.(string)
		switch {
		case k == "yaml":
			// The tool says what applying it does; the file may hold values.
			raw, _ := args[k].(string)
			s = fmt.Sprintf("(%d bytes, not shown)", len(raw))
		case !isText || strings.ContainsFunc(s, unicode.IsControl):
			// Encoded, so an argument can't add lines of its own to the prompt.
			var b strings.Builder
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if enc.Encode(v) != nil {
				continue
			}
			s = strings.TrimSpace(b.String())
		}
		parts = append(parts, k+"="+clip(s, maxPromptArg))
	}
	return clip(strings.Join(parts, "\n"), maxPromptArgs)
}
