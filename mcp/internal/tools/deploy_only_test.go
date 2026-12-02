package tools

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// A deploy token is offered the reads and the deploys, nothing else.
func TestDeployOnlySessionListsDeploys(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "t"}, nil)
	Register(server, &config.Config{URL: "http://x", Token: "t", DeployOnly: true})
	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverT, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "t"}, nil).Connect(context.Background(), clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	var writers []string
	for _, tool := range listAllTools(t, sess) {
		if !tool.Annotations.ReadOnlyHint {
			writers = append(writers, tool.Name)
		}
	}
	slices.Sort(writers)
	if got := strings.Join(writers, " "); got != "build call_api deploy_image manage_service rollback" {
		t.Errorf("writers offered: %s", got)
	}
}
