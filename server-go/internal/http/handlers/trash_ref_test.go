package handlers

import (
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/trash"
)

// S4: `environment delete` prints envgroup/staging, the skill documents
// environment/staging; both must find the whole environment.
func TestMatchBinItem_EnvironmentFindsTheWholeEnvironment(t *testing.T) {
	t.Parallel()
	items := []db.TrashItem{
		{ID: "g", Kind: trash.KindEnvGroup, Name: "staging"},
		{ID: "e", Kind: trash.KindEnvironment, Name: "web-qa"},
		{ID: "s", Kind: trash.KindService, Name: "qa"},
	}
	for _, tc := range []struct{ kind, name, want string }{
		{trash.KindEnvGroup, "staging", "g"},
		{trash.KindEnvironment, "staging", "g"},
		{trash.KindEnvironment, "web-qa", "e"},
		{trash.KindService, "staging", ""},
		{trash.KindEnvironment, "qa", ""},
	} {
		got := ""
		if it := matchBinItem(items, "shop", tc.kind, tc.name); it != nil {
			got = it.ID
		}
		if got != tc.want {
			t.Errorf("%s/%s = %q, want %q", tc.kind, tc.name, got, tc.want)
		}
	}
	// A single environment with the name wins over the alias.
	items = append(items, db.TrashItem{ID: "e2", Kind: trash.KindEnvironment, Name: "staging"})
	if it := matchBinItem(items, "shop", trash.KindEnvironment, "staging"); it == nil || it.ID != "e2" {
		t.Errorf("environment/staging with both binned = %+v, want e2", it)
	}
}
