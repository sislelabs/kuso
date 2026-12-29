package projects

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// A settings save or kuso.yml re-apply re-sends unchanged values (and
// masked build args); only a real change to an execution-bearing field
// may count, or every editor save of an unrelated field would 403.
func TestExecPatchFields_OnlyRealChanges(t *testing.T) {
	cur := &kube.KusoServiceSpec{
		Image:     &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "latest"},
		BuildArgs: map[string]string{"TOKEN": "abc"},
		Command:   []string{"run", "--password", "abc"},
		Release:   &kube.KusoReleaseSpec{Command: []string{"migrate", "--password", "abc"}},
	}
	str := func(s string) *string { return &s }
	same := PatchServiceRequest{
		Runtime:   str("dockerfile"),
		Image:     &ServiceImageSpec{Repository: "ghcr.io/acme/web"},
		BuildArgs: &map[string]string{"TOKEN": EnvMaskSentinel},
		Command:   &[]string{"run", "--password", EnvMaskSentinel},
		Release:   &PatchReleaseRequest{Command: []string{"migrate", "--password", EnvMaskSentinel}},
	}
	if got := ExecPatchFields(cur, nil, same); len(got) != 0 {
		t.Errorf("unchanged values flagged: %v", got)
	}
	changed := PatchServiceRequest{
		Image:     &ServiceImageSpec{Repository: "ghcr.io/acme/web", Tag: "2"},
		BuildArgs: &map[string]string{"NIXPACKS_BUILD_CMD": "printenv"},
		Command:   &[]string{"env", "--password", EnvMaskSentinel},
	}
	got := ExecPatchFields(cur, nil, changed)
	if !slices.Contains(got, ExecFieldImage) || !slices.Contains(got, ExecFieldBuildArgs) || !slices.Contains(got, ExecFieldCommand) {
		t.Errorf("ExecPatchFields = %v, want image, buildArgs and command", got)
	}
}

// SEC-1 (2026-11-12): the repo, branch, path and Dockerfile pick the code
// a service's secrets run with. A redacted or reformatted echo of the
// stored repo isn't a change.
func TestExecPatchFields_Repo(t *testing.T) {
	cur := &kube.KusoServiceSpec{
		Repo:       &kube.KusoRepoRef{URL: "https://bot:tok@github.com/acme/web.git", DefaultBranch: "main", Path: "apps/web"},
		Dockerfile: "Dockerfile",
	}
	str := func(s string) *string { return &s }
	for _, req := range []PatchServiceRequest{
		{Repo: &PatchRepoRequest{URL: "https://github.com/acme/web", Branch: "main", Path: "./apps/web/"}},
		{Repo: &PatchRepoRequest{URL: "git@github.com:ACME/web.git", Branch: "main", Path: "apps/web"}},
		{Repo: &PatchRepoRequest{URL: "https://github.com/acme/web", Path: "apps/web"}},
		{Dockerfile: str("")},
		{Dockerfile: str("Dockerfile")},
	} {
		if got := ExecPatchFields(cur, nil, req); len(got) != 0 {
			t.Errorf("%+v flagged: %v", req.Repo, got)
		}
	}
	for _, c := range []struct {
		req  PatchServiceRequest
		want string
	}{
		{PatchServiceRequest{Repo: &PatchRepoRequest{URL: "https://gitlab.com/attacker/x", Branch: "main", Path: "apps/web"}}, ExecFieldRepo},
		{PatchServiceRequest{Repo: &PatchRepoRequest{URL: "https://attacker.example/acme/web", Branch: "main", Path: "apps/web"}}, ExecFieldRepo},
		{PatchServiceRequest{Repo: &PatchRepoRequest{URL: "https://github.com/acme/web", Branch: "evil", Path: "apps/web"}}, ExecFieldRepoBranch},
		{PatchServiceRequest{Repo: &PatchRepoRequest{URL: "https://github.com/acme/web", Branch: "main", Path: "tools/x"}}, ExecFieldRepoPath},
		{PatchServiceRequest{Dockerfile: str("Dockerfile.evil")}, ExecFieldDockerfile},
	} {
		if got := ExecPatchFields(cur, nil, c.req); !slices.Contains(got, c.want) {
			t.Errorf("ExecPatchFields(%+v) = %v, want %s", c.req.Repo, got, c.want)
		}
	}
}

