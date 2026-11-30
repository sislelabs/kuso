package kusoCli

import (
	"reflect"
	"testing"
)

func TestParseCommand(t *testing.T) {
	sh := func(s string) []string { return []string{"sh", "-c", s} }
	cases := []struct {
		in   string
		want []string
	}{
		{"rails runner Cleanup.run", []string{"rails", "runner", "Cleanup.run"}},
		{`sh -c "echo tick"`, []string{"sh", "-c", "echo tick"}},
		{`sh -c 'a; b | c > d'`, []string{"sh", "-c", "a; b | c > d"}},
		{`sh -c "rm -rf /tmp/*"`, []string{"sh", "-c", "rm -rf /tmp/*"}},
		{`bash -lc "for i in 1 2; do echo $i; done"`, []string{"bash", "-lc", "for i in 1 2; do echo $i; done"}},
		{`./bin "" last`, []string{"./bin", "", "last"}},
		{`rails runner Cleanup.run(1)`, []string{"rails", "runner", "Cleanup.run(1)"}},
		{`curl http://x/?a=1\&b=2`, []string{"curl", "http://x/?a=1&b=2"}},
		{`./notify #ops costs 5$`, []string{"./notify", "#ops", "costs", "5$"}},

		{"cd /app && ./sweep | tee x", sh("cd /app && ./sweep | tee x")},
		{"./a; ./b", sh("./a; ./b")},
		{"echo $HOME > /tmp/x", sh("echo $HOME > /tmp/x")},
		{`echo "$HOME"`, sh(`echo "$HOME"`)},
		{"npx a; b && c", sh("npx a; b && c")},
		{"psql < dump.sql", sh("psql < dump.sql")},
		{"echo `date`", sh("echo `date`")},
		{"echo $(date)", sh("echo $(date)")},
		{"NODE_ENV=test node x.js", sh("NODE_ENV=test node x.js")},
		{"(cd x)", sh("(cd x)")},
		{"./a\n./b", sh("./a\n./b")},
		{"./a &", sh("./a &")},
	}
	for _, c := range cases {
		got, err := parseCommand("--cmd", c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseCommand(%q) = %#v, %v; want %#v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "   ", `sh -c "oops`, `sh -c 'oops`} {
		if got, err := parseCommand("--cmd", in); err == nil {
			t.Errorf("parseCommand(%q) = %#v, want an error", in, got)
		}
	}
}

func TestParseArgvFlag(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{nil, []string{}},
		{[]string{""}, []string{}},
		{[]string{"./worker"}, []string{"./worker"}},
		{[]string{"node,server.js"}, []string{"node", "server.js"}},
		{[]string{"node server.js --list a,b"}, []string{"node", "server.js", "--list", "a,b"}},
		{[]string{"cd x && ./y"}, []string{"sh", "-c", "cd x && ./y"}},
		{[]string{"sh", "-c", "echo a,b && c"}, []string{"sh", "-c", "echo a,b && c"}},
		{[]string{"node", ""}, []string{"node", ""}},
	}
	for _, c := range cases {
		got, err := parseArgvFlag("--command", c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseArgvFlag(%#v) = %#v, %v; want %#v", c.in, got, err, c.want)
		}
	}
}

func TestReplicaFlagsRefuseZero(t *testing.T) {
	for _, v := range []int{0, -1} {
		if checkReplicasFlag("replicas", v) == nil || checkReplicasFlag("max-replicas", v) == nil {
			t.Errorf("%d replicas must be refused", v)
		}
	}
	if checkReplicasFlag("replicas", 1) != nil || checkReplicasFlag("scale-up-pods", 0) != nil {
		t.Error("only replica counts below 1 are refused")
	}
}

func TestSplitImageFlags(t *testing.T) {
	for _, c := range []struct {
		repo, tag, wantRepo, wantTag string
		err                          bool
	}{
		{"traefik/whoami:v1", "", "traefik/whoami", "v1", false},
		{"localhost:5000/app", "", "localhost:5000/app", "", false},
		{"localhost:5000/app:v2", "v2", "localhost:5000/app", "v2", false},
		{"traefik/whoami:v1", "v2", "", "", true},
		{"app@sha256:abc", "", "app@sha256:abc", "", false},
		{"app", "v1", "app", "v1", false},
	} {
		repo, tag := c.repo, c.tag
		err := splitImageFlags(&repo, &tag)
		if (err != nil) != c.err || err == nil && (repo != c.wantRepo || tag != c.wantTag) {
			t.Errorf("%s + %q = %s, %q, %v", c.repo, c.tag, repo, tag, err)
		}
	}
}

func TestEnvShortName(t *testing.T) {
	for _, c := range [][4]string{
		{"shop-web-production", "shop-web", "production", "production"},
		{"shop-web-staging", "shop-web", "custom", "staging"},
		{"shop-web-pr-4", "shop-web", "preview", "pr-4"},
		{"odd", "shop-web", "custom", "custom"},
	} {
		if got := envShortName(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("envShortName(%v) = %q", c[:3], got)
		}
	}
}
