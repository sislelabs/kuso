// MCP `call_api` tool: any documented API operation the other tools don't
// cover, with the caller's own token. Only operations in /api/openapi.json
// are sent; a write needs confirm, and without it the tool says what the
// operation is and, where the server can preview it, what it would change.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type callAPIArgs struct {
	Method  string            `json:"method" enum:"GET,POST,PUT,PATCH,DELETE"`
	Path    string            `json:"path" jsonschema:"filled in, e.g. /api/projects/shop/addons/db/logs"`
	Query   map[string]string `json:"query,omitempty"`
	Body    any               `json:"body,omitempty"`
	Confirm bool              `json:"confirm,omitempty"`
}

// apiOperation is what call_api needs of one OpenAPI operation.
type apiOperation struct {
	Summary     string `json:"summary"`
	ScopedToken string `json:"x-kuso-scoped-token"`
	Editor      string `json:"x-kuso-editor"`
	WebSocket   bool   `json:"x-kuso-websocket"`
	DryRun      string `json:"x-kuso-dry-run"`
	// raw is the whole operation, request body schema included.
	raw json.RawMessage
}

type apiDoc struct {
	Paths map[string]map[string]apiOperation
}

func (d *apiDoc) UnmarshalJSON(b []byte) error {
	var wire struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	d.Paths = map[string]map[string]apiOperation{}
	for p, ops := range wire.Paths {
		d.Paths[p] = map[string]apiOperation{}
		for m, raw := range ops {
			var op apiOperation
			if json.Unmarshal(raw, &op) == nil {
				op.raw = raw
				d.Paths[p][m] = op
			}
		}
	}
	return nil
}

// index answers GET /api/openapi.json: the whole document is far over the
// result budget, so it is one line per operation call_api can send,
// filtered by search, or the full entry of the operation named.
func (d *apiDoc) index(search, operation string) *mcp.CallToolResult {
	if method, tmpl, ok := strings.Cut(strings.TrimSpace(operation), " "); ok {
		op, ok := d.Paths[tmpl][strings.ToLower(method)]
		if !ok {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: operation + " is not in the document; search for it with query.search"}}, StructuredContent: map[string]any{"code": "not_found"}}
		}
		return textResult(operation + "\n" + clip(string(op.raw), maxBodyBytes))
	}
	search = strings.ToLower(strings.TrimSpace(search))
	var lines []string
	for _, tmpl := range slices.Sorted(maps.Keys(d.Paths)) {
		for _, m := range slices.Sorted(maps.Keys(d.Paths[tmpl])) {
			op := d.Paths[tmpl][m]
			if search != "" && !strings.Contains(strings.ToLower(tmpl+" "+op.Summary), search) || apiPathRefused(tmpl, op) != "" {
				continue
			}
			ln := strings.ToUpper(m) + " " + tmpl + "  " + op.Summary + "  [token: " + fallback(op.ScopedToken, "public")
			if op.Editor != "" {
				ln += ", editor: " + op.Editor
			}
			if op.DryRun != "" {
				ln += ", preview: " + op.DryRun
			}
			lines = append(lines, ln+"]")
		}
	}
	head := fmt.Sprintf("%d operation(s); query.operation=\"METHOD /path\" shows one with its request body\n", len(lines))
	return textResult(head + listText(lines, "narrow it with query.search"))
}

// The document is the same for every caller of one server version, so it is
// fetched once per server and kept a while.
var (
	apiDocsMu sync.Mutex
	apiDocs   = map[string]cachedDoc{}
)

const apiDocTTL = 10 * time.Minute

type cachedDoc struct {
	doc *apiDoc
	at  time.Time
}

