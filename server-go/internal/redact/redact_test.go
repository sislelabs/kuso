package redact

import (
	"slices"
	"testing"
)

func TestArgv(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"sh", "-c", "PGPASSWORD=hunter2 psql -h db"}, []string{"sh", "-c", "PGPASSWORD=" + Mask + " psql -h db"}},
		{[]string{"tool", "--password", "hunter2", "--port", "80"}, []string{"tool", "--password", Mask, "--port", "80"}},
		{[]string{"redis-cli", "-a", "hunter2", "ping"}, []string{"redis-cli", "-a", Mask, "ping"}},
		{[]string{"psql", "postgres://app:hunter2@db/app"}, []string{"psql", "postgres://app:" + Mask + "@db/app"}},
		{[]string{"npm", "run", "migrate"}, []string{"npm", "run", "migrate"}},
	} {
		orig := slices.Clone(c.in)
		if got := Argv(c.in); !slices.Equal(got, c.want) {
			t.Errorf("Argv(%q) = %q, want %q", c.in, got, c.want)
		}
		if !slices.Equal(c.in, orig) {
			t.Errorf("Argv changed its input: %q", c.in)
		}
	}
}
