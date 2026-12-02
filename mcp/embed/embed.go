// Package embed serves the kuso-mcp tools inside another process (the kuso
// server's own /mcp) instead of the kuso-mcp binary.
package embed

import (
	"context"
	"net/http"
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
	// OnCall, when set, sees each tool call before it runs.
	OnCall func(Call)
}

// Call is one tool call.
type Call struct {
	Tool string
	// Writes: the tool changes something. True for a tool that doesn't exist.
	Writes bool
	// Arguments is the raw JSON the client sent, not validated yet.
	Arguments []byte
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
		tools.Register(s, &config.Config{URL: baseURL, Token: c.Token, ReadOnly: c.ReadOnly, ReadOnlyReason: c.ReadOnlyReason, DeployOnly: c.DeployOnly, Transport: c.Transport})
		if c.OnCall != nil {
			s.AddReceivingMiddleware(onCall(c.OnCall))
		}
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func onCall(f func(Call)) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil {
				f(Call{Tool: p.Name, Writes: !readers()[p.Name], Arguments: p.Arguments})
			}
			return next(ctx, method, req)
		}
	}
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
