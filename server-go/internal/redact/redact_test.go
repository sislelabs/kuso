package redact

import (
	"slices"
	"strings"
	"testing"
)

// M is the mask in the wanted output.
var argvCases = []struct{ in, want []string }{
	{[]string{"sh", "-c", "PGPASSWORD=hunter2 psql -h db"}, []string{"sh", "-c", "PGPASSWORD=M psql -h db"}},
	{[]string{"tool", "--password", "hunter2", "--port", "80"}, []string{"tool", "--password", "M", "--port", "80"}},
	{[]string{"redis-cli", "-a", "hunter2", "ping"}, []string{"redis-cli", "-a", "M", "ping"}},
	{[]string{"psql", "postgres://app:hunter2@db/app"}, []string{"psql", "postgres://app:M@db/app"}},
	{[]string{"npm", "run", "migrate"}, []string{"npm", "run", "migrate"}},
	{[]string{"curl", "-H", "Authorization: Bearer hunter2", "https://x/y"}, []string{"curl", "-H", "Authorization: M", "https://x/y"}},
	{[]string{"curl", "-H", "X-Api-Key: hunter2 b", "-H", "Accept: text/html"}, []string{"curl", "-H", "X-Api-Key: M", "-H", "Accept: text/html"}},
	{[]string{"env", "PASSWORD=hunter2 'b;c", "run"}, []string{"env", "PASSWORD=M", "run"}},
	{[]string{"tool", "--password", "hunter2 b", "x y"}, []string{"tool", "--password", "M", "x y"}},
	{[]string{"mysql", "-e", "select 1; select 2", "-phunter2", "-P", "3306"}, []string{"mysql", "-e", "select 1; select 2", "-pM", "-P", "3306"}},
	{[]string{"curl", "https://x/y?id=1&token=hunter2&z=2"}, []string{"curl", "https://x/y?id=1&token=M&z=2"}},
	{[]string{"curl", "-d", `{"user":"a b","password":"hunter2 b","n":1}`}, []string{"curl", "-d", `{"user":"a b","password":"M","n":1}`}},
	{[]string{"git", "clone", "git@github.com:a/b", "https://hunter2@github.com/a/b"}, []string{"git", "clone", "git@github.com:a/b", "https://M@github.com/a/b"}},
	{[]string{"ssh", "host", "tool --password hunter2 --v"}, []string{"ssh", "host", "tool --password M --v"}},
}

var commandCases = map[string]string{
	"PGPASSWORD=hunter2 psql -h db -p 5432":   "PGPASSWORD=M psql -h db -p 5432",
	"tool --api-key=hunter2 --port 80":        "tool --api-key=M --port 80",
	"mysql -u root -phunter2 -P 3306":         "mysql -u root -pM -P 3306",
	"mongodump -u a -p 'hunter2 b' --db x":    "mongodump -u a -p M --db x",
	`curl "https://x?a=1&b=2" -u app:hunter2`: `curl "https://x?a=1&b=2" -u M`,
	"gpg --passphrase hunter2 -d f":           "gpg --passphrase M -d f",

	"curl -H 'Authorization: Bearer hunter2' https://x":   "curl -H 'Authorization: M' https://x",
	`curl -H "X-Api-Key: hunter2" -o f`:                   `curl -H "X-Api-Key: M" -o f`,
	"wget --header='Authorization: Basic hunter2' x":      "wget --header='Authorization: M' x",
	"curl -H 'Cookie: sid=hunter2; b=c' x":                "curl -H 'Cookie: M' x",
	"http GET x Authorization:hunter2":                    "http GET x Authorization:M",
	`sh -c "curl -H 'Authorization: Bearer hunter2' x" y`: `sh -c "curl -H 'Authorization: M' x" y`,
	`sh -c "curl -H \"X-Api-Key: hunter2 b\" x" y`:        `sh -c "curl -H \"X-Api-Key: M\" x" y`,
	`sh -c 'TOKEN=hunter2 run --port 80' y`:               `sh -c 'TOKEN=M run --port 80' y`,
	`sh -c "tool --password hunter2" y 'z'`:               `sh -c "tool --password M" y 'z'`,

	`PASSWORD="hunter2 b" run`:                     "PASSWORD=M run",
	`PASSWORD=x"hunter2 b"'c d' run`:               "PASSWORD=M run",
	`PASSWORD=x\ hunter2 run`:                      "PASSWORD=M run",
	`docker run -e "TOKEN=hunter2 b" img`:          `docker run -e "TOKEN=M" img`,
	`sh -c "PASSWORD='hunter2 b' run"`:             `sh -c "PASSWORD=M run"`,
	`sh -c "PASSWORD=\"hunter2 b\" run"`:           `sh -c "PASSWORD=M run"`,
	`failed: PASSWORD="b hunter2`:                  "failed: PASSWORD=M",
	`curl 'https://x/?token=hunter2&a=b' -v`:       `curl 'https://x/?token=M&a=b' -v`,
	`curl -d '{"api_key": "hunter2 b", "a": 1}' x`: `curl -d '{"api_key": "M", "a": 1}' x`,
	"psql \"host=db password=hunter2 dbname=a\"":   "psql \"host=db password=M dbname=a\"",

	"redis-cli -u redis://:hunter2@host:6379/0":    "redis-cli -u redis://:M@host:6379/0",
	"psql postgres://app:hun@ter2@db/app?x=a@b":    "psql postgres://app:M@db/app?x=a@b",
	"git clone https://ghp_hunter2@github.com/a/b": "git clone https://M@github.com/a/b",

	"npm run migrate -- --to a@b.com":                "npm run migrate -- --to a@b.com",
	"git clone git@github.com:a/b":                   "git clone git@github.com:a/b",
	"git clone ssh://git@github.com/a/b":             "git clone ssh://git@github.com/a/b",
	"git clone https://git@example.com/a/b":          "git clone https://git@example.com/a/b",
	"pg_dump postgres://app@db/app":                  "pg_dump postgres://app@db/app",
	"curl http://localhost:3000/users?email=a@b.com": "curl http://localhost:3000/users?email=a@b.com",
	"curl -H 'Accept: text/html' 'https://x/?a=b&c'": "curl -H 'Accept: text/html' 'https://x/?a=b&c'",
	"mail -s 'it''s done' a@b.com && echo \"ok\"":    "mail -s 'it''s done' a@b.com && echo \"ok\"",
	"secret: not found":                              "secret: not found",
}

func TestCommand(t *testing.T) {
	for in, want := range commandCases {
		want = strings.ReplaceAll(want, "M", Mask)
		if got := Command(in); got != want {
			t.Errorf("Command(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestArgv(t *testing.T) {
	cases := argvCases
	for in, want := range commandCases {
		if strings.HasPrefix(in, "sh -c") || strings.HasPrefix(in, "failed") {
			continue
		}
		cases = append(cases, struct{ in, want []string }{[]string{"sh", "-ec", in}, []string{"sh", "-ec", want}})
	}
	for _, c := range cases {
		want := make([]string, len(c.want))
		for i, a := range c.want {
			want[i] = strings.ReplaceAll(a, "M", Mask)
		}
		orig := slices.Clone(c.in)
		got := Argv(c.in)
		if !slices.Equal(got, want) {
			t.Errorf("Argv(%q)\n got %q\nwant %q", c.in, got, want)
		}
		if !slices.Equal(c.in, orig) {
			t.Errorf("Argv changed its input: %q", c.in)
		}
		if kept, err := KeepArgv(got, orig); err != nil || !slices.Equal(kept, orig) {
			t.Errorf("KeepArgv(redacted %q) = %q, %v", orig, kept, err)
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
