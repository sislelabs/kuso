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

func TestURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://hooks.example.com/run":                       "https://hooks.example.com/run",
		"https://hooks.example.com/run?token=hunter2&x=":      "https://hooks.example.com/run?token=" + Mask + "&x=",
		"https://hooks.example.com/run?hunter2#frag":          "https://hooks.example.com/run?" + Mask + "#frag",
		"https://app:hunt@er2@api.example.com:8443/a@b?k=v":   "https://" + Mask + "@api.example.com:8443/a@b?k=" + Mask,
		"https://hunter2@api.example.com":                     "https://" + Mask + "@api.example.com",
		"http://web.ns.svc.cluster.local:8080/tick?key=a%3Db": "http://web.ns.svc.cluster.local:8080/tick?key=" + Mask,
		"http://bad host/?token=hunter2":                      Mask,
		"":                                                    "",
	} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
		if kept, err := KeepURL(URL(in), in); err != nil || kept != in {
			t.Errorf("KeepURL(redacted %q) = %q, %v", in, kept, err)
		}
	}
	if _, err := KeepURL("https://evil.example/?token="+Mask, "https://hooks.example.com/?token=hunter2"); err == nil {
		t.Error("a mask on another address was accepted")
	}
}

func TestKeepArgv(t *testing.T) {
	stored := []string{"tool", "--password", "hunter2"}
	if got, err := KeepArgv(Argv(stored), stored); err != nil || !slices.Equal(got, stored) {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := KeepArgv([]string{"other"}, stored); err != nil || got[0] != "other" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := KeepArgv([]string{"tool", "--password", Mask, "-v"}, stored); err == nil {
		t.Error("an edited command holding the mask was accepted")
	}
}
