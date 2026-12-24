package coolify

import (
	"strings"
	"testing"
)

func TestClassifyApplication_NothingToBuildFrom(t *testing.T) {
	for name, c := range map[string]struct {
		app  Application
		want string
	}{
		"git app":              {Application{BuildPack: "nixpacks", GitRepository: "acme/api"}, "migrate"},
		"pasted Dockerfile":    {Application{BuildPack: "dockerfile", GitRepository: "coollabsio/coolify", Dockerfile: "FROM nginx"}, "flag"},
		"pasted, with a repo":  {Application{BuildPack: "dockerfile", GitRepository: "acme/shop", Dockerfile: "FROM nginx"}, "flag"},
		"placeholder repo":     {Application{BuildPack: "dockerfile", GitRepository: "https://github.com/coollabsio/coolify.git"}, "flag"},
		"image app":            {Application{BuildPack: "dockerimage", GitRepository: "coollabsio/coolify", DockerRegistryImageName: "nginx", DockerRegistryImageTag: "1.27"}, "migrate"},
		"image without a name": {Application{BuildPack: "dockerimage"}, "flag"},
		"image digest":         {Application{BuildPack: "dockerimage", DockerRegistryImageName: "acme/x", DockerRegistryImageTag: "sha256-" + strings.Repeat("a", 64)}, "flag"},
	} {
		if v := ClassifyApplication(c.app); v.Action != c.want {
			t.Errorf("%s: %s (%s), want %s", name, v.Action, v.Reason, c.want)
		}
	}
}

func TestPlaceholderRepoNamesNothing(t *testing.T) {
	img := &Application{UUID: "b", BuildPack: "dockerimage", GitRepository: "coollabsio/coolify", DockerRegistryImageName: "ghcr.io/umami-software/umami"}
	git := &Application{UUID: "a", BuildPack: "nixpacks", GitRepository: "acme/api", GitBranch: "main"}
	if got := ServiceSlugFromApp(img); got != "umami" {
		t.Errorf("image app slug = %q, want umami", got)
	}
	if url, _ := DefaultRepo([]Item{{App: img}, {App: git}}); url != "https://github.com/acme/api" {
		t.Errorf("default repo = %q, want the git app's", url)
	}
	if url, _ := DefaultRepo([]Item{{App: img}}); url != "" {
		t.Errorf("default repo = %q, want none", url)
	}
}

func TestSameSource(t *testing.T) {
	const repo = "https://github.com/acme/api"
	for _, root := range []string{"", ".", "/", "./"} {
		if !SameSource(repo, root, "https://GitHub.com/acme/api.git", "") {
			t.Errorf("path %q is the repo root", root)
		}
	}
	if !SameSource(repo, "apps/web", repo, "/apps/web/") || SameSource(repo, "apps/web", repo, ".") || SameSource(repo, "", repo+"2", "") {
		t.Error("paths or repos compared wrong")
	}
}

func TestPlanEnv(t *testing.T) {
	pg := &Database{UUID: "pguuid", Name: "main", DatabaseType: "standalone-postgresql", InternalDBURL: "postgres://postgres:pw@pguuid:5432/app", ExternalDBURL: "postgres://postgres:pw@203.0.113.9:5433/app"}
	rd := &Database{UUID: "rduuid", Name: "cache", DatabaseType: "standalone-redis", InternalDBURL: "redis://default:pw@rduuid:6379/0"}
	other := &Database{UUID: "otheruuid", Name: "other", DatabaseType: "standalone-postgresql"}
	hosts := NewHosts([]Item{{Database: pg}, {Database: rd}, {Database: other}, {App: &Application{UUID: "appuuid"}, Name: "api"}},
		map[*Database]string{pg: "main", rd: "cache"})
	for value, want := range map[string]struct{ ref, note string }{
		"postgres://postgres:pw@pguuid:5432/app":                {"${{ main.DATABASE_URL }}", "starts empty"},
		"redis://default:pw@rduuid:6379/0":                      {"${{ cache.REDIS_URL }}", "starts empty"},
		"redis://default:pw@rduuid:6379/1":                      {"", "addon `cache`"},
		"postgres://postgres:pw@pguuid:5432/billing":            {"", "addon `main`"},
		"postgresql+asyncpg://postgres:pw@pguuid:5432/app":      {"", "addon `main`"},
		"postgres://postgres:pw@pguuid:5432/app?pgbouncer=true": {"", "addon `main`"},
		"postgres://postgres:pw@203.0.113.9:5433/app":           {"${{ main.DATABASE_URL }}", "starts empty"},
		"postgres://u:p@203.0.113.9:54331/app":                  {"", ""},
		"pguuid":                                                {"", "addon `main`"},
		"postgres://u:p@otheruuid:5432/x":                       {"", "not imported"},
		"http://appuuid:3000":                                   {"", "Coolify application"},
		"https://example.com/appuuid2":                          {"", ""},
		"info":                                                  {"", ""},
	} {
		got := PlanEnv([]EnvVar{{Key: "V", Value: value}}, hosts)[0]
		wantValue := value
		if want.ref != "" {
			wantValue = want.ref
		}
		if got.Value != wantValue || (got.Addon != "") != (want.ref != "") || !strings.Contains(got.Note, want.note) || (want.note == "") != (got.Note == "") {
			t.Errorf("%s → %+v, want %q with a note about %q", value, got, wantValue, want.note)
		}
	}
}
