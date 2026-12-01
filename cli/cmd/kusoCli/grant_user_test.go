package kusoCli

import (
	"reflect"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestResolveGrantUser(t *testing.T) {
	users := []grantUserSummary{
		{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Username: "alice", Email: "Alice@Example.com"},
		{ID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Username: "bob", Email: "bob@example.com"},
	}
	for ref, want := range map[string]string{
		"alice":             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"alice@example.com": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"bob":               "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	} {
		got, err := resolveGrantUser(ref, users)
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", ref, got, err, want)
		}
	}
	if _, err := resolveGrantUser("carol", users); err == nil {
		t.Error("unknown user should error")
	}
}

func TestIsHexUserID(t *testing.T) {
	if !isHexUserID("3f2a9c0e8b7d4e1fa6c5b4d3e2f1a0b9") {
		t.Error("32-hex id should be detected")
	}
	for _, s := range []string{"alice", "u_abc", "3F2A9C0E8B7D4E1FA6C5B4D3E2F1A0B9x", "3f2a9c0e8b7d4e1fa6c5b4d3e2f1a0bz"} {
		if isHexUserID(s) {
			t.Errorf("%q should not be an id", s)
		}
	}
}

func TestParseInviteProjects(t *testing.T) {
	got, err := parseInviteProjects([]string{"shop", "blog:viewer", "api:editor@staging,qa", "x@qa"})
	if err != nil {
		t.Fatal(err)
	}
	want := []kusoApi.InviteProject{
		{Project: "shop"}, {Project: "blog", Role: "viewer"},
		{Project: "api", Role: "editor", Environments: []string{"staging", "qa"}},
		{Project: "x", Environments: []string{"qa"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if _, err := parseInviteProjects([]string{"shop:owner@qa"}); err == nil {
		t.Error("unknown role accepted")
	}
}

// An older server answers without the limit it didn't store.
func TestCheckInviteLimits(t *testing.T) {
	asked := []kusoApi.InviteProject{{Project: "shop", Environments: []string{"qa"}}, {Project: "blog"}}
	project := func(name string, envs ...any) map[string]any {
		return map[string]any{"project": name, "environments": envs}
	}
	if err := checkInviteLimits(asked, map[string]any{"projects": []any{project("shop", "qa"), project("blog")}}); err != nil {
		t.Error(err)
	}
	if err := checkInviteLimits(asked, map[string]any{"projects": []any{project("shop"), project("blog")}}); err == nil {
		t.Error("an ignored limit went unnoticed")
	}
}