func loadAPIDoc(ctx context.Context, client *kusoclient.Client) (*apiDoc, error) {
	apiDocsMu.Lock()
	c, ok := apiDocs[client.URL()]
	apiDocsMu.Unlock()
	if ok && time.Since(c.at) < apiDocTTL {
		return c.doc, nil
	}
	var doc apiDoc
	if err := client.GetJSON(ctx, "/api/openapi.json", &doc); err != nil {
		return nil, fmt.Errorf("read /api/openapi.json: %w", err)
	}
	apiDocsMu.Lock()
	apiDocs[client.URL()] = cachedDoc{doc: &doc, at: time.Now()}
	apiDocsMu.Unlock()
	return &doc, nil
}

// match finds the documented path a concrete one fills in. A literal
// segment beats a parameter, as in the router.
func (d *apiDoc) match(path string) (string, bool) {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	best, bestLiterals := "", -1
	for tmpl := range d.Paths {
		t := strings.Split(strings.Trim(tmpl, "/"), "/")
		literals, ok := 0, len(t) == len(segs)
		for i := 0; ok && i < len(t); i++ {
			switch {
			case strings.HasPrefix(t[i], "{"):
			case t[i] == segs[i]:
				literals++
			default:
				ok = false
			}
		}
		if ok && (literals > bestLiterals || literals == bestLiterals && tmpl < best) {
			best, bestLiterals = tmpl, literals
		}
	}
	return best, best != ""
}

// apiPathRefused are documented paths call_api never sends: sockets, the
// addon web UI proxy, sign-in and the MCP endpoint itself.
func apiPathRefused(tmpl string, op apiOperation) string {
	switch {
	case op.WebSocket || strings.HasPrefix(tmpl, "/ws/"):
		return "it is a WebSocket; use logs, or the CLI's kuso logs -f / kuso shell"
	case strings.Contains(tmpl, "/webui"):
		return "it is an addon's web UI; open it in a browser"
	case strings.HasPrefix(tmpl, "/api/auth/"):
		return "sign-in and sessions are the user's, not an agent's"
	case !strings.HasPrefix(tmpl, "/api/"):
		return "only /api operations are sent"
	}
	return ""
}

