package redact

import (
	"slices"
	"strings"
	"testing"
	"time"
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

	"DB_PASS=hunter2 REDIS_PASS=hunter2 run -v":       "DB_PASS=M REDIS_PASS=M run -v",
	"STRIPE_KEY=hunter2 ENCRYPTION_KEY='hunter2 b' x": "STRIPE_KEY=M ENCRYPTION_KEY=M x",
	"export PRIVATE_KEY=hunter2; run":                 "export PRIVATE_KEY=M run",
	"KEY=hunter2 DB_PWD=hunter2 run":                  "KEY=M DB_PWD=M run",
	"GPG_PASSPHRASE=hunter2 run":                      "GPG_PASSPHRASE=M run",
	"tool --private-key hunter2 --port 80":            "tool --private-key M --port 80",
	"tool --privateKey=hunter2 --port 80":             "tool --privateKey=M --port 80",
	"tool --key hunter2 --port 80":                    "tool --key M --port 80",
	"tool --key=hunter2 --port 80":                    "tool --key=M --port 80",
	"tool --pwd hunter2 --port 80":                    "tool --pwd M --port 80",
	"tool --pwd=hunter2 --port 80":                    "tool --pwd=M --port 80",
	"tool --credentials=hunter2 --port 80":            "tool --credentials=M --port 80",
	"curl 'https://x/?key=hunter2&a=b'":               "curl 'https://x/?key=M&a=b'",
	`curl -d '{"db_pass": "hunter2 b", "key": "id"}'`: `curl -d '{"db_pass": "M", "key": "id"}'`,

	"openssl enc -aes256 -pass pass:hunter2 -in f":   "openssl enc -aes256 -pass pass:M -in f",
	"openssl rsa -passin 'pass:hunter2 b' -in f":     "openssl rsa -passin 'pass:M' -in f",
	"openssl enc -pass env:DB_VAR -in f":             "openssl enc -pass env:DB_VAR -in f",
	"npm set //registry.npmjs.org/:_authToken=hunt2": "npm set //registry.npmjs.org/:_authToken=M",
	"npm set //registry.npmjs.org/:_authToken hunt2": "npm set //registry.npmjs.org/:_authToken M",

	"curl -d x https://hooks.slack.com/services/T0/B0/hunter2 -v": "curl -d x https://hooks.slack.com/services/M -v",
	`curl "https://api.telegram.org/bot12:hunt-er2/send?a=b"`:     `curl "https://api.telegram.org/botM/send?a=b"`,
	"curl https://discord.com/api/webhooks/1/hunter2?wait=true":   "curl https://discord.com/api/webhooks/M?wait=true",

	"PGPASSWORD=$(echo hunter2) psql -h db":            "PGPASSWORD=M psql -h db",
	"PGPASSWORD=$(echo $(echo hunter2) b) psql":        "PGPASSWORD=M psql",
	`PGPASSWORD="$(echo "hunter2 b" c)" psql`:          "PGPASSWORD=M psql",
	"PGPASSWORD=`echo hunter2` psql -h db":             "PGPASSWORD=M psql -h db",
	"PGPASSWORD=${X:-hunter2 b} psql -h db":            "PGPASSWORD=M psql -h db",
	`sh -c 'PGPASSWORD=$(echo "hunter2 b") psql -h' y`: `sh -c 'PGPASSWORD=M psql -h' y`,

	"psql postgres://app:hunter2Pass=@db/app":      "psql postgres://app:M",
	`post {"url":"http://h:80","password":"p@ss"}`: `post {"url":"http://h:M"}`,
	"run http://h:80,PASSWORD=hunt@er2":            "run http://h:M",
	`run "https://h",password:hunt@er2`:            `run "https://h",password:M`,
	"psql postgres://app:42,hunter2@db/app":        "psql postgres://app:M@db/app",
	"psql postgres://app:hunter2;xPass=abc@db/app": "psql postgres://app:M",
	"curl https://ghp,hunt;er2@api.example.com":    "curl https://M@api.example.com",
	"psql postgres://app:a;b&c@db/app":             "psql postgres://app:M@db/app",
	"PASSWORD=$(echo a \\\n\"b c\" d) x":           "PASSWORD=M x",
	"sh -c \"PASSWORD=$(echo a \\\n\"b c\" d) x\"": "sh -c \"PASSWORD=M x\"",
	"psql postgres://app:secret:abc@db/app":        "psql postgres://app:M",
	"openssl x --passin pass:hunter2 -y":           "openssl x --passin pass:M -y",
	"tool --key-pass pass:hunter2":                 "tool --key-pass pass:M",

	"TOKENIZER_SECRET=hunter2 tokenizerPassword=hunter2 x":      "TOKENIZER_SECRET=M tokenizerPassword=M x",
	"tool --tokenizer_secret hunter2 --author_token hunter2":    "tool --tokenizer_secret M --author_token M",
	"docker login -u x -p hunter2 ghcr.io":                      "docker login -u x -p M ghcr.io",
	"docker --config /c login -phunter2":                        "docker --config /c login -pM",
	"echo hunter2 | docker login -u x --password-stdin":         "echo M | docker login -u x --password-stdin",
	`printf '%s' "hunter2 b" | docker login --password-stdin`:   "printf M | docker login --password-stdin",
	`curl -b "session=hunter2; a=b" https://x`:                  "curl -b M https://x",
	"curl --cookie session=hunter2 https://x":                   "curl --cookie M https://x",
	"curl 'https://x/y?sig=hunter2&a=b'":                        "curl 'https://x/y?sig=M&a=b'",
	"curl 'https://x/y?X-Amz-Signature=hunter2'":                "curl 'https://x/y?X-Amz-Signature=M'",
	"open https://x/#access_token=hunter2&a=b":                  "open https://x/#access_token=M&a=b",
	"openssl enc -aes256 -k hunter2 -in f":                      "openssl enc -aes256 -k M -in f",
	"TOKEN_PROD=hunter2 AUTH_HEADER=hunter2 TOKEN2=hunter2 run": "TOKEN_PROD=M AUTH_HEADER=M TOKEN2=M run",
	"aws configure set aws_secret_access_key hunter2":           "aws configure set aws_secret_access_key M",
	"psql -c \"ALTER USER x PASSWORD 'hunter2'\"":               "psql -c \"ALTER USER x PASSWORD M\"",
	"tool --tokenizer-secret hunter2":                           "tool --tokenizer-secret M",

	"docker run -p 80:80 img && docker login ghcr.io":               "docker run -p 80:80 img && docker login ghcr.io",
	"curl -b cookies.txt https://x/?design=a":                       "curl -b cookies.txt https://x/?design=a",
	"make tokenize FILE=x":                                          "make tokenize FILE=x",
	"tokenizers_parallel=false python a.py --author bob":            "tokenizers_parallel=false python a.py --author bob",
	"python manage.py reset_password --user bob":                    "python manage.py reset_password --user bob",
	"echo password reset done":                                      "echo password reset done",
	"app --token-ttl 3600 --auth-mode none auth_timeout=30":         "app --token-ttl 3600 --auth-mode none auth_timeout=30",
	"tool --sort-key=name --sort-key name --keyspace k":             "tool --sort-key=name --sort-key name --keyspace k",
	"tool primary_key=id partitionKey=id --keyspace=k":              "tool primary_key=id partitionKey=id --keyspace=k",
	"KEY_PREFIX=app: PUBLIC_KEY=x STRIPE_KEYS_DIR=/x y":             "KEY_PREFIX=app: PUBLIC_KEY=x STRIPE_KEYS_DIR=/x y",
	"tool bypass=1 --bypass all compass=n --compass n":              "tool bypass=1 --bypass all compass=n --compass n",
	"tool --passthrough x --passthrough=x":                          "tool --passthrough x --passthrough=x",
	"PWD=/app run --out=$(pwd)/x":                                   "PWD=/app run --out=$(pwd)/x",
	"psql -c 'alter table t add primary key (id)'":                  "psql -c 'alter table t add primary key (id)'",
	"redis-cli set key value && echo tests pass now":                "redis-cli set key value && echo tests pass now",
	"curl https://hooks.slack.com https://api.slack.com/services/a": "curl https://hooks.slack.com https://api.slack.com/services/a",
}

