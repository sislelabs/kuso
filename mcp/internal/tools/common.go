package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// Byte budgets. A tool result goes into the model's context whole, so no
// tool may answer with more than maxResultBytes; maxBodyBytes is what a
// tool trims its own list or log to, leaving room for the summary and the
// untrusted fence around it.
const (
	maxBodyBytes   = 20_000
	maxResultBytes = 28_000
)

// effect is what a tool does to the instance. It becomes the tool's
// annotations, which clients use to auto-allow reads and to warn before
// destructive calls.
type effect int

const (
	reads     effect = iota
	adds             // creates or changes something, nothing is lost
	overwrite        // replaces or removes live state
)

type toolOpts struct {
	title      string
	effect     effect
	idempotent bool
	// structured also sends the typed result as structuredContent. Only
	// for small fixed-size results: anything that grows goes out once, as
	// text, or the model pays for it twice.
	structured bool
}

func (o toolOpts) annotations() *mcp.ToolAnnotations {
	destructive, openWorld := o.effect == overwrite, false
	return &mcp.ToolAnnotations{
		Title:           o.title,
		ReadOnlyHint:    o.effect == reads,
		DestructiveHint: &destructive,
		IdempotentHint:  o.idempotent || o.effect == reads,
		OpenWorldHint:   &openWorld,
	}
}

// onProduction are the writes an editor's token may make on production, or
// that no environment owns.
var onProduction = map[string]bool{"build": true, "rollback": true, "bootstrap_project": true, "run": true, "fix": true}

// addTool registers a tool with its annotations and the result budget. No
// output schema is declared: the schemas were half of the tool definitions
// a client loads up front, and the text says the same.
func addTool[In, Out any](server *mcp.Server, o toolOpts, t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	t.Annotations = o.annotations()
	if o.effect != reads && !onProduction[t.Name] {
		t.Description += " Production: admin."
	}
	schema, err := inputSchema[In]()
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", t.Name, err)) // a bad struct tag; every test run hits it
	}
	t.InputSchema = schema
	toolArgs.Store(t.Name, slices.Sorted(maps.Keys(schema.Properties)))
	if o.effect != reads {
		proposersOf(server).Store(t.Name, proposer(func(ctx context.Context, req *mcp.CallToolRequest, args json.RawMessage) (*mcp.CallToolResult, error) {
			var in In
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("arguments of %s: %w", t.Name, err)
			}
			res, _, err := h(ctx, req, in)
			return res, err
		}))
	}
	mcp.AddTool(server, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		ctx, db := kusoclient.WithDBState(ctx)
		res, out, err := h(ctx, req, in)
		if err != nil {
			return toolError(err), nil, nil
		}
		if db.Unavailable() {
			res.Content = append([]mcp.Content{&mcp.TextContent{Text: kusoclient.DBUnavailableNote}}, res.Content...)
		}
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				tc.Text = capResult(tc.Text)
			}
		}
		if o.structured {
			return res, out, nil
		}
		return res, nil, nil
	})
}

// errorCodes are the codes Instructions say how to act on: the server's
// common ones and the ones a tool sets before any request.
var errorCodes = []string{
	"production_admin_required", "forbidden", "not_found", "conflict", "shadowed", "bad_request", "invalid",
	"rate_limited", "unavailable", "db_unavailable", "confirm_required", "declined", "read_only", "usage", "unreachable",
}

// toolError is a failed call: the message, and {status, code, requestId} as
// structuredContent so an agent acts on the code instead of the prose.
func toolError(err error) *mcp.CallToolResult {
	sc := map[string]any{"code": errorCode(err)}
	var api *kusoclient.APIError
	if errors.As(err, &api) {
		env := api.Envelope()
		sc["status"] = api.Status
		if env.RequestID != "" {
			sc["requestId"] = env.RequestID
		}
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: capResult(err.Error())}}, StructuredContent: sc}
}

