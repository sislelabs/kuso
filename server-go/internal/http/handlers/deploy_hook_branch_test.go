package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kuso/server/internal/github"
)

func sendGitLabPush(h http.Handler, body, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(body))
	req.Header.Set("X-Gitlab-Event", "Push Hook")
	if secret != "" {
		req.Header.Set("X-Gitlab-Token", secret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A branch push makes an environment only when signed with the hook's
// webhook secret; the hook token (the URL) doesn't sign it.
func TestDeployHook_BranchPushNeedsTheSecretToken(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", webhookSecret: "whsec", branches: []string{"main"}}
	p := &fakeHookPreviews{}
	h := prHookServer(f, p)
	body := readPayload(t, "gitlab_push_agent.json")

	for _, secret := range []string{"", "wrong", "tok"} {
		rec := sendGitLabPush(h, body, secret)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "no environment of shop/api deploys branch") {
			t.Errorf("secret %q: %d %s", secret, rec.Code, rec.Body)
		}
	}
	if len(p.branches) != 0 {
		t.Fatalf("branch env dispatched on the hook URL alone: %+v", p.branches)
	}
	rec := sendGitLabPush(h, body, "whsec")
	if rec.Code != http.StatusAccepted || len(p.branches) != 1 {
		t.Fatalf("%d %s, dispatched %+v", rec.Code, rec.Body, p.branches)
	}
	got := p.branches[0]
	if got.branch != "agent/fix-cart" || got.sha != "8e1f0c2b3a4d5e6f708192a3b4c5d6e7f8091a2b" || got.pusher != "codex-agent" || got.deleted || !got.forge {
		t.Errorf("dispatched %+v", got)
	}
	if len(f.created) != 0 {
		t.Errorf("a branch env push also started a plain build: %+v", f.created)
	}
}

// A project without branch envs (the dispatcher says skipped) answers the
// push exactly as before.
func TestDeployHook_BranchPushSkippedKeepsOldAnswer(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", webhookSecret: "whsec", branches: []string{"main"}}
	p := &fakeHookPreviews{branchErr: fmt.Errorf("%w: no branch envs", github.ErrHookSkipped)}
	rec := sendGitLabPush(prHookServer(f, p), readPayload(t, "gitlab_push_agent.json"), "whsec")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `no environment of shop/api deploys branch \"agent/fix-cart\"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestDeployHook_GitHubRepoWebhookBranchPushAndDelete(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", webhookSecret: "whsec", branches: []string{"main"}}
	p := &fakeHookPreviews{}
	h := prHookServer(f, p)
	send := func(file, key string) *httptest.ResponseRecorder {
		body, err := os.ReadFile("../../github/testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(string(body)))
		req.Header.Set("X-GitHub-Event", "push")
		if key != "" {
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write(body)
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := send("push_agent_branch.json", ""); rec.Code != http.StatusOK || len(p.branches) != 0 {
		t.Fatalf("unsigned push: %d %s, dispatched %+v", rec.Code, rec.Body, p.branches)
	}
	for _, key := range []string{"other", "tok"} {
		if rec := send("push_agent_branch.json", key); rec.Code != http.StatusOK || len(p.branches) != 0 {
			t.Fatalf("push signed with %q: %d %s, dispatched %+v", key, rec.Code, rec.Body, p.branches)
		}
		if rec := send("push_agent_branch_deleted.json", key); rec.Code != http.StatusOK || len(p.branches) != 0 {
			t.Fatalf("delete signed with %q: %d %s, dispatched %+v", key, rec.Code, rec.Body, p.branches)
		}
	}
	if rec := send("push_agent_branch.json", "whsec"); rec.Code != http.StatusAccepted || len(p.branches) != 1 || p.branches[0].pusher != "claude-agent" {
		t.Fatalf("signed push: %d %s, dispatched %+v", rec.Code, rec.Body, p.branches)
	}
	if rec := send("push_agent_branch_deleted.json", "whsec"); rec.Code != http.StatusAccepted || len(p.branches) != 2 || !p.branches[1].deleted {
		t.Fatalf("signed delete: %d %s, dispatched %+v", rec.Code, rec.Body, p.branches)
	}
	if len(f.created) != 0 {
		t.Errorf("builds started: %+v", f.created)
	}
}

// A hook made before webhook secrets has none: nothing signs a branch
// push, so the URL (or a signature keyed with it) never makes or removes
// an environment.
func TestDeployHook_URLAloneNeverTouchesBranchEnvs(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	p := &fakeHookPreviews{}
	h := prHookServer(f, p)
	for _, secret := range []string{"", "tok"} {
		if rec := sendGitLabPush(h, readPayload(t, "gitlab_push_agent.json"), secret); rec.Code != http.StatusOK {
			t.Errorf("push with %q: %d %s", secret, rec.Code, rec.Body)
		}
	}
	if len(p.branches) != 0 || len(f.created) != 0 {
		t.Errorf("hook URL alone dispatched %+v, built %+v", p.branches, f.created)
	}
}
