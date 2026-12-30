package coolify

import "testing"

// Production and staging of one Coolify project were imported into one
// kuso project, where staging's app mounted production's database.
func TestPlaceEnvironments_KeepsEnvironmentsApart(t *testing.T) {
	item := func(project, env, name string) Item { return Item{ProjectName: project, EnvName: env, Name: name} }
	placed, moves := PlaceEnvironments([]Item{
		item("shop", "production", "web"), item("shop", "staging", "web"), item("shop", "staging", "pgstg"),
		item("blog", "main", "site"),
		item("api", "dev", "a"), item("api", "qa", "b"),
		item("shop (staging)", "production", "taken"),
		item("", "", "unmapped"),
	})
	want := []string{"shop", "shop (staging) environment", "shop (staging) environment", "blog", "api (dev)", "api (qa)", "shop (staging)", ""}
	for i, it := range placed {
		if it.ProjectName != want[i] {
			t.Errorf("%s of %q: project %q, want %q", it.Name, it.EnvName, it.ProjectName, want[i])
		}
	}
	if len(moves) != 3 || moves[0].Project != "shop" || moves[0].Env != "staging" || moves[0].Count != 2 {
		t.Errorf("moves = %+v", moves)
	}
}
