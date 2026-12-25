package buildcontroller

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/kube"
)

// Submodules are part of the source: a build that silently drops them
// ships an image without the files (exec-2). A same-host submodule gets
// the clone's token, and no config file keeps it.
func TestCloneScript_FetchesSubmodules(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	const token = "SUBTOKEN789"
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "HOME="+root, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lib := filepath.Join(root, "libwork")
	write(filepath.Join(lib, "lib.txt"), "from the submodule")
	git(lib, "init", "-q", "-b", "main")
	git(lib, "add", ".")
	git(lib, "commit", "-q", "-m", "lib")
	git(root, "clone", "-q", "--bare", lib, filepath.Join(root, "private", "lib.git"))

	app := filepath.Join(root, "appwork")
	write(filepath.Join(app, "index.html"), "hi")
	git(app, "init", "-q", "-b", "main")
	git(app, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "vendor/lib")
	git(app, "config", "-f", ".gitmodules", "submodule.vendor/lib.url", "../private/lib.git")
	git(app, "add", ".")
	git(app, "commit", "-q", "-m", "app")
	sha := git(app, "rev-parse", "HEAD")
	git(root, "clone", "-q", "--bare", app, filepath.Join(root, "repo.git"))

	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/private/") {
			if _, pw, _ := r.BasicAuth(); pw != token {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				http.Error(w, "auth required", http.StatusUnauthorized)
				return
			}
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	b := baseBuild()
	b.Spec.GithubInstallationID = 1
	b.Spec.Ref = sha
	b.Spec.Repo = &kube.KusoRepoRef{URL: srv.URL + "/repo.git"}
	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", strings.ReplaceAll(renderCloneContainer("b1", b).Args[0], "/workspace", ws))
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "KUSO_GIT_TOKEN="+token, "GIT_SSL_NO_VERIFY=1", "HOME="+ws, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("clone script failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(ws, "src", "vendor", "lib", "lib.txt"))
	if err != nil || string(got) != "from the submodule" {
		t.Fatalf("submodule file = %q, %v; want its content\n%s", got, err, out)
	}
	_ = filepath.WalkDir(filepath.Join(ws, "src", ".git"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if body, _ := os.ReadFile(p); strings.Contains(string(body), token) {
				t.Errorf("%s keeps the clone token", p)
			}
		}
		return nil
	})
}
