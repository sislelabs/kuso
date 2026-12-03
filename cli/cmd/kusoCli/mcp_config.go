package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const mcpTokenVar = "KUSO_MCP_TOKEN"

var (
	mcpConfigClient   string
	mcpConfigReadOnly bool
)

var mcpConfigCmd = &cobra.Command{
	Use:   "config",
	Short: "Print the client config for this instance's own MCP endpoint",
	Long: `The instance serves the MCP tools itself at <instance>/mcp, so a client needs
no local binary, only a URL and an API token. The token is read from the
environment variable ` + mcpTokenVar + `; this command never prints one.

What the tools may do follows the token: a read token only reads, and so
does a full token not limited to any project (kuso token create --access
full without --project). A deploy or full token limited to projects or
environments can change things there.`,
	Example: `  kuso mcp config
  kuso mcp config --client cursor
  kuso mcp config --client json --read-only`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		url := strings.TrimRight(resolveAPIURL(), "/")
		if url == "" {
			return fmt.Errorf("no instance configured; run 'kuso login' first, or set KUSO_URL")
		}
		out, err := mcpConfigText(mcpConfigClient, url, mcpConfigReadOnly)
		if err != nil {
			return err
		}
		if warn := probeMCP(url); warn != "" {
			fmt.Fprintln(os.Stderr, "warning: "+warn)
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), out)
		return err
	},
}

type mcpClientEntry struct {
	Type    string            `json:"type,omitempty"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

func mcpConfigText(client, base string, readOnly bool) (string, error) {
	endpoint := base + "/mcp"
	if readOnly {
		endpoint += "?readonly=1"
	}
	entry := func(e mcpClientEntry) string {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"mcpServers": map[string]any{"kuso": e}})
		return b.String()
	}
	claude := fmt.Sprintf("claude mcp add --transport http kuso %s --header \"Authorization: Bearer $%s\"\n", shellQuoteMCP(endpoint), mcpTokenVar)
	claudeJSON := entry(mcpClientEntry{Type: "http", URL: endpoint, Headers: map[string]string{"Authorization": "Bearer ${" + mcpTokenVar + "}"}})
	cursor := entry(mcpClientEntry{URL: endpoint, Headers: map[string]string{"Authorization": "Bearer ${env:" + mcpTokenVar + "}"}})
	switch client {
	case "claude":
		return claude, nil
	case "json":
		return claudeJSON, nil
	case "cursor":
		return cursor, nil
	case "":
		return "# 1. A token for the agent. It only reads; add --access deploy --project <name> to let it ship.\n" +
			"kuso token create --name mcp --access read\n" +
			"export " + mcpTokenVar + "=<the token>\n\n" +
			"# 2. Claude Code\n" + claude +
			"\n# or .mcp.json in the repo\n" + claudeJSON +
			"\n# Cursor: ~/.cursor/mcp.json\n" + cursor, nil
	}
	return "", fmt.Errorf("unknown --client %q: use claude, cursor or json", client)
}

func shellQuoteMCP(s string) string {
	if strings.ContainsAny(s, "?&*") {
		return "'" + s + "'"
	}
	return s
}

// probeMCP says why an instance may not answer at /mcp, "" when it does: a
// server that has the endpoint asks for a token.
func probeMCP(base string) string {
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post(base+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		return "could not reach " + base + "/mcp: " + err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusUnauthorized {
		return fmt.Sprintf("%s/mcp answered HTTP %d: the server may predate the endpoint or have it switched off (KUSO_MCP_HTTP=off); 'kuso mcp' over stdio works either way", base, resp.StatusCode)
	}
	return ""
}

// mcpAtTerminal reports whether a person, not an MCP client, started kuso
// mcp: a client always talks over pipes.
func mcpAtTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func init() {
	mcpCmd.AddCommand(mcpConfigCmd)
	mcpConfigCmd.Flags().StringVar(&mcpConfigClient, "client", "", "only this client's config: claude, cursor or json")
	mcpConfigCmd.Flags().BoolVar(&mcpConfigReadOnly, "read-only", false, "refuse every tool that changes anything, whatever the token allows")
	_ = mcpConfigCmd.RegisterFlagCompletionFunc("client", cobra.FixedCompletions([]string{"claude", "cursor", "json"}, cobra.ShellCompDirectiveNoFileComp))
}
