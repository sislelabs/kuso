// Package embed serves the kuso-mcp tools inside another process (the kuso
// server's own /mcp) instead of the kuso-mcp binary.
package embed

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
	"github.com/sislelabs/kuso/mcp/internal/tools"
)

// Caller is who one request acts as.
type Caller struct {
	// Token is sent on every API call a tool makes.
	Token string
	// ReadOnly refuses every tool that changes anything.
	ReadOnly bool
	// ReadOnlyReason is said in each refusal (e.g. the token's scope).
	ReadOnlyReason string
	// DeployOnly offers the tools that read and the ones that deploy.
	DeployOnly bool
	// Transport carries those API calls.
	Transport http.RoundTripper
	// OnCall, when set, sees each tool call once it has been answered.
	OnCall func(Call)
}

// Call is one tool call.
type Call struct {
	Tool string
	// Writes: the tool changes something. True for a tool that doesn't exist.
	Writes bool
	// Arguments is the raw JSON the client sent, not validated yet.
	Arguments []byte
	// Failed: the tool refused or failed; Code is its error code, if any.
	Failed bool
	Code   string
}

// Handler serves streamable HTTP, stateless: no session outlives a request,
// so there is none to steal and any replica can answer. caller returns nil
// to refuse a request. baseURL is the URL the tools call and report.
func Handler(version, baseURL string, caller func(*http.Request) *Caller) http.Handler {
	// Every request builds its own server; without the cache it would infer
	// every tool schema again.
	opts := &mcp.ServerOptions{SchemaCache: mcp.NewSchemaCache(), Instructions: tools.Instructions}
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		c := caller(r)
		if c == nil {
			return nil
		}
		s := mcp.NewServer(&mcp.Implementation{Name: "kuso", Version: version}, opts)
		tools.Register(s, &config.Config{URL: baseURL, Token: c.Token, ReadOnly: c.ReadOnly, ReadOnlyReason: c.ReadOnlyReason, DeployOnly: c.DeployOnly, Transport: c.Transport, Stateless: true})
		if c.OnCall != nil {
			s.AddReceivingMiddleware(onCall(c.OnCall))
		}
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func onCall(f func(Call)) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			p, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok || p == nil {
				return next(ctx, method, req)
			}
			c := Call{Tool: p.Name, Writes: writes(p.Name, p.Arguments), Arguments: p.Arguments, Failed: true}
			defer func() { f(c) }()
			res, err := next(ctx, method, req)
			if r, ok := res.(*mcp.CallToolResult); ok && r != nil && err == nil {
				c.Failed = r.IsError
				sc, _ := r.StructuredContent.(map[string]any)
				if c.Failed {
					c.Code, _ = sc["code"].(string)
				}
			}
			return res, err
		}
	}
}

// writes reports whether a call can change something: any tool not
// annotated read-only, except call_api sending a GET.
func writes(tool string, args json.RawMessage) bool {
	if readers()[tool] {
		return false
	}
	if tool == "call_api" {
		var a struct {
			Method string `json:"method"`
		}
		return json.Unmarshal(args, &a) != nil || !strings.EqualFold(strings.TrimSpace(a.Method), http.MethodGet)
	}
	return true
}

// readers are the tools annotated read-only.
var readers = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := mcp.NewServer(&mcp.Implementation{Name: "kuso", Version: "probe"}, nil)
	tools.Register(s, &config.Config{})
	st, ct := mcp.NewInMemoryTransports()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		return out
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "probe", Version: "probe"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return out
	}
	defer func() { _ = sess.Close() }()
	for t, err := range sess.Tools(ctx, nil) {
		if err != nil {
			return out
		}
		if t.Annotations != nil && t.Annotations.ReadOnlyHint {
			out[t.Name] = true
		}
	}
	return out
})
