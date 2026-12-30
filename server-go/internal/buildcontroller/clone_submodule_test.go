package buildcontroller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// Submodules are part of the source: a build that silently drops them
// ships an image without the files (exec-2). They are fetched without the
// clone token, which can read other repos on the host and would go
// wherever .gitmodules (a fork PR's included) points; a private one is
// named in a warning.
//
// SSH URLs count too: they are fetched over https (deploy-8).
func TestCloneScript_FetchesSubmodules(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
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
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "HOME="+root, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repo := func(name, file string) string {
		t.Helper()
		work := filepath.Join(root, name+"-work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, file), []byte("from "+name), 0o644); err != nil {
			t.Fatal(err)
		}
		git(work, "init", "-q", "-b", "main")
		git(work, "add", ".")
		git(work, "commit", "-q", "-m", name)
		return work
	}
	lib := repo("lib", "lib.txt")
	git(root, "clone", "-q", "--bare", lib, filepath.Join(root, "lib.git"))
	secret := repo("secret", "secret.txt")
	git(root, "clone", "-q", "--bare", secret, filepath.Join(root, "private", "secret.git"))

	app := repo("app", "index.html")
	git(app, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "vendor/lib")
	git(app, "-c", "protocol.file.allow=always", "submodule", "add", "-q", secret, "vendor/secret")
	for i := range 4 {
		git(app, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, fmt.Sprintf("vendor/ssh%d", i))
	}
	var tokenSentToSubmodule, tokenSentToSecret atomic.Bool
	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw == token && strings.HasPrefix(r.URL.Path, "/private/secret.git/") {
			tokenSentToSecret.Store(true)
		} else if pw == token && !strings.HasPrefix(r.URL.Path, "/private/app.git/") {
			tokenSentToSubmodule.Store(true)
		}
		if strings.HasPrefix(r.URL.Path, "/private/") && pw != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "auth required", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	git(app, "config", "-f", ".gitmodules", "submodule.vendor/lib.url", "../../lib.git")
	git(app, "config", "-f", ".gitmodules", "submodule.vendor/secret.url", "../secret.git")
	host := strings.TrimPrefix(srv.URL, "https://")
	bare, _, _ := strings.Cut(host, ":")
	for i, url := range []string{"git@" + host + ":lib.git", "ssh://git@" + host + "/lib.git", "git@" + bare + ":lib.git", "ssh://git@" + bare + "/private/secret.git"} {
		git(app, "config", "-f", ".gitmodules", fmt.Sprintf("submodule.vendor/ssh%d.url", i), url)
	}
	git(app, "add", ".")
	git(app, "commit", "-q", "-m", "submodules")
	sha := git(app, "rev-parse", "HEAD")
	git(root, "clone", "-q", "--bare", app, filepath.Join(root, "private", "app.git"))

	b := baseBuild()
	b.Spec.GithubInstallationID = 1
	b.Spec.Ref = sha
	b.Spec.Repo = &kube.KusoRepoRef{URL: srv.URL + "/private/app.git"}
	clone := func() (ws string, out []byte) {
		t.Helper()
		ws = filepath.Join(t.TempDir(), "workspace")
		if err := os.MkdirAll(ws, 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", strings.ReplaceAll(renderCloneContainer("b1", b).Args[0], "/workspace", ws))
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), "KUSO_GIT_TOKEN="+token, "GIT_SSL_NO_VERIFY=1", "HOME="+ws, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("clone script failed: %v\n%s", err, out)
		}
		return ws, out
	}
	ws, out := clone()
	if got, err := os.ReadFile(filepath.Join(ws, "src", "vendor", "lib", "lib.txt")); err != nil || string(got) != "from lib" {
		t.Fatalf("public submodule file = %q, %v; want its content\n%s", got, err, out)
	}
	for i := range 3 {
		if got, err := os.ReadFile(filepath.Join(ws, "src", "vendor", fmt.Sprintf("ssh%d", i), "lib.txt")); err != nil || string(got) != "from lib" {
			t.Errorf("public submodule ssh%d = %q, %v; want it fetched over https\n%s", i, got, err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "vendor", "ssh3", "secret.txt")); err == nil {
		t.Error("private submodule with an ssh URL was fetched")
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "vendor", "secret", "secret.txt")); err == nil {
		t.Error("private submodule was fetched")
	}
	if tokenSentToSubmodule.Load() || tokenSentToSecret.Load() {
		t.Error("the clone token was sent for a submodule")
	}
	if !strings.Contains(string(out), "WARNING: submodule vendor/secret could not be fetched") {
		t.Errorf("no warning naming the missing submodule:\n%s", out)
	}

	// A repo the service names is fetched with the token, and nothing else
	// gets it. A pull request's build doesn't, whatever the CR says.
	b.Spec.Repo.PrivateSubmodules = []string{host + "/private/secret"}
	b.Annotations = map[string]string{builds.AnnPreviewPR: "7"}
	if ws, _ := clone(); tokenSentToSecret.Load() {
		t.Errorf("a pull request's build got the private submodule in %s", ws)
	}
	b.Annotations = nil
	allowed := b.Spec.Repo.PrivateSubmodules
	b.Spec.Repo.PrivateSubmodules = []string{"private/secret", "elsewhere.example/private/secret"}
	if clone(); tokenSentToSecret.Load() {
		t.Error("a repo allowed on another host was fetched from this one")
	}
	b.Spec.Repo.PrivateSubmodules = allowed
	ws, out = clone()
	if got, err := os.ReadFile(filepath.Join(ws, "src", "vendor", "secret", "secret.txt")); err != nil || string(got) != "from secret" {
		t.Errorf("named private submodule = %q, %v\n%s", got, err, out)
	}
	if tokenSentToSubmodule.Load() {
		t.Error("the token was sent for a repo the service doesn't name")
	}
	// The service spells the repo with other capitals than .gitmodules.
	b.Spec.Repo.PrivateSubmodules = []string{host + "/Private/Secret"}
	ws, out = clone()
	if got, err := os.ReadFile(filepath.Join(ws, "src", "vendor", "secret", "secret.txt")); err != nil || string(got) != "from secret" {
		t.Errorf("private submodule named in another case = %q, %v\n%s", got, err, out)
	}
	if tokenSentToSubmodule.Load() {
		t.Error("the token was sent for a repo the service doesn't name")
	}
	if found, _ := exec.Command("grep", "-rl", token, ws).Output(); len(found) > 0 {
		t.Errorf("the token is left in the workspace: %s", found)
	}
}
