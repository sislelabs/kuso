package deps

import (
	"encoding/json"
	"reflect"
	"testing"
)

var (
	nonMajor          = []any{"minor", "patch", "pin", "digest"}
	automergeNonMajor = []any{"minor", "patch", "pin", "digest", "lockFileMaintenance"}
)

func renderConfig(t *testing.T, r Run) map[string]any {
	t.Helper()
	raw, err := RenovateConfig(r, "kuso-bot <bot@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, raw)
	}
	return cfg
}

func TestRenovateConfig(t *testing.T) {
	t.Parallel()
	cfg := renderConfig(t, Run{InstallationID: 1, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "off"}}})

	want := map[string]any{
		"onboarding":             false,
		"requireConfig":          "optional",
		"platformCommit":         "enabled",
		"schedule":               []any{"* * * * 1"},
		"timezone":               "UTC",
		"automergeSchedule":      []any{"at any time"},
		"rebaseWhen":             "behind-base-branch",
		"platformAutomerge":      false,
		"repositories":           []any{"o/r"},
		"gitAuthor":              "kuso-bot <bot@example.com>",
		"github-actions":         map[string]any{"enabled": false},
		"constraints":            map[string]any{"npm": "<12"},
		"lockFileMaintenance":    map[string]any{"enabled": true, "schedule": []any{"* * * * 1"}},
		"osvVulnerabilityAlerts": true,
	}
	for k, v := range want {
		if !reflect.DeepEqual(cfg[k], v) {
			t.Errorf("%s = %#v, want %#v", k, cfg[k], v)
		}
	}
	if _, ok := cfg["ignoreTests"]; ok {
		t.Error("ignoreTests must be absent")
	}
	if _, ok := cfg["enabledManagers"]; ok {
		t.Error("enabledManagers must be absent")
	}

	rules, _ := cfg["packageRules"].([]any)
	var grouped, majorLabelled bool
	for _, r := range rules {
		m := r.(map[string]any)
		if _, ok := m["automerge"]; ok {
			t.Errorf("global packageRules must not set automerge: %v", m)
		}
		if m["groupName"] == "all non-major dependencies" && reflect.DeepEqual(m["matchUpdateTypes"], nonMajor) {
			grouped = true
		}
		// kuso deps list reads majors off this label; Renovate's default
		// major titles ("Update X to v4") don't say so.
		if reflect.DeepEqual(m["matchUpdateTypes"], []any{"major"}) && reflect.DeepEqual(m["addLabels"], []any{"major"}) {
			majorLabelled = true
		}
	}
	if !grouped {
		t.Errorf("missing non-major group rule in %v", rules)
	}
	if !majorLabelled {
		t.Errorf("missing major label rule in %v", rules)
	}
}

func TestRenovateConfigPerRepo(t *testing.T) {
	cfg := renderConfig(t, Run{InstallationID: 1, Repos: []RepoPolicy{
		{Owner: "o", Repo: "off", Automerge: "off"},
		{Owner: "o", Repo: "offignore", Automerge: "off", IgnorePaths: []string{"apps/api/**"}},
		{Owner: "o", Repo: "minor", Automerge: "minor"},
		{Owner: "o", Repo: "all", Automerge: "all"},
	}})
	repos := cfg["repositories"].([]any)
	if len(repos) != 4 {
		t.Fatalf("repositories = %v", repos)
	}
	if repos[0] != "o/off" {
		t.Errorf("repo with no overrides should be a plain string, got %#v", repos[0])
	}

	offIgnore := repos[1].(map[string]any)
	if offIgnore["repository"] != "o/offignore" || !reflect.DeepEqual(offIgnore["ignorePaths"], []any{"apps/api/**"}) {
		t.Errorf("offignore = %#v", offIgnore)
	}
	if _, ok := offIgnore["packageRules"]; ok {
		t.Errorf("off repo must carry no automerge rules: %#v", offIgnore)
	}

	minor := repos[2].(map[string]any)
	if minor["repository"] != "o/minor" {
		t.Errorf("minor = %#v", minor)
	}
	if _, ok := minor["ignorePaths"]; ok {
		t.Errorf("minor has no ignorePaths, got %#v", minor)
	}
	assertAutomerge(t, minor, false)

	all := repos[3].(map[string]any)
	if all["repository"] != "o/all" {
		t.Errorf("all = %#v", all)
	}
	assertAutomerge(t, all, true)
}

func assertAutomerge(t *testing.T, repo map[string]any, wantMajor bool) {
	t.Helper()
	var gotNonMajor, gotMajor bool
	for _, r := range repo["packageRules"].([]any) {
		m := r.(map[string]any)
		if m["automerge"] != true {
			continue
		}
		switch {
		case reflect.DeepEqual(m["matchUpdateTypes"], automergeNonMajor):
			gotNonMajor = true
		case reflect.DeepEqual(m["matchUpdateTypes"], []any{"major"}):
			gotMajor = true
		default:
			t.Errorf("unexpected automerge rule %v", m)
		}
	}
	if !gotNonMajor || gotMajor != wantMajor {
		t.Errorf("%v: nonMajor=%v major=%v, want major=%v", repo["repository"], gotNonMajor, gotMajor, wantMajor)
	}
}

func TestRenovateConfigLabels(t *testing.T) {
	t.Parallel()
	cfg := renderConfig(t, Run{InstallationID: 1, Repos: []RepoPolicy{
		{Owner: "o", Repo: "labelled", Automerge: "off", Labels: []string{"preview"}},
	}})
	repo := cfg["repositories"].([]any)[0].(map[string]any)
	if repo["repository"] != "o/labelled" || !reflect.DeepEqual(repo["labels"], []any{"preview"}) {
		t.Errorf("labelled = %#v", repo)
	}
}
