package http

import (
	"strings"
	"testing"
)

// P2: every mounted route says which client reaches it, and the table names
// only mounted routes. The CLI and MCP modules check that the commands and
// tools it names exist (cli/cmd/kusoCli/route_coverage_test.go,
// mcp/internal/tools/route_coverage_test.go).
func TestClientCoverage(t *testing.T) {
	r, _ := fullRouter(t)
	mounted := map[string]bool{}
	for _, rt := range walkRoutes(t, r) {
		key := rt.String()
		mounted[key] = true
		v, ok := clientCoverage[key]
		if !ok {
			t.Errorf("%s has no entry in clientCoverage (client_coverage.go): name the CLI command or MCP tool that reaches it, or say why none does", key)
			continue
		}
		kind, what, _ := strings.Cut(v, ":")
		switch kind {
		case "cli", "mcp", "web-only", "internal", "operator-raw":
		default:
			t.Errorf("%s: unknown kind %q", key, kind)
		}
		if strings.TrimSpace(what) == "" {
			t.Errorf("%s: %q names no command, tool or reason", key, v)
		}
	}
	for key := range clientCoverage {
		if !mounted[key] {
			t.Errorf("clientCoverage lists %s, which is not a route", key)
		}
	}
}