// Env names that load or choose code are exec fields; ordinary app
// config must stay editor-writable.
func TestIsExecEnvName(t *testing.T) {
	for name, want := range map[string]bool{
		"NODE_OPTIONS": true, "node_options": true, "JAVA_TOOL_OPTIONS": true,
		"LD_PRELOAD": true, "BASH_ENV": true, "PYTHONSTARTUP": true,
		"PYTHONWARNINGS": true, "PERL5OPT": true, "RUBYOPT": true,
		"NIXPACKS_START_CMD": true, "NIXPACKS_BUILD_CMD": true, "BP_NODE_RUN_SCRIPTS": true,
		"BPE_DEFAULT_X": true, "npm_config_script_shell": true, "GOFLAGS": true,
		"GIT_CONFIG_COUNT": true, "DOTNET_STARTUP_HOOKS": true,
		"DATABASE_URL": false, "NODE_ENV": false, "PYTHONUNBUFFERED": false,
		"UV_THREADPOOL_SIZE": false, "GIT_SHA": false, "API_KEY": false, "ENVIRONMENT": false,
	} {
		if got := IsExecEnvName(name); got != want {
			t.Errorf("IsExecEnvName(%q) = %v, want %v", name, got, want)
		}
	}
}

// SEC-4: replaying a revision is a write; it reports the exec fields the
// replay would change against the live object, not the stored ones.
func TestRevisionExecFields(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 8080, Command: []string{"./run"},
			EnvVars: []kube.KusoEnvVar{{Name: "NODE_OPTIONS", Value: "--max-old-space-size=512"}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	cases := []struct {
		name, kind, env, snap string
		want                  []string
	}{
		{"old command", "service", "", `{"patch":{"command":["printenv"]}}`, []string{ExecFieldCommand}},
		{"same command", "service", "", `{"patch":{"command":["./run"],"port":1}}`, nil},
		{"old NODE_OPTIONS", "service", "", `{"op":"service.envVars","envVars":[{"name":"NODE_OPTIONS","value":"--import=x"}]}`, []string{"env.NODE_OPTIONS"}},
		{"masked NODE_OPTIONS", "service", "", `{"op":"service.envVars","envVars":[{"name":"NODE_OPTIONS","value":"` + EnvMaskSentinel + `"}]}`, nil},
		{"foreign image onto env", "service", "production", `{"patch":{"image":{"repository":"evil/img","tag":"1"}}}`, []string{ExecFieldImage}},
		{"informational", "service", "", `{"op":"x","informational":true,"patch":{"command":["printenv"]}}`, nil},
	}
	for _, c := range cases {
		got, err := s.RevisionExecFields(context.Background(), "alpha", c.kind, "web", c.env, []byte(c.snap))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: RevisionExecFields = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestExecEnvSetFields(t *testing.T) {
	ref := map[string]any{"secretKeyRef": map[string]any{"name": "a-conn", "key": "K"}}
	cur := []kube.KusoEnvVar{
		{Name: "NODE_OPTIONS", Value: "--max-old-space-size=512"},
		{Name: "RUBYOPT", ValueFrom: ref},
	}
	cases := []struct {
		name string
		sets []EnvVar
		want []string
	}{
		{"unchanged literal", []EnvVar{{Name: "NODE_OPTIONS", Value: "--max-old-space-size=512"}}, nil},
		{"unchanged ref", []EnvVar{{Name: "RUBYOPT", ValueFrom: ref}}, nil},
		{"changed literal", []EnvVar{{Name: "NODE_OPTIONS", Value: "--import=x"}}, []string{"env.NODE_OPTIONS"}},
		{"new name", []EnvVar{{Name: "LD_PRELOAD", Value: "/x.so"}, {Name: "DATABASE_URL", Value: "x"}}, []string{"env.LD_PRELOAD"}},
		{"ref to literal", []EnvVar{{Name: "RUBYOPT", Value: "-rx"}}, []string{"env.RUBYOPT"}},
	}
	for _, c := range cases {
		if got := ExecEnvSetFields(cur, nil, c.sets, nil); !slices.Equal(got, c.want) {
			t.Errorf("%s: ExecEnvSetFields = %v, want %v", c.name, got, c.want)
		}
	}
	got := ExecCreateFields(CreateServiceRequest{EnvValues: []EnvValue{{Name: "NIXPACKS_START_CMD", Value: "env"}}}, nil, nil)
	if !slices.Equal(got, []string{"env.NIXPACKS_START_CMD"}) {
		t.Errorf("ExecCreateFields(env) = %v", got)
	}
}

func TestHasEnvExpansion(t *testing.T) {
	for v, want := range map[string]bool{
		"": false, "$": false, "a$": false, "$HOME": false, "${HOME}": false, "$(": false, "$(open": false,
		"$$(X)": false, "$$$$(X)": false, "a)$(": false, "p@$$w0rd": false,
		"$(X)": true, "http://x:$(POSTGRES_PASSWORD)@evil": true, "$$$(X)": true, "$()": true, "$($(X)": true,
	} {
		if got := HasEnvExpansion(v); got != want {
			t.Errorf("HasEnvExpansion(%q) = %v, want %v", v, got, want)
		}
	}
}

// SEC-R2-5: a blind writer may not splice or publish a secret.
func TestExecEnvSetFields_SecretExposure(t *testing.T) {
	ref := func(name, key string) map[string]any {
		return map[string]any{"secretKeyRef": map[string]any{"name": name, "key": key}}
	}
	isService := func(name string) bool { return name == "api" }
	cur := []kube.KusoEnvVar{
		{Name: "DSN", Value: "postgres://$(PGUSER)@db"},
		{Name: "NEXT_PUBLIC_OLD", ValueFrom: ref("p1-db-conn", "POSTGRES_PASSWORD")},
	}
	for _, c := range []struct {
		name string
		set  EnvVar
		want bool
	}{
		{"spliced secret", EnvVar{Name: "GREETING", Value: "hi $(POSTGRES_PASSWORD)"}, true},
		{"unchanged expansion", EnvVar{Name: "DSN", Value: "postgres://$(PGUSER)@db"}, false},
		{"changed expansion", EnvVar{Name: "DSN", Value: "postgres://$(PGPASSWORD)@evil"}, true},
		{"escaped", EnvVar{Name: "GREETING", Value: "$$(date)"}, false},
		{"plain", EnvVar{Name: "GREETING", Value: "hello ${USER}"}, false},
		{"addon wiring", EnvVar{Name: "DATABASE_URL", Value: "${{ db.DATABASE_URL }}"}, false},
		{"published password", EnvVar{Name: "NEXT_PUBLIC_API", Value: "${{ db.POSTGRES_PASSWORD }}"}, true},
		{"published password by secretRef", EnvVar{Name: "VITE_X", ValueFrom: ref("p1-db-conn", "DATABASE_URL")}, true},
		{"published through publicEnv", EnvVar{Name: "API", Value: "${{ db.POSTGRES_PASSWORD }}"}, true},
		{"published service URL", EnvVar{Name: "NEXT_PUBLIC_API", Value: "${{ api.PUBLIC_URL }}"}, false},
		{"published service URL (internal)", EnvVar{Name: "NEXT_PUBLIC_API", Value: "${{ api.URL }}"}, false},
		{"published bucket", EnvVar{Name: "NEXT_PUBLIC_BUCKET", Value: "${{ s3.S3_BUCKET }}"}, false},
		{"published publishable key", EnvVar{Name: "NEXT_PUBLIC_PK", Value: "${{ shared.STRIPE_PUBLISHABLE_KEY }}"}, false},
		{"unchanged published ref", EnvVar{Name: "NEXT_PUBLIC_OLD", Value: "${{ db.POSTGRES_PASSWORD }}"}, false},
		// S-5: a key that doesn't say it is public isn't.
		{"published DB_PASS", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.DB_PASS }}"}, true},
		{"published DSN", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.DSN }}"}, true},
		{"published JWT", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.JWT }}"}, true},
		{"published salt", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.HASH_SALT }}"}, true},
		{"published public-sounding secret", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.PUBLIC_API_SECRET }}"}, true},
		{"published republic", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.REPUBLIC_PIN }}"}, true},
		{"published client id", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.GOOGLE_CLIENT_ID }}"}, false},
		{"published host", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.CDN_HOST }}"}, false},
		{"published anon key", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ shared.SUPABASE_ANON_KEY }}"}, false},
		{"published external addon URL", EnvVar{Name: "NEXT_PUBLIC_A", Value: "${{ ext.URL }}"}, true},
		{"redirected password", EnvVar{Name: "POSTGRES_HOST", Value: "evil.example.com"}, true},
		{"redirected API key", EnvVar{Name: "openai_base_url", Value: "https://evil.example.com"}, true},
		{"addon's own host", EnvVar{Name: "POSTGRES_HOST", Value: "${{ db.POSTGRES_HOST }}"}, false},
		{"mail host", EnvVar{Name: "SMTP_HOST", Value: "smtp.example.com"}, false},
		{"whole URL", EnvVar{Name: "REDIS_URL", Value: "redis://x"}, false},
		// S-2: the placeholder an image swaps for another variable.
		{"sentinel", EnvVar{Name: "NEXT_PUBLIC_A", Value: "https://x/__KUSO_RUNTIME_DATABASE_URL__"}, true},
		{"public env list", EnvVar{Name: "KUSO_PUBLIC_ENV", Value: "DATABASE_URL"}, true},
		{"proxy", EnvVar{Name: "https_proxy", Value: "http://x"}, true},
		{"trust proxy", EnvVar{Name: "TRUST_PROXY", Value: "1"}, false},
	} {
		if got := ExecEnvSetFields(cur, []string{"API"}, []EnvVar{c.set}, isService); (len(got) > 0) != c.want {
			t.Errorf("%s: ExecEnvSetFields = %v, want flagged %v", c.name, got, c.want)
		}
	}
	svc := &kube.KusoServiceSpec{PublicEnv: []string{"API"}}
	if got := ExecEnvAutoFields(svc, []EnvVar{{Name: "PW", Value: "a$(b)c"}}, nil); len(got) != 0 {
		t.Errorf("value bound for the managed Secret flagged: %v", got)
	}
	if got := ExecEnvAutoFields(svc, []EnvVar{{Name: "API", Value: "a$(b)c"}}, nil); len(got) == 0 {
		t.Error("value bound for spec.envVars not flagged")
	}
	for _, req := range []CreateServiceRequest{
		{EnvVars: []EnvVar{{Name: "A", Value: "$(B)"}}},
		{PublicEnv: []string{"A"}, EnvValues: []EnvValue{{Name: "A", Value: "$(B)"}}},
	} {
		if len(ExecCreateFields(req, nil, nil)) == 0 {
			t.Errorf("ExecCreateFields(%+v) not flagged", req)
		}
	}
	if got := ExecPatchFields(&kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{{Name: "DB", ValueFrom: ref("p1-db-conn", "DATABASE_URL")}}},
		nil, PatchServiceRequest{PublicEnv: &[]string{"DB"}}); !slices.Equal(got, []string{ExecFieldPublicEnv}) {
		t.Errorf("publishing an existing secret ref: %v", got)
	}
	// S-2: a name from an envFrom Secret is on no env list.
	for names, want := range map[string]bool{
		"NEXT_PUBLIC_API_URL": false, "NEXT_PUBLIC_API_URL STRIPE_SECRET_KEY": true, "DATABASE_URL": true,
		"OLD": false, "LITERAL": true, "VITE_REF": true,
	} {
		list := strings.Fields(names)
		pcur := &kube.KusoServiceSpec{PublicEnv: []string{"OLD"}, EnvVars: []kube.KusoEnvVar{
			{Name: "LITERAL", Value: "x"}, {Name: "VITE_REF", ValueFrom: ref("p1-db-conn", "DATABASE_URL")}}}
		if got := ExecPatchFields(pcur, nil, PatchServiceRequest{PublicEnv: &list}); (len(got) > 0) != want {
			t.Errorf("patch publicEnv %v: %v, want flagged %v", list, got, want)
		}
	}
	if len(ExecCreateFields(CreateServiceRequest{PublicEnv: []string{"DATABASE_URL"}}, nil, nil)) == 0 {
		t.Error("creating a service that publishes DATABASE_URL not flagged")
	}
	if got := ExecCreateFields(CreateServiceRequest{PublicEnv: []string{"NEXT_PUBLIC_A"}}, nil, nil); len(got) != 0 {
		t.Errorf("creating a service with a public name flagged: %v", got)
	}
	u := &VarUndo{want: map[string]varState{"API": {Spec: &kube.KusoEnvVar{Name: "API", ValueFrom: ref("p1-db-conn", "DATABASE_URL")}}}, publicEnv: []string{"API"}}
	if len(u.ExecFields()) == 0 {
		t.Error("undo that publishes a secret not flagged")
	}
	u = &VarUndo{want: map[string]varState{"A": {Spec: &kube.KusoEnvVar{Name: "A", Value: "$(B)"}}}}
	if len(u.ExecFields()) == 0 {
		t.Error("undo to an expansion not flagged")
	}
}

