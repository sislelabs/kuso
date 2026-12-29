package buildcontroller

import (
	"context"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// S-1/S-3: a git host serves any commit of a repo by SHA, so a build that
// may only run its branch's code must prove the commit is on it.
func TestCloneScript_RefMustBeOnBranch(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	work, bare := filepath.Join(root, "work"), filepath.Join(root, "repo.git")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "HOME="+root)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(msg string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "f"), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		run(work, "add", ".")
		run(work, "commit", "-q", "-m", msg)
		return run(work, "rev-parse", "HEAD")
	}
	run(root, "init", "-q", "-b", "main", work)
	old := commit("old")
	head := commit("head")
	run(root, "clone", "-q", "--bare", work, bare)
	run(bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	run(bare, "config", "uploadpack.allowFilter", "true")
	run(work, "checkout", "-q", "-b", "dropped")
	dropped := commit("force-pushed away")
	run(work, "push", "-q", bare, "HEAD:refs/keep/tmp")
	run(work, "checkout", "-q", "-b", "fork", old)
	prOld := commit("pr 1")
	fork := commit("pr 2")
	run(work, "push", "-q", bare, "HEAD:refs/pull/7/head")
	// A tag named like the branch, on the attacker's commit.
	run(bare, "update-ref", "refs/tags/main", fork)
	run(bare, "update-ref", "refs/tags/v1", head)

	srv := httptest.NewTLSServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	})
	t.Cleanup(srv.Close)

	cases := []struct {
		name, branch, ref, pr string
		anyRef                bool
		wantFail              bool
	}{
		{name: "branch head", branch: "main", ref: head},
		{name: "older commit of the branch", branch: "main", ref: old},
		{name: "fork PR commit", branch: "main", ref: fork, wantFail: true},
		{name: "commit force-pushed away", branch: "main", ref: dropped, wantFail: true},
		{name: "unknown commit", branch: "main", ref: strings.Repeat("ab", 20), wantFail: true},
		{name: "env tracks a tag", branch: "v1", ref: old},
		{name: "off the tracked tag", branch: "v1", ref: fork, wantFail: true},
		{name: "preview of a fork PR", branch: "fork", ref: prOld, pr: "7"},
		{name: "preview, branch name also in the base repo", branch: "main", ref: fork, pr: "7"},
		{name: "preview, commit off the PR", branch: "fork", ref: dropped, pr: "7", wantFail: true},
		{name: "admin builds any commit", branch: "main", ref: fork, anyRef: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := baseBuild()
			b.Spec.GithubInstallationID = 0
			b.Spec.Repo = &kube.KusoRepoRef{URL: srv.URL + "/repo.git"}
			b.Spec.Branch, b.Spec.Ref = tc.branch, tc.ref
			b.Annotations = map[string]string{}
			if !tc.anyRef {
				b.Annotations[builds.AnnRefOnBranch] = "true"
			}
			if tc.pr != "" {
				b.Annotations[builds.AnnPreviewPR] = tc.pr
			}
			ws := filepath.Join(t.TempDir(), "workspace")
			if err := os.MkdirAll(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			script := strings.ReplaceAll(renderCloneContainer("b1", b).Args[0], "/workspace", ws)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
			cmd.WaitDelay = time.Second
			cmd.Env = append(os.Environ(), "GIT_SSL_NO_VERIFY=1", "HOME="+ws, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
			out, err := cmd.CombinedOutput()
			if tc.wantFail {
				if err == nil || !strings.Contains(string(out), "is not on branch "+tc.branch) {
					t.Fatalf("want a refusal, got err=%v\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(string(out), "checked out: "+tc.ref) {
				t.Fatalf("clone failed: %v\n%s", err, out)
			}
			if _, err := os.Stat(filepath.Join(ws, ".kuso-ref-check")); !os.IsNotExist(err) {
				t.Error("the history clone was left in the workspace")
			}
		})
	}
}