func registerCallAPI(server *mcp.Server, client *kusoclient.Client) {
	addTool(server, toolOpts{title: "Call any API operation", effect: overwrite}, &mcp.Tool{
		Name:        "call_api",
		Description: "Any API operation no other tool covers; prefer those. Find it with GET /api/openapi.json and query.search=<word>; query.operation=\"METHOD /path\" shows its body. Anything but GET needs confirm; without it the call is described and, where the server can, previewed.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args callAPIArgs) (*mcp.CallToolResult, struct{}, error) {
		method := strings.ToUpper(strings.TrimSpace(args.Method))
		if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
			return nil, struct{}{}, errors.New("method must be GET, POST, PUT, PATCH or DELETE")
		}
		path := strings.TrimSpace(args.Path)
		if !strings.HasPrefix(path, "/api/") || strings.ContainsAny(path, "?#") || strings.Contains(path, "//") || slices.Contains(strings.Split(path, "/"), "..") || slices.Contains(strings.Split(path, "/"), ".") {
			return nil, struct{}{}, errors.New("path must start with /api/, without a query (use query) or dot segments")
		}
		if method != http.MethodGet && client.ReadOnly() {
			return nil, struct{}{}, client.ReadOnlyError("call_api " + method)
		}
		doc, err := loadAPIDoc(ctx, client)
		if err != nil {
			return nil, struct{}{}, err
		}
		if method == http.MethodGet && path == "/api/openapi.json" {
			return doc.index(args.Query["search"], args.Query["operation"]), struct{}{}, nil
		}
		tmpl, ok := doc.match(path)
		if !ok {
			return nil, struct{}{}, fmt.Errorf("%s is not in /api/openapi.json", path)
		}
		op, ok := doc.Paths[tmpl][strings.ToLower(method)]
		if !ok {
			var have []string
			for m := range doc.Paths[tmpl] {
				have = append(have, strings.ToUpper(m))
			}
			slices.Sort(have)
			return nil, struct{}{}, fmt.Errorf("%s takes %s, not %s", tmpl, strings.Join(have, ", "), method)
		}
		if why := apiPathRefused(tmpl, op); why != "" {
			return nil, struct{}{}, fmt.Errorf("call_api does not send %s %s: %s", method, tmpl, why)
		}
		// A read-only session may still carry a login's whole authority
		// (an unscoped token on the hosted /mcp, or --read-only over a
		// login): it reads what a read token may, not secrets or values.
		switch {
		case client.ReadOnly() && op.ScopedToken != "read":
			return nil, struct{}{}, client.ReadOnlyError(fmt.Sprintf("call_api %s %s, which a read token can't call,", method, tmpl))
		case client.DeployOnly() && op.ScopedToken != "read" && op.ScopedToken != "deploy":
			return nil, struct{}{}, fmt.Errorf("%w: this token may only deploy; %s %s needs %s access", kusoclient.ErrReadOnly, method, tmpl, fallback(op.ScopedToken, "an unscoped token"))
		}
		var body []byte
		if args.Body != nil {
			if body, err = json.Marshal(args.Body); err != nil {
				return nil, struct{}{}, fmt.Errorf("encode body: %w", err)
			}
		}
		q := url.Values{}
		for k, v := range args.Query {
			q.Set(k, v)
		}
		if method != http.MethodGet && !args.Confirm {
			return nil, struct{}{}, describeCall(ctx, client, method, path, tmpl, op, q, body)
		}
		if method == http.MethodDelete && tmpl == "/api/projects/{project}/services/{service}" && q.Get("withEnvironments") != "true" {
			segs := strings.Split(strings.Trim(path, "/"), "/")
			if err := refuseWithCopies(ctx, client, segs[2], segs[4]); err != nil {
				return nil, struct{}{}, err
			}
		}
		full := path
		if len(q) > 0 {
			full += "?" + q.Encode()
		}
		status, resp, err := client.Raw(ctx, method, full, body)
		if err != nil {
			return nil, struct{}{}, err
		}
		res := apiAnswer(method, full, status, resp)
		if hint := client.Reauth(); status == http.StatusUnauthorized && hint != "" {
			res.Content = append(res.Content, &mcp.TextContent{Text: hint})
		}
		return res, struct{}{}, nil
	})
}

// describeCall is the refusal of an unconfirmed write: what the operation
// is, and the server's preview of it where there is one.
func describeCall(ctx context.Context, client *kusoclient.Client, method, path, tmpl string, op apiOperation, q url.Values, body []byte) error {
	what := fmt.Sprintf("confirm=true is required: %s %s is %q", method, tmpl, op.Summary)
	if op.Editor != "" {
		what += "; a project editor may do it " + op.Editor
	}
	name, value, ok := strings.Cut(op.DryRun, "=")
	if !ok {
		return errors.New(what + ". Tell the user what it changes and retry with confirm only on their go")
	}
	q.Set(name, value)
	status, resp, err := client.Raw(ctx, method, path+"?"+q.Encode(), body)
	if err != nil {
		return err
	}
	if status >= 300 {
		return client.APIError(status, path, resp)
	}
	return errors.New(what + ". The server's preview (nothing was changed):\n" + clip(string(resp), maxBodyBytes))
}

// apiAnswer is the status line and the body, which may quote application
// output, so it goes inside the fence.
func apiAnswer(method, path string, status int, body []byte) *mcp.CallToolResult {
	sc := map[string]any{"status": status}
	text := fmt.Sprintf("%s %s: %d", method, path, status)
	if status >= 300 {
		env := (&kusoclient.APIError{Status: status, Body: string(body)}).Envelope()
		sc["code"] = env.Code
		if env.RequestID != "" {
			sc["requestId"] = env.RequestID
		}
		text += " " + env.Code
	}
	if len(body) > 0 {
		text += "\n" + wrapUntrusted(clip(string(body), maxBodyBytes))
	}
	return &mcp.CallToolResult{IsError: status >= 300, Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: sc}
}
