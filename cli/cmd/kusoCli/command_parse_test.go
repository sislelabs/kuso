package kusoCli

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The vectors are shared with web/src/lib/command.test.ts, so the dashboard
// and the CLI store the same argv for the same text.
func TestParseCommand(t *testing.T) {
	raw, err := os.ReadFile("testdata/command_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In    string   `json:"in"`
		Want  []string `json:"want"`
		Error bool     `json:"error"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got, err := parseCommand("--cmd", c.In)
		if c.Error {
			if err == nil {
				t.Errorf("parseCommand(%q) = %#v, want an error", c.In, got)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.Want) {
			t.Errorf("parseCommand(%q) = %#v, %v; want %#v", c.In, got, err, c.Want)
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
