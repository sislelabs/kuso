package buildcontroller

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// staticPlanDockerfile runs the plan script over dir and returns the
// Dockerfile it wrote there.
func staticPlanDockerfile(t *testing.T, dir string, st *kube.KusoStaticSpec) string {
	t.Helper()
	c := renderStaticPlanContainer(&kube.KusoBuild{Spec: kube.KusoBuildSpec{Static: st}})
	cmd := exec.Command(c.Command[0], append(c.Command[1:], c.Args...)...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for _, e := range c.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	df, err := os.ReadFile(filepath.Join(dir, ".kuso-static.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	return string(df)
}

func staticSite(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"index.html": "home page", "docs/index.html": "docs page"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestStaticPlan_OwnRuntimeImageIsLeftAlone(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	got := staticPlanDockerfile(t, staticSite(t), &kube.KusoStaticSpec{RuntimeImage: "ghcr.io/me/server:1"})
	if want := "FROM ghcr.io/me/server:1\nCOPY . /usr/share/nginx/html\n"; got != want {
		t.Errorf("Dockerfile = %q, want %q", got, want)
	}
}

func TestStaticPlan_DefaultImageDropsRoot(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	got := staticPlanDockerfile(t, staticSite(t), nil)
	if !strings.Contains(got, "USER 101\n") || !strings.Contains(got, "listen ${PORT};") {
		t.Errorf("the default image does not listen on $PORT as an ordinary user:\n%s", got)
	}
}

// The env chart drops every capability, forbids privilege escalation and
// sets PORT.
func TestStaticRuntime_ServesWithoutPrivileges_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") != "1" {
		t.Skip("set KUSO_TEST_DOCKER=1 to run the static runtime image")
	}
	dir := staticSite(t)
	staticPlanDockerfile(t, dir, nil)
	image := fmt.Sprintf("kfix-builds-static:%d", os.Getpid())
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := docker("build", "-q", "-t", image, "-f", filepath.Join(dir, ".kuso-static.Dockerfile"), dir); err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = docker("rmi", "-f", image) })

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		name, port string
		args       []string
	}{
		{name: "defaults", port: "8080", args: []string{"-e", "PORT=8080"}},
		{name: "another port", port: "3000", args: []string{"-e", "PORT=3000"}},
		{name: "port 80", port: "80", args: []string{"-e", "PORT=80"}},
		{name: "another user", port: "8080", args: []string{"--user", "12345:0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := fmt.Sprintf("kfix-builds-static-%d-%s", os.Getpid(), strings.ReplaceAll(c.name, " ", "-"))
			args := append([]string{"run", "-d", "--rm", "--name", name, "--cap-drop", "ALL",
				"--security-opt", "no-new-privileges", "-p", "127.0.0.1::" + c.port}, c.args...)
			if out, err := docker(append(args, image)...); err != nil {
				t.Fatalf("docker run: %v\n%s", err, out)
			}
			t.Cleanup(func() { _, _ = docker("rm", "-f", name) })
			addr, err := docker("port", name, c.port)
			if err != nil {
				t.Fatalf("the container is gone: %v\n%s", err, addr)
			}
			base := "http://" + strings.Fields(addr)[0]

			var resp *http.Response
			for range 50 {
				if resp, err = client.Get(base + "/"); err == nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if err != nil {
				logs, _ := docker("logs", name)
				t.Fatalf("nothing answers on $PORT: %v\n%s", err, logs)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(body) != "home page" {
				t.Errorf("GET / = %d %q", resp.StatusCode, body)
			}
			resp, err = client.Get(base + "/docs")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if loc := resp.Header.Get("Location"); loc != "/docs/" {
				t.Errorf("GET /docs redirects to %q, want /docs/ on the address the visitor used", loc)
			}
		})
	}
}

// A repo's .dockerignore commonly lists its build output; the generated
// COPY of that folder must not be filtered by it (exec-1).
func TestStaticPlan_RepoDockerignoreDoesNotHideOutput(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	dir := staticSite(t)
	if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dist", "index.html"), []byte("built"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoIgnore := "node_modules\n/dist/\n  dist  \n./dist/**\napps\n**/.env\ndist/*.map\ndistribution\n"
	if err := os.WriteFile(filepath.Join(dir, ".dockerignore"), []byte(repoIgnore), 0o644); err != nil {
		t.Fatal(err)
	}
	staticPlanDockerfile(t, dir, &kube.KusoStaticSpec{OutputDir: "dist", RuntimeImage: "ghcr.io/me/server:1"})
	ignore, err := os.ReadFile(filepath.Join(dir, ".kuso-static.Dockerfile.dockerignore"))
	if err != nil {
		t.Fatalf("no ignore file for the generated Dockerfile, so buildkit applies the repo's (which drops dist): %v", err)
	}
	if want := "node_modules\napps\n**/.env\ndist/*.map\ndistribution\n.git\n"; string(ignore) != want {
		t.Errorf("generated Dockerfile's ignore file = %q, want %q", ignore, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".dockerignore")); string(b) != repoIgnore {
		t.Errorf("repo .dockerignore changed to %q", b)
	}

	// A nested output folder: a pattern for its parent hides it too.
	if err := os.WriteFile(filepath.Join(dir, ".dockerignore"), []byte("build\nbuild/cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "build", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build", "web", "index.html"), []byte("built"), 0o644); err != nil {
		t.Fatal(err)
	}
	staticPlanDockerfile(t, dir, &kube.KusoStaticSpec{OutputDir: "./build/web/", RuntimeImage: "ghcr.io/me/server:1"})
	if ignore, _ = os.ReadFile(filepath.Join(dir, ".kuso-static.Dockerfile.dockerignore")); string(ignore) != "build/cache\n.git\n" {
		t.Errorf("nested output: ignore file = %q, want %q", ignore, "build/cache\n.git\n")
	}

	for pattern, kept := range map[string]bool{
		"**/web": false, "**/build": false, "bui*": false, "*": false, "**": false, "*/web": false, "build/w?b": false, "[Bb]uild": false, "**/web/**": false,
		"!src": true, "*.md": true, "**/*.map": true, "we*": true, "build/web/*.map": true, "b.ild": true, "buildx*": true,
	} {
		if err := os.WriteFile(filepath.Join(dir, ".dockerignore"), []byte(pattern+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		staticPlanDockerfile(t, dir, &kube.KusoStaticSpec{OutputDir: "build/web", RuntimeImage: "ghcr.io/me/server:1"})
		if ignore, _ = os.ReadFile(filepath.Join(dir, ".kuso-static.Dockerfile.dockerignore")); strings.Contains(string(ignore), pattern+"\n") != kept {
			t.Errorf("pattern %q: kept = %v, want %v", pattern, !kept, kept)
		}
	}
}
