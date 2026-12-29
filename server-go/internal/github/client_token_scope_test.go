package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testClient builds a *Client with a freshly-generated RSA key (so the
// App-JWT transport can sign) whose App API calls are redirected to srv.
func testClient(t *testing.T, srvURL string) *Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	c, err := NewClient(&Config{AppID: 12345, PrivateKey: pemBytes})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c == nil {
		t.Fatal("NewClient returned nil (config not recognised as configured)")
	}
	c.baseURL = srvURL
	return c
}

// TestMintRepoScopedToken_CarriesRepoRestriction is the HIGH-3 regression:
// the token minted for the build clone path MUST be restricted to the
// single repo being built (repository_ids/repositories), not the whole
// installation.
func TestMintRepoScopedToken_CarriesRepoRestriction(t *testing.T) {
	t.Parallel()
	var gotBody map[string]any
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"ghs_scopedtoken","expires_at":"2099-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	tok, err := c.MintRepoScopedToken(context.Background(), 999, "example", "web")
	if err != nil {
		t.Fatalf("MintRepoScopedToken: %v", err)
	}
	if tok != "ghs_scopedtoken" {
		t.Errorf("token: %q", tok)
	}
	// Must hit the installation access_tokens endpoint for installation 999.
	if !strings.Contains(gotPath, "/app/installations/999/access_tokens") {
		t.Errorf("unexpected path: %q", gotPath)
	}
	// Must carry the single-repo restriction.
	repos, ok := gotBody["repositories"].([]any)
	if !ok || len(repos) != 1 || repos[0] != "web" {
		t.Fatalf("token request missing single-repo restriction; body=%v", gotBody)
	}
	perms, _ := gotBody["permissions"].(map[string]any)
	if len(perms) != 1 || perms["contents"] != "read" {
		t.Fatalf("token request must ask for contents:read only; permissions=%v", gotBody["permissions"])
	}
}

// With no repo to scope by, the mint must fail rather than fall back to an
// installation-wide token (which would go to api.github.com, not srv).
func TestMintRepoScopedToken_EmptyRepoRefusesInstallationWide(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("empty repo reached the token endpoint: %s", r.URL.Path)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	_, err := c.MintRepoScopedToken(context.Background(), 1, "", "")
	if err == nil || !strings.Contains(err.Error(), "needs owner and repo") {
		t.Fatalf("empty repo must be refused before any mint, got err=%v", err)
	}
}

func TestMintDepsToken_Scope(t *testing.T) {
	t.Parallel()
	var gotBody map[string]any
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"ghs_deps","expires_at":"2099-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	tok, _, err := c.MintDepsToken(context.Background(), 42, []string{"web", "api"})
	if err != nil || tok != "ghs_deps" {
		t.Fatalf("MintDepsToken = %q, %v", tok, err)
	}
	if !strings.HasSuffix(gotPath, "/app/installations/42/access_tokens") {
		t.Errorf("unexpected path: %q", gotPath)
	}
	repos, _ := gotBody["repositories"].([]any)
	if len(repos) != 2 || repos[0] != "web" || repos[1] != "api" {
		t.Fatalf("repositories = %v", gotBody["repositories"])
	}
	perms, _ := gotBody["permissions"].(map[string]any)
	want := map[string]any{"contents": "write", "pull_requests": "write", "statuses": "read", "checks": "read", "issues": "read"}
	if len(perms) != len(want) {
		t.Fatalf("permissions = %v, want %v", perms, want)
	}
	for k, v := range want {
		if perms[k] != v {
			t.Fatalf("permissions = %v, want %v", perms, want)
		}
	}
}

func TestMintDepsToken_RefusesUnscoped(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unscoped mint reached the token endpoint: %s", r.URL.Path)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	tooMany := make([]string, 501)
	for i := range tooMany {
		tooMany[i] = "r"
	}
	for _, repos := range [][]string{nil, {""}, tooMany} {
		if _, _, err := c.MintDepsToken(context.Background(), 1, repos); err == nil {
			t.Fatalf("MintDepsToken(%d repos) must fail", len(repos))
		}
	}
}