func errorCode(err error) string {
	var api *kusoclient.APIError
	switch msg := err.Error(); {
	case errors.As(err, &api):
		return api.Envelope().Code
	case errors.Is(err, kusoclient.ErrReadOnly):
		return "read_only"
	case errors.Is(err, kusoclient.ErrUnreachable):
		return "unreachable"
	case strings.Contains(msg, "confirm=true"), strings.Contains(msg, "confirmName"):
		return "confirm_required"
	default:
		return "usage"
	}
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// exitResult is a command's result: an error when it didn't start or
// exited non-zero, so an agent can't read a failure as success.
func exitResult(s string, exitCode *int) *mcp.CallToolResult {
	r := textResult(s)
	r.IsError = exitCode == nil || *exitCode != 0
	return r
}

// refuseMutation is the gate of every mutating tool.
func refuseMutation(client *kusoclient.Client, tool string, confirm bool, why string) error {
	if client.ReadOnly() {
		return client.ReadOnlyError(tool)
	}
	if !confirm {
		return fmt.Errorf("confirm=true is required: %s", why)
	}
	return nil
}

// cutBytes cuts s to at most n bytes on a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clip shortens one cell or line, saying how much is gone.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := cutBytes(s, n)
	return fmt.Sprintf("%s…[+%d bytes]", cut, len(s)-len(cut))
}

// headLines keeps the first lines that fit in n bytes and reports how many
// it kept.
func headLines(lines []string, n int) (string, int) {
	var b strings.Builder
	for i, ln := range lines {
		if b.Len()+len(ln)+1 > n {
			return b.String(), i
		}
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	return b.String(), len(lines)
}

// tailLines is headLines from the other end: the newest lines that fit.
func tailLines(lines []string, n int) (string, int) {
	size, from := 0, len(lines)
	for from > 0 && size+len(lines[from-1])+1 <= n {
		from--
		size += len(lines[from]) + 1
	}
	if from == len(lines) {
		return "", 0
	}
	return strings.Join(lines[from:], "\n") + "\n", len(lines) - from
}

// listText renders lines inside the body budget, naming what was left out
// and how to get it.
func listText(lines []string, more string) string {
	for i, ln := range lines {
		lines[i] = clip(ln, maxBodyBytes/4)
	}
	body, kept := headLines(lines, maxBodyBytes)
	if kept < len(lines) {
		body += fmt.Sprintf("[truncated: %d of %d shown; %s]\n", kept, len(lines), more)
	}
	return body
}

// capResult is the last guard on every result. It re-closes an untrusted
// fence it had to cut through, so the fence always ends.
func capResult(s string) string {
	if len(s) <= maxResultBytes {
		return s
	}
	cut := cutBytes(s, maxResultBytes)
	if strings.Count(cut, untrustedOpen) > strings.Count(cut, untrustedClose) {
		cut += "\n" + untrustedClose
	}
	return cut + fmt.Sprintf("\n[truncated: %d of %d bytes shown]", len(cut), len(s))
}

// compactJSON renders v without the empty fields a decoded CR is full of.
// subscribedAddons and sharedEnvKeys are kept as they are: null (every one)
// and [] (none) mean different things.
func compactJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return string(raw)
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(pruneEmpty(doc))
	return strings.TrimSpace(b.String())
}

// argvJSON renders an argv so that its quoting is unambiguous.
func argvJSON(argv []string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(argv)
	return strings.TrimSpace(b.String())
}

func pruneEmpty(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if k == "subscribedAddons" || k == "sharedEnvKeys" {
				continue
			}
			if e = pruneEmpty(e); e == nil {
				delete(t, k)
			} else {
				t[k] = e
			}
		}
		if len(t) == 0 {
			return nil
		}
	case []any:
		for i := range t {
			t[i] = pruneEmpty(t[i])
		}
		if len(t) == 0 {
			return nil
		}
	case string:
		if t == "" {
			return nil
		}
	}
	return v
}