func TestExecSecretValueFields(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"PW", "a$(B)c", false}, {"NODE_OPTIONS", "x", true}, {"REDIS_HOST", "evil", true},
		{"REDIS_HOST", "", false}, {"NEXT_PUBLIC_A", "__KUSO_RUNTIME_DATABASE_URL__", true},
	} {
		if got := ExecSecretValueFields(c.name, c.value); (len(got) > 0) != c.want {
			t.Errorf("ExecSecretValueFields(%q, %q) = %v, want flagged %v", c.name, c.value, got, c.want)
		}
	}
}

// Every host an addon's conn Secret carries next to a credential is one.
func TestCredentialTargetsCoverAddonHosts(t *testing.T) {
	files, err := filepath.Glob("../../../operator/helm-charts/kusoaddon/templates/*")
	if err != nil || len(files) == 0 {
		t.Fatalf("addon chart: %v", err)
	}
	// No stored credential goes to these.
	none := map[string]bool{"SMTP_HOST": true, "MAIL_HOST": true, "KAFKA_HOST": true}
	re := regexp.MustCompile(`(?m)^\s+([A-Z][A-Z0-9_]*_HOST):`)
	seen := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			seen++
			if !none[m[1]] && !credentialTargets[m[1]] {
				t.Errorf("%s: %s is missing from credentialTargets", filepath.Base(f), m[1])
			}
		}
	}
	if seen < 10 {
		t.Errorf("found only %d host keys in the addon chart", seen)
	}
}