func TestAppBotIdentity(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/app"):
			_, _ = w.Write([]byte(`{"slug":"kuso-app"}`))
		case strings.HasSuffix(r.URL.Path, "/users/kuso-app[bot]"):
			_, _ = w.Write([]byte(`{"login":"kuso-app[bot]","id":4242}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	for i := 0; i < 2; i++ {
		user, author, err := c.AppBotIdentity(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if user != "kuso-app[bot]" || author != "kuso-app[bot] <4242+kuso-app[bot]@users.noreply.github.com>" {
			t.Fatalf("identity = %q, %q", user, author)
		}
	}
	if calls != 2 {
		t.Fatalf("API calls = %d, want 2 (cached after first success)", calls)
	}
}

func TestMissingDepsPermissions(t *testing.T) {
	t.Parallel()
	const old = `"contents":"write","metadata":"read","pull_requests":"write","deployments":"write"`
	for _, c := range []struct {
		perms string
		want  []string
	}{
		{old + `,"statuses":"write","checks":"read","issues":"read"`, nil},
		{old + `,"statuses":"write","checks":"read"`, []string{"issues:read"}},
		{old + `,"statuses":"read","checks":"read","issues":"read"`, []string{"statuses:write"}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/app/installations/42") {
				t.Errorf("unexpected path: %q", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":42,"permissions":{` + c.perms + `}}`))
		}))
		got, err := testClient(t, srv.URL).MissingDepsPermissions(context.Background(), 42)
		srv.Close()
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Fatalf("{%s}: missing = %v, %v; want %v", c.perms, got, err, c.want)
		}
	}
}

// Every permission the token asks for must be checked beforehand, or
// GitHub refuses the token with a message that names none of them.
func TestDepsTokenPermissionsAreAllChecked(t *testing.T) {
	t.Parallel()
	var body struct{ Permissions map[string]string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()
	if _, _, err := testClient(t, srv.URL).MintDepsToken(context.Background(), 1, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	if len(body.Permissions) == 0 {
		t.Fatal("no permissions requested")
	}
	for perm, level := range body.Permissions {
		if !permissionCovers(depsPermissions[perm], level) {
			t.Errorf("the token asks for %s:%s, which is not checked", perm, level)
		}
	}
}

// Test clients must not reach api.github.com: the installation client and
// its token request follow the base URL too.
func TestInstallationClientFollowsBaseURL(t *testing.T) {
	t.Parallel()
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer srv.Close()
	if err := testClient(t, srv.URL).CheckRepoAccess(context.Background(), 5, "o", "r"); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("stub saw %v, want the token request and the repo", paths)
	}
}

func TestMintDepsToken_LeavesOutInaccessibleRepos(t *testing.T) {
	t.Parallel()
	status := http.StatusUnprocessableEntity
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Repositories []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if slices.Contains(body.Repositories, "gone") {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"for-` + strings.Join(body.Repositories, "+") + `","expires_at":"2099-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	ctx := context.Background()

	tok, missing, err := c.MintDepsToken(ctx, 1, []string{"web", "gone", "api"})
	if err != nil || tok != "for-web+api" || !slices.Equal(missing, []string{"gone"}) {
		t.Errorf("got %q, %v, %v", tok, missing, err)
	}
	if tok, missing, err = c.MintDepsToken(ctx, 1, []string{"gone"}); err != nil || tok != "" || !slices.Equal(missing, []string{"gone"}) {
		t.Errorf("only an inaccessible repo: got %q, %v, %v", tok, missing, err)
	}
	status = http.StatusBadGateway
	if _, missing, err = c.MintDepsToken(ctx, 1, []string{"web", "gone"}); err == nil || missing != nil {
		t.Errorf("a GitHub outage must fail, not drop repos: %v, %v", missing, err)
	}
}
