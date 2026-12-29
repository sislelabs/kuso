package buildcontroller

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// contextCases lays out /workspace: "cred" stands for the files mounted
// next to it, like /tmp/.docker.
var contextCases = []struct {
	name, setup, path, df string
	wantErr               string // "" = builds
	wantCTX               string
}{
	{"root", `mkdir src; touch src/Dockerfile`, ".", "Dockerfile", "", "src"},
	{"subdir", `mkdir -p src/apps/web`, "apps/web", "Dockerfile", "", "src/apps/web"},
	{"link inside the repo", `mkdir -p src/real; ln -s real src/web`, "web", "Dockerfile", "", "src/real"},
	{"Dockerfile link inside the repo", `mkdir -p src/web src/docker; touch src/docker/D; ln -s ../docker/D src/web/Dockerfile`, "web", "Dockerfile", "", "src/web"},
	{"missing Dockerfile is buildkit's error", `mkdir src`, ".", "Dockerfile", "", "src"},
	{"dangling Dockerfile link is buildkit's error", `mkdir src; ln -s nope src/Dockerfile`, ".", "Dockerfile", "", "src"},
	{"path links to /", `mkdir src; ln -s / src/rootlink`, "rootlink", "Dockerfile", "leads outside", ""},
	{"parent of the path links out", `mkdir -p src cred/web; ln -s ../cred src/apps`, "apps/web", "Dockerfile", "leads outside", ""},
	{"path links to a sibling of the clone", `mkdir src srcx; ln -s ../srcx src/web`, "web", "Dockerfile", "leads outside", ""},
	{"build script replaced the clone with a link", `mkdir cred; ln -s cred src`, ".", "Dockerfile", "leads outside", ""},
	{"Dockerfile links to a credential", `mkdir src cred; touch cred/c.json; ln -s ../cred/c.json src/Dockerfile`, ".", "Dockerfile", "leads outside", ""},
	{"Dockerfile dir links out", `mkdir src cred; touch cred/D; ln -s ../cred src/docker`, ".", "docker/D", "leads outside", ""},
	{"missing path", `mkdir src`, "nope", "Dockerfile", "no directory", ""},
}

func checkContextResult(t *testing.T, root, wantErr, wantCTX, out string, err error) {
	t.Helper()
	if wantErr != "" {
		if err == nil || !strings.Contains(out, wantErr) || strings.Contains(out, "KUSO_CTX=") {
			t.Errorf("want a refusal with %q, got %v\n%s", wantErr, err, out)
		}
		return
	}
	if err != nil || !strings.Contains(out, "KUSO_CTX="+root+"/"+wantCTX+"\n") {
		t.Errorf("want context %s, got %v\n%s", wantCTX, err, out)
	}
}

func TestContextCheck(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	requireTools(t, "sh", "readlink")
	for _, tc := range contextCases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			script := "set -e\ncd " + root + "\n" + tc.setup + "\nCTX=" + root + "/src/$REPO_PATH\n" +
				strings.ReplaceAll(contextCheckScript, "/workspace", root) + "\necho KUSO_CTX=$CTX\n"
			cmd := exec.Command("sh", "-c", script)
			cmd.Env = []string{"REPO_PATH=" + tc.path, "DF=" + tc.df, "PATH=" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			checkContextResult(t, root, tc.wantErr, tc.wantCTX, string(out), err)
		})
	}
}

// Same cases in the image the build container really runs (busybox sh).
func TestContextCheck_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	for _, tc := range contextCases {
		t.Run(tc.name, func(t *testing.T) {
			script := "set -e\nmkdir -p /workspace\ncd /workspace\n" + tc.setup + "\nCTX=\"/workspace/src/$REPO_PATH\"\n" + contextCheckScript + "\necho KUSO_CTX=$CTX\n"
			out, err := exec.Command("docker", "run", "--rm", "-e", "REPO_PATH="+tc.path, "-e", "DF="+tc.df,
				"--entrypoint", "sh", defaultBuildkitImage, "-c", script).CombinedOutput()
			checkContextResult(t, "/workspace", tc.wantErr, tc.wantCTX, string(out), err)
		})
	}
}

// The check runs before anything reads the context, and no credential is
// mounted where a context may be.
func TestContextCheckIsWired(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{"dockerfile", "nixpacks", "static"} {
		b := &kube.KusoBuild{Spec: kube.KusoBuildSpec{
			Project: "p", Service: "p-web", Strategy: strategy,
			Image: &kube.KusoImage{Repository: "r/p/web", Tag: "1"},
			Auth:  &kube.KusoBuildAuth{SecretName: "kuso-registry-push"},
			Repo:  &kube.KusoRepoRef{URL: "https://github.com/o/r", Path: "apps/web"},
		}}
		spec := renderPodSpec("b", b, strategy, corev1.ResourceRequirements{}, "tcp://x")
		script := spec.Containers[0].Args[0]
		check, read := strings.Index(script, contextCheckScript), strings.Index(script, `"$CTX/$DF"`)
		use := strings.Index(script, "buildctl")
		if check < 0 || read < check || use < check {
			t.Errorf("%s: context check at %d, first read %d, buildctl %d", strategy, check, read, use)
		}
		if strings.Contains(script[check+len(contextCheckScript):], `"/workspace/src/`) {
			t.Errorf("%s: the script names the unresolved context after the check", strategy)
		}
		for _, c := range append(spec.InitContainers, spec.Containers...) {
			for _, m := range c.VolumeMounts {
				for _, v := range spec.Volumes {
					if v.Name == m.Name && v.Secret != nil && strings.HasPrefix(m.MountPath, "/workspace") {
						t.Errorf("%s: secret %s is mounted at %s", strategy, v.Secret.SecretName, m.MountPath)
					}
				}
			}
		}
	}
}