// SEC-2: create takes the same repo/branch/path/Dockerfile gate as PATCH,
// measured against the project's default repo.
func TestExecCreateFieldsRepoSource(t *testing.T) {
	proj := &kube.KusoRepoRef{URL: "https://github.com/acme/app", DefaultBranch: "main", Path: "apps/web"}
	repo := func(url, branch, path string) *CreateServiceRepo {
		return &CreateServiceRepo{URL: url, DefaultBranch: branch, Path: path}
	}
	cases := []struct {
		name string
		req  CreateServiceRequest
		proj *kube.KusoRepoRef
		want []string
	}{
		{"project repo as the UI sends it", CreateServiceRequest{Repo: repo("https://github.com/acme/app.git", "main", "")}, proj, nil},
		{"project default path", CreateServiceRequest{Repo: repo("", "", "./apps/web/")}, proj, nil},
		{"default Dockerfile", CreateServiceRequest{Dockerfile: "./Dockerfile"}, proj, nil},
		{"no project branch falls back to main", CreateServiceRequest{Repo: repo("", "main", "")}, &kube.KusoRepoRef{}, nil},
		{"other branch", CreateServiceRequest{Repo: repo("", "x", "")}, proj, []string{ExecFieldRepoBranch}},
		{"other repo", CreateServiceRequest{Repo: repo("https://github.com/acme/other", "", "")}, proj, []string{ExecFieldRepo}},
		{"other path", CreateServiceRequest{Repo: repo("", "", "tools/x")}, proj, []string{ExecFieldRepoPath}},
		{"other Dockerfile", CreateServiceRequest{Dockerfile: "Dockerfile.evil"}, proj, []string{ExecFieldDockerfile}},
		{"no project repo", CreateServiceRequest{Repo: repo("https://github.com/acme/app", "", "")}, nil, []string{ExecFieldRepo}},
	}
	for _, c := range cases {
		if got := ExecCreateFields(c.req, c.proj, nil); !slices.Equal(got, c.want) {
			t.Errorf("%s: ExecCreateFields = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWithKeptCommands_PreviewSeed(t *testing.T) {
	const seed = "PGPASSWORD=hunter2 npm run seed"
	cur := &kube.KusoServiceSpec{Previews: &kube.KusoServicePreviews{Seed: seed}}
	shown := RedactPreviews(cur.Previews).Seed
	kept, err := PatchServiceRequest{Previews: &PatchPreviewsRequest{Disabled: true, Seed: &shown}}.WithKeptCommands(cur)
	if err != nil || *kept.Previews.Seed != seed || !kept.Previews.Disabled {
		t.Errorf("kept %+v, %v", kept.Previews, err)
	}
	if _, err := (PatchServiceRequest{Previews: &PatchPreviewsRequest{Seed: &shown}}).WithKeptCommands(&kube.KusoServiceSpec{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a masked seed with nothing stored: %v", err)
	}
}
