package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolArgs is each tool's argument names, recorded by addTool.
var toolArgs sync.Map // tool name -> []string

var unexpectedArgs = regexp.MustCompile(`unexpected additional properties (\[[^\]]*\])`)

// argHints adds the arguments a tool takes to the SDK's refusal of one it
// doesn't ("unexpected additional properties [\"sql\"]"), which named only
// the wrong key and left the agent guessing.
func argHints() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			p, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			r, isTool := res.(*mcp.CallToolResult)
			if !ok || p == nil || !isTool || r == nil || !r.IsError {
				return res, err
			}
			for _, c := range r.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					tc.Text += argHint(p.Name, tc.Text)
				}
			}
			// The SDK refused the arguments before the tool ran.
			if r.StructuredContent == nil {
				r.StructuredContent = map[string]any{"code": "usage"}
			}
			return res, err
		}
	}
}

// runEnvName is run's env sent as a string: an environment name, which
// every other tool takes as env but run takes as environment.
var runEnvName = regexp.MustCompile(`validating /properties/env: type: (.*) has type "string"`)

func argHint(tool, text string) string {
	if m := runEnvName.FindStringSubmatch(text); m != nil && tool == "run" {
		return fmt.Sprintf(" In run, env is extra variables ([{name, value}]); name the environment with environment=%q.", m[1])
	}
	m := unexpectedArgs.FindStringSubmatch(text)
	v, known := toolArgs.Load(tool)
	if m == nil || !known {
		return ""
	}
	var bad []string
	if json.Unmarshal([]byte(m[1]), &bad) != nil {
		return ""
	}
	args := v.([]string)
	var out strings.Builder
	for _, b := range bad {
		if near := nearestArg(b, args); near != "" {
			fmt.Fprintf(&out, " Did you mean %q for %q?", near, b)
		}
	}
	fmt.Fprintf(&out, " %s takes: %s.", tool, strings.Join(args, ", "))
	return out.String()
}

// nearestArg is the argument within two edits of name, or one that starts
// or ends with it.
func nearestArg(name string, args []string) string {
	best, bestD := "", 3
	for _, a := range args {
		d := editDistance(strings.ToLower(name), strings.ToLower(a))
		if strings.HasPrefix(a, name) || strings.HasSuffix(strings.ToLower(a), strings.ToLower(name)) {
			d = min(d, 1)
		}
		if d < bestD {
			best, bestD = a, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
