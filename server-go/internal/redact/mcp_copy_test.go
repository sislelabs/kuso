package redact

import (
	"testing"

	mcpredact "github.com/sislelabs/kuso/mcp/redact"
)

// kuso-mcp carries a copy of the command patterns for its approval prompts.
func TestMCPCopyMatches(t *testing.T) {
	for _, cmd := range []string{
		"PGPASSWORD=hunter2 psql -h db -p 5432", "tool --password hunter2 --port 80", "tool --api-key=hunter2",
		"mysql -u root -phunter2 -P 3306", "mongodump -u a -p 'hunter 2' --db x", "redis-cli -a hunter2 ping",
		"curl -u app:hunter2 https://x", "gpg --passphrase hunter2 -d f", "psql postgres://app:hunter2@db/app", "npm run migrate",
	} {
		if got, want := mcpredact.Command(cmd), Command(cmd); got != want {
			t.Errorf("%q: mcp %q, server %q", cmd, got, want)
		}
	}
}
