package buildcontroller

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// ISO-1: a RUN that mounts a secret is cached by the secret's id, not its
// value, on a daemon shared by projects, environments and previews.
func TestSecretMountScope(t *testing.T) {
	t.Parallel()
	build := func(edit func(b *kube.KusoBuild)) *kube.KusoBuild {
		b := baseBuild()
		b.Spec.BuildEnv = map[string]string{"DATABASE_URL": "kuso-secret-ref://alpha-db-conn/DATABASE_URL", "TOKEN": "ghp_" + strings.Repeat("x", 36)}
		if edit != nil {
			edit(b)
		}
		return b
	}
	base := secretMountScope(build(nil))
	if !strings.HasPrefix(base, "kuso-scope-") || base != secretMountScope(build(nil)) {
		t.Fatalf("scope %q is not stable", base)
	}
	for name, edit := range map[string]func(b *kube.KusoBuild){
		"another project": func(b *kube.KusoBuild) { b.Spec.Project = "beta" },
		"another service": func(b *kube.KusoBuild) { b.Spec.Service = "web" },
		"a preview":       func(b *kube.KusoBuild) { b.Annotations = map[string]string{builds.AnnPreviewEnv: "alpha-api-pr-1"} },
		"a named env":     func(b *kube.KusoBuild) { b.Annotations = map[string]string{builds.AnnTargetEnv: "staging"} },
		"another branch":  func(b *kube.KusoBuild) { b.Spec.Branch = "qa" },
		"another secret": func(b *kube.KusoBuild) {
			b.Spec.BuildEnv["DATABASE_URL"] = "kuso-secret-ref://alpha-db-qa-conn/DATABASE_URL"
		},
		"one more secret":   func(b *kube.KusoBuild) { b.Spec.BuildEnv["API_KEY"] = "kuso-secret-ref://alpha-shared/API_KEY" },
		"no secrets at all": func(b *kube.KusoBuild) { b.Spec.BuildEnv = nil },
	} {
		if got := secretMountScope(build(edit)); got == base {
			t.Errorf("%s shares the scope %s", name, got)
		}
	}
	// A value is not part of it, so it can't be recovered from build logs.
	if got := secretMountScope(build(func(b *kube.KusoBuild) { b.Spec.BuildEnv["TOKEN"] = "ghp_" + strings.Repeat("y", 36) })); got != base {
		t.Errorf("a literal's value changed the scope")
	}
	c := renderBuildkitContainer(build(nil), "dockerfile", corev1.ResourceRequirements{}, testBuildkitHost)
	if v := envValue(c.Env, "KUSO_SECRET_SCOPE"); v != base {
		t.Errorf("KUSO_SECRET_SCOPE = %q, want %q", v, base)
	}
	for _, want := range []string{`--local dockerfile="$DFDIR"`, `--opt filename="$DFNAME"`} {
		if strings.Count(c.Args[0], want) != 2 {
			t.Errorf("both buildctl calls must use %s", want)
		}
	}
}

func TestSecretScopeDockerfile(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	requireTools(t, "sh", "awk", "grep")
	const m = "--mount=type=secret,id=kuso-scope-s,required=false,target=/run/secrets/kuso-scope-s"
	for _, c := range []struct{ name, in, want string }{
		{"one line", "FROM a\nRUN --mount=type=secret,id=A echo $A >/x\n",
			"FROM a\nRUN " + m + " --mount=type=secret,id=A echo $A >/x\n"},
		{"lower case, indented", "FROM a\n  run --mount=type=secret,id=A,env=A make\n",
			"FROM a\n  run " + m + " --mount=type=secret,id=A,env=A make\n"},
		{"continued", "FROM a\nRUN \\\n  # get it\n  --mount=type=secret,id=A \\\n  make\nRUN make\n",
			"FROM a\nRUN " + m + " \\\n  # get it\n  --mount=type=secret,id=A \\\n  make\nRUN make\n"},
		{"no secret", "FROM a\nRUN --mount=type=cache,target=/c make\nENV X=type=secret\n",
			"FROM a\nRUN --mount=type=cache,target=/c make\nENV X=type=secret\n"},
		{"heredoc body is not an instruction", "FROM a\nRUN <<EOF\nrun --mount=type=secret,id=B x\nEOF\nRUN --mount=type=secret,id=A y\n",
			"FROM a\nRUN <<EOF\nrun --mount=type=secret,id=B x\nEOF\nRUN " + m + " --mount=type=secret,id=A y\n"},
		{"a shift is no heredoc", "FROM a\nRUN echo $((1<<N))\nRUN --mount=type=secret,id=A y\n",
			"FROM a\nRUN echo $((1<<N))\nRUN " + m + " --mount=type=secret,id=A y\n"},
		{"copied heredoc", "FROM a\nCOPY <<-'EOF' /x\nrun --mount=type=secret,id=B x\n\tEOF\nRUN --mount=type=secret,id=A y\n",
			"FROM a\nCOPY <<-'EOF' /x\nrun --mount=type=secret,id=B x\n\tEOF\nRUN " + m + " --mount=type=secret,id=A y\n"},
		{"escape directive", "# escape=`\nFROM a\nRUN `\n --mount=type=secret,id=A `\n make\n",
			"# escape=`\nFROM a\nRUN " + m + " `\n --mount=type=secret,id=A `\n make\n"},
		{"exec form", "FROM a\nRUN --mount=type=secret,id=A [\"sh\", \"-c\", \"make\"]\n",
			"FROM a\nRUN " + m + " --mount=type=secret,id=A [\"sh\", \"-c\", \"make\"]\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "src", "docker"), 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(p, s string) {
				if err := os.WriteFile(filepath.Join(dir, "src", p), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("docker/Dockerfile", c.in)
			write("docker/Dockerfile.dockerignore", "secret.txt\n")
			script := "CTX=" + dir + "/src\nDF=docker/Dockerfile\nKUSO_SECRET_SCOPE=kuso-scope-s\n" +
				strings.ReplaceAll(secretScopeScript, "/tmp/kuso-df", dir+"/out") + "\necho \"$DFDIR $DFNAME\"\n"
			out, err := exec.Command("sh", "-c", script).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if strings.TrimSpace(string(out)) != dir+"/out Dockerfile" {
				t.Fatalf("locals: %s", out)
			}
			got, err := os.ReadFile(filepath.Join(dir, "out", "Dockerfile"))
			if err != nil || string(got) != c.want {
				t.Errorf("got %v\n%s\nwant\n%s", err, got, c.want)
			}
			if ig, err := os.ReadFile(filepath.Join(dir, "out", "Dockerfile.dockerignore")); err != nil || string(ig) != "secret.txt\n" {
				t.Errorf("the Dockerfile's own .dockerignore didn't come along: %v %q", err, ig)
			}
		})
	}
}
