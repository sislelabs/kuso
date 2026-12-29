package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/github"
)

type fakeHookPreviews struct {
	got       []*github.PullRequestEvent
	err       error
	branches  []branchCall
	branchErr error
}

func (f *fakeHookPreviews) DispatchHookPullRequest(_ context.Context, _, _ string, pr *github.PullRequestEvent,
	_ func(string, string) (github.HookForge, error)) error {
	f.got = append(f.got, pr)
	return f.err
}

type branchCall struct {
	branch, sha, pusher string
	deleted, forge      bool
}

func (f *fakeHookPreviews) DispatchHookBranchPush(_ context.Context, _, _, branch, sha, pusher, _ string, _ github.PushChanges, deleted bool,
	newForge func(string, string) (github.HookForge, error)) error {
	f.branches = append(f.branches, branchCall{branch: branch, sha: sha, pusher: pusher, deleted: deleted, forge: newForge != nil})
	return f.branchErr
}

func prHookServer(f *fakeHookBuilds, p *fakeHookPreviews) http.Handler {
	r := chi.NewRouter()
	(&DeployHookHandler{Hooks: f, Previews: p, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).MountPublic(r)
	return r
}

func readPayload(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../gitforge/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDeployHook_GitLabMergeRequestNeedsTheSecretToken(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", webhookSecret: "whsec", branches: []string{"main"}}
	p := &fakeHookPreviews{}
	h := prHookServer(f, p)
	body := readPayload(t, "gitlab_mr_open.json")
	send := func(secret string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(body))
		req.Header.Set("X-Gitlab-Event", "Merge Request Hook")
		if secret != "" {
			req.Header.Set("X-Gitlab-Token", secret)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// The hook token is in the URL, so it must not sign the event too.
	for _, secret := range []string{"", "wrong", "tok"} {
		rec := send(secret)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not signed with the deploy hook's webhook secret") {
			t.Errorf("secret %q: %d %s", secret, rec.Code, rec.Body)
		}
	}
	if len(p.got) != 0 {
		t.Fatalf("dispatched without the secret token: %d", len(p.got))
	}
	rec := send("whsec")
	if rec.Code != http.StatusAccepted || len(p.got) != 1 || p.got[0].Action != github.PRActionOpened || p.got[0].Number != 1 {
		t.Fatalf("webhook secret: %d %s, dispatched %+v", rec.Code, rec.Body, p.got)
	}
	if len(f.created) != 0 {
		t.Errorf("a merge request event started a push build: %+v", f.created)
	}
}

// A close tears down the preview and its database without asking the host,
// so it must be signed with the webhook secret, not the hook token the URL
// already carries.
func TestDeployHook_GiteaPullRequestNeedsTheSignature(t *testing.T) {
	t.Parallel()
	opened := readPayload(t, "gitea_pr_opened.json")
	closed := strings.Replace(opened, `"action": "opened"`, `"action": "closed"`, 1)
	if closed == opened {
		t.Fatal("fixture has no opened action to rewrite")
	}
	for _, body := range []string{opened, closed} {
		f := &fakeHookBuilds{token: "tok", webhookSecret: "whsec"}
		p := &fakeHookPreviews{}
		h := prHookServer(f, p)
		send := func(key string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(body))
			// Gitea also sends X-GitHub-Event; the Gitea header must win.
			req.Header.Set("X-GitHub-Event", "pull_request")
			req.Header.Set("X-Gitea-Event", "pull_request")
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write([]byte(body))
			req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec
		}
		for _, key := range []string{"other", "tok"} {
			if rec := send(key); rec.Code != http.StatusOK || len(p.got) != 0 || !strings.Contains(rec.Body.String(), "not accepted") {
				t.Fatalf("signed with %q: %d %s, dispatched %d", key, rec.Code, rec.Body, len(p.got))
			}
		}
		rec := send("whsec")
		if rec.Code != http.StatusAccepted || len(p.got) != 1 {
			t.Fatalf("webhook secret: %d %s, dispatched %d", rec.Code, rec.Body, len(p.got))
		}
	}
}

// A hook made before webhook secrets says how to get one.
func TestDeployHook_PullRequestWithoutWebhookSecret(t *testing.T) {
	t.Parallel()
	p := &fakeHookPreviews{}
	h := prHookServer(&fakeHookBuilds{token: "tok"}, p)
	req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(readPayload(t, "gitlab_mr_open.json")))
	req.Header.Set("X-Gitlab-Event", "Merge Request Hook")
	req.Header.Set("X-Gitlab-Token", "tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(p.got) != 0 || !strings.Contains(rec.Body.String(), "has none yet") {
		t.Fatalf("%d %s, dispatched %d", rec.Code, rec.Body, len(p.got))
	}
}