func TestCommand(t *testing.T) {
	t.Parallel()
	for in, want := range commandCases {
		want = strings.ReplaceAll(want, "M", Mask)
		if got := Command(in); got != want {
			t.Errorf("Command(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestArgv(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	for in, want := range map[string]string{
		"https://hooks.example.com/run":                       "https://hooks.example.com/run",
		"https://hooks.example.com/run?token=hunter2&x=":      "https://hooks.example.com/run?token=" + Mask + "&x=",
		"https://hooks.example.com/run?hunter2#frag":          "https://hooks.example.com/run?" + Mask + "#frag",
		"https://app:hunt@er2@api.example.com:8443/a@b?k=v":   "https://" + Mask + "@api.example.com:8443/a@b?k=" + Mask,
		"https://hunter2@api.example.com":                     "https://" + Mask + "@api.example.com",
		"http://web.ns.svc.cluster.local:8080/tick?key=a%3Db": "http://web.ns.svc.cluster.local:8080/tick?key=" + Mask,
		"http://bad host/?token=hunter2":                      Mask,
		"https://hooks.slack.com/services/T0/B0/hunter2":      "https://hooks.slack.com/services/" + Mask,
		"https://x.example/cb#access_token=hunter2&a=":        "https://x.example/cb#access_token=" + Mask + "&a=",
		"https://x.example/cb?a=b#token=hunter2":              "https://x.example/cb?a=" + Mask + "#token=" + Mask,
		"https://hooks.zapier.com/hooks/catch/1/hunter2":      "https://hooks.zapier.com/hooks/" + Mask,
		"https://x.webhook.office.com/webhookb2/hunter2@a/b":  "https://x.webhook.office.com/webhookb2/" + Mask,
		"https://hc-ping.com/hunter2/start":                   "https://hc-ping.com/" + Mask,
		"https://api.telegram.org/bot1:hunter2/getMe?a=b":     "https://api.telegram.org/bot" + Mask + "/getMe?a=" + Mask,
		"": "",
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

// Commands and messages come from apps, so no input may take long.
func TestCommand_HostileInput(t *testing.T) {
	t.Parallel()
	for _, in := range []string{`"$(`, "`\"", `$("`, "${'", `PASS="$(`, "//h:80/,"} {
		in = "PASSWORD=" + strings.Repeat(in, 2000) + "@"
		start := time.Now()
		Command(in)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%.20q took %s", in, d)
		}
	}
}

func TestLongInputIsMaskedWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("`\"", maxLen/2) + " PASSWORD=hunter2"
	if got := Command(long); got != Mask {
		t.Errorf("Command: %.40q", got)
	}
	if got := Argv([]string{"sh", "-c", long, "x"}); len(got) != 4 || strings.Contains(strings.Join(got, ""), "hunter2") {
		t.Errorf("Argv: %d arguments, %.80q", len(got), got)
	}
}

// Credentials next to each other must not hide one another.
func TestCommand_NeighboursKeepNoSecret(t *testing.T) {
	t.Parallel()
	parts := []string{
		"postgres://app:hunter2@db/x", "https://hunter2@h", "https://h:80", "http://h:3000/x", "PASSWORD=hunter2", "--password hunter2",
		"PASSWORD=hunt@hunter2", `"password":"hunter2"`, "redis-cli -a hunter2", "https://hooks.slack.com/services/hunter2", "x",
	}
	for _, sep := range []string{" ", ",", ";", "&", `"`, "'", `","`} {
		for _, a := range parts {
			for _, b := range parts {
				in := a + sep + b
				if sep != " " && (strings.HasPrefix(b, "--") || strings.HasPrefix(b, "redis")) {
					continue
				}
				if got := Command(in); strings.Contains(got, "hunter2") {
					t.Errorf("Command(%q) = %q", in, got)
				}
			}
		}
	}
}

func TestHoldsSecret(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"PGPASSWORD=hunter2 psql -h db":                          true,
		"PGPASSWORD=$DB_PASSWORD psql -h db":                     false,
		"PGPASSWORD=\"${DB_PASSWORD}\" tool --token $T":          false,
		"PGPASSWORD=$DB_PASSWORD tool --token hunter2":           true,
		"PGPASSWORD=$X-hunter2 psql":                             true,
		"curl -u app:$PASS -H 'Authorization: Bearer $T' x":      false,
		"curl -H 'Authorization: Bearer hunter2' x":              true,
		"psql postgres://app:${{ db.PASSWORD }}@db/app":          false,
		"PGPASSWORD=" + Mask + " psql":                           false,
		"PGPASSWORD=" + Mask + " psql postgres://a:hunter2@db/x": true,
		"npm run migrate":                                        false,
		"npm run migrate " + strings.Repeat("x", maxLen):         true,
	} {
		if got := HoldsSecret([]string{"sh", "-c", in}); got != want {
			t.Errorf("%.80q: %v", in, got)
		}
	}
	if !HoldsSecret([]string{"migrate", "--password", "hunter2"}) || HoldsSecret([]string{"migrate", "--password", "$PW"}) {
		t.Error("a flag's value in its own argument is judged wrong")
	}
}

func TestKeepArgv(t *testing.T) {
	t.Parallel()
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
