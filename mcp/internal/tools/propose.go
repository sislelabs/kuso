package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// proposer runs a writing tool's handler with raw arguments.
type proposer func(ctx context.Context, req *mcp.CallToolRequest, args json.RawMessage) (*mcp.CallToolResult, error)

// serverProposers is each server's writing tools by name (*mcp.Server ->
// *sync.Map of name -> proposer). One map per server: each Register has
// its own client.
var serverProposers sync.Map

func proposersOf(server *mcp.Server) *sync.Map {
	m, _ := serverProposers.LoadOrStore(server, &sync.Map{})
	return m.(*sync.Map)
}

// propose calls a writing tool so that a change production refuses becomes
// a change request for a project admin. Instead of a propose argument on
// every writing tool, which would grow every definition a client loads.
func propose(ctx context.Context, server *mcp.Server, req *mcp.CallToolRequest, tool string, args json.RawMessage, reason string) (*mcp.CallToolResult, error) {
	v, ok := proposersOf(server).Load(tool)
	if !ok {
		return nil, fmt.Errorf("%q is not a tool that changes something", tool)
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	ctx, p := kusoclient.WithProposal(ctx, reason)
	res, err := v.(proposer)(ctx, req, args)
	// The change was recorded for an admin, not made: whatever the tool
	// would say about a change it made is not true.
	if m := p.Message(); m != "" {
		return textResult(m), nil
	}
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("no answer")
	}
	return textResult("production did not refuse it, so it was made, not proposed:\n" + resultText(res)), nil
}

func resultText(res *mcp.CallToolResult) string {
	var out string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out += tc.Text
		}
	}
	return out
}
