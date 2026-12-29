package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gogithub "github.com/google/go-github/v66/github"

	"kuso/server/internal/builds"
)

// Client owns the App-level transport (signed by the kuso App's PEM)
// and a memoised set of per-installation transports.
//
// The installation transports cache their own tokens (1h TTL refreshed
// transparently by ghinstallation), so callers should NOT build a new
// transport per request. We keep them in transports keyed by
// installationID and never evict — installations are O(10) for any
// realistic kuso instance, and ghinstallation is the right layer to
// invalidate from anyway.
type Client struct {
	cfg *Config

	appTransport http.RoundTripper

	// baseURL, when non-empty, overrides the API base URL of every client
	// and token request. Production leaves it empty (→ api.github.com);
	// tests point it at an httptest server.
	baseURL string

	mu         sync.Mutex
	transports map[int64]http.RoundTripper

	botMu     sync.Mutex
	botUser   string
	botAuthor string
}

// NewClient returns a *Client for the given config. Returns (nil, nil)
// when cfg is not configured — callers should check.
func NewClient(cfg *Config) (*Client, error) {
	if !cfg.IsConfigured() {
		return nil, nil
	}
	app, err := ghinstallation.NewAppsTransport(http.DefaultTransport, cfg.AppID, cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("github: app transport: %w", err)
	}
	return &Client{
		cfg:          cfg,
		appTransport: app,
		transports:   map[int64]http.RoundTripper{},
	}, nil
}

// apiTimeout bounds every GitHub API call (MED-4, DEAD-1): callers on a
// poller ctx have no deadline of their own.
const apiTimeout = 30 * time.Second

// App returns a go-github client signed with the App JWT. Use for
// App-level calls only (e.g. ListInstallations).
func (c *Client) App() *gogithub.Client {
	return c.apiClient(c.appTransport)
}

func (c *Client) apiClient(rt http.RoundTripper) *gogithub.Client {
	cli := gogithub.NewClient(&http.Client{Transport: rt, Timeout: apiTimeout})
	if c.baseURL != "" {
		// WithEnterpriseURLs normalises the trailing-slash / /api/v3 quirks;
		// on parse failure we keep the default rather than panic.
		if ec, err := cli.WithEnterpriseURLs(c.baseURL, c.baseURL); err == nil {
			cli = ec
		}
	}
	return cli
}

// Installation returns a go-github client whose transport carries an
// installation token for installationID (refreshed automatically).
func (c *Client) Installation(installationID int64) (*gogithub.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.transports[installationID]
	if !ok {
		var err error
		if t, err = c.newInstallationTransport(installationID); err != nil {
			return nil, err
		}
	}
	return c.apiClient(t), nil
}

// newInstallationTransport builds and caches the transport. Holds c.mu.
func (c *Client) newInstallationTransport(installationID int64) (*ghinstallation.Transport, error) {
	itr, err := ghinstallation.New(http.DefaultTransport, c.cfg.AppID, installationID, c.cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("github: installation transport: %w", err)
	}
	if c.baseURL != "" {
		itr.BaseURL = c.baseURL
	}
	c.transports[installationID] = itr
	return itr, nil
}

// MintInstallationToken returns a fresh installation token for the given
// id, scoped to the WHOLE installation. Used by callers that legitimately
// need installation-wide access.
//
// SECURITY: prefer MintRepoScopedToken for the build clone path — an
// installation-wide token mounted into a build pod grants read (and, per
// the App's permissions, write) access to EVERY repo in the installation,
// so a compromised/hostile build (fork-PR RCE, malicious dependency) could
// exfiltrate or tamper with sibling repos. Repo-scoping shrinks that blast
// radius to the single repo actually being built.
func (c *Client) MintInstallationToken(ctx context.Context, installationID int64) (string, error) {
	itr, err := c.installationTransport(installationID)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	tok, err := itr.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("github: mint token: %w", err)
	}
	return tok, nil
}

// MintRepoScopedToken mints an installation token restricted to a SINGLE
// repository (owner/repo) via the GitHub API's repository_ids/Repositories
// option, with contents:read only. The resulting token can clone that one
// repo and nothing else in the installation.
//
// This is the token the build clone/buildpacks containers should carry:
// a build pod is untrusted execution (arbitrary code from the repo + its
// dependencies, and — when fork previews are enabled — from an untrusted
// author), so its credentials must not reach sibling repos.
//
// Scoping is done off the App-JWT transport (Apps.CreateInstallationToken),
// NOT the cached ghinstallation transport, because ghinstallation.Token()
// always mints installation-wide. There is no installation-wide fallback.
// also adds more repos of owner to the ones the token can read.
func (c *Client) MintRepoScopedToken(ctx context.Context, installationID int64, owner, repo string, also ...string) (string, error) {
	return c.mintRepoToken(ctx, installationID, owner, repo, &gogithub.InstallationPermissions{Contents: gogithub.String("read")}, also...)
}

// MintRepoPushToken mints a token restricted to the single repo owner/repo
// with contents:write + pull_requests:write and nothing else: enough to
// push a fix branch and open a PR for it, not to touch sibling repos.
// Used by the incident agent's implement phase.
func (c *Client) MintRepoPushToken(ctx context.Context, installationID int64, owner, repo string) (string, error) {
	return c.mintRepoToken(ctx, installationID, owner, repo, &gogithub.InstallationPermissions{
		Contents:     gogithub.String("write"),
		PullRequests: gogithub.String("write"),
	})
}

func (c *Client) mintRepoToken(ctx context.Context, installationID int64, owner, repo string, perms *gogithub.InstallationPermissions, also ...string) (string, error) {
	if owner == "" || repo == "" {
		return "", errors.New("github: repo-scoped token needs owner and repo")
	}
	app := c.App()
	tok, _, err := app.Apps.CreateInstallationToken(ctx, installationID, &gogithub.InstallationTokenOptions{
		Repositories: append([]string{repo}, also...),
		Permissions:  perms,
	})
	if err != nil {
		if len(also) > 0 {
			return "", fmt.Errorf("github: mint token for %s/%s and its private submodules %s (is the App installed on each?): %w", owner, repo, strings.Join(also, ", "), err)
		}
		return "", fmt.Errorf("github: mint repo-scoped token for %s/%s: %w", owner, repo, err)
	}
	return tok.GetToken(), nil
}

// maxTokenRepos is GitHub's cap on the repositories list of an
// installation access token request.
const maxTokenRepos = 500

// MintDepsToken mints a token for the Renovate run of one installation,
// restricted to repos (bare names, same owner) with exactly the
// permissions Renovate needs to push branches, open PRs and read checks.
// GitHub refuses the whole request over one repo the installation can't
// reach, so those are found and left out; they come back in inaccessible,
// with an empty token when none is left.
func (c *Client) MintDepsToken(ctx context.Context, installationID int64, repos []string) (token string, inaccessible []string, err error) {
	if len(repos) == 0 || len(repos) > maxTokenRepos {
		return "", nil, fmt.Errorf("github: deps token needs 1-%d repos, got %d", maxTokenRepos, len(repos))
	}
	for _, r := range repos {
		if r == "" {
			return "", nil, errors.New("github: deps token repo name is empty")
		}
	}
	token, refused, err := c.mintDepsToken(ctx, installationID, repos)
	if err != nil || !refused {
		return token, nil, err
	}
	if len(repos) == 1 {
		return "", repos, nil
	}
	var rest []string
	for _, r := range repos {
		_, refused, err := c.mintDepsToken(ctx, installationID, []string{r})
		if err != nil {
			return "", nil, err
		}
		if refused {
			inaccessible = append(inaccessible, r)
		} else {
			rest = append(rest, r)
		}
	}
	if len(rest) == 0 {
		return "", inaccessible, nil
	}
	token, refused, err = c.mintDepsToken(ctx, installationID, rest)
	if err == nil && refused {
		err = fmt.Errorf("github: deps token for installation %d refused for repos that are accessible one by one", installationID)
	}
	return token, inaccessible, err
}

// mintDepsToken is one token request; refused = GitHub answered 422.
func (c *Client) mintDepsToken(ctx context.Context, installationID int64, repos []string) (token string, refused bool, err error) {
	tok, resp, err := c.App().Apps.CreateInstallationToken(ctx, installationID, &gogithub.InstallationTokenOptions{
		Repositories: repos,
		Permissions: &gogithub.InstallationPermissions{
			Contents:     gogithub.String("write"),
			PullRequests: gogithub.String("write"),
			Statuses:     gogithub.String("read"),
			Checks:       gogithub.String("read"),
			// Renovate's repo query always reads the bot's issues; without
			// this every private repo fails with platform-unknown-error.
			Issues: gogithub.String("read"),
		},
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnprocessableEntity {
			return "", true, nil
		}
		return "", false, fmt.Errorf("github: mint deps token for installation %d: %w", installationID, err)
	}
	return tok.GetToken(), false, nil
}

// AppBotIdentity returns the App's bot login ("<slug>[bot]") and the git
// author GitHub attributes to it, cached after the first success.
func (c *Client) AppBotIdentity(ctx context.Context) (username, gitAuthor string, err error) {
	c.botMu.Lock()
	defer c.botMu.Unlock()
	if c.botUser != "" {
		return c.botUser, c.botAuthor, nil
	}
	app, _, err := c.App().Apps.Get(ctx, "")
	if err != nil {
		return "", "", fmt.Errorf("github: get app: %w", err)
	}
	if app.GetSlug() == "" {
		return "", "", errors.New("github: app has no slug")
	}
	login := app.GetSlug() + "[bot]"
	// GET /users is not an App-JWT endpoint; it is public.
	user, _, err := c.apiClient(nil).Users.Get(ctx, login)
	if err != nil {
		return "", "", fmt.Errorf("github: get bot user %s: %w", login, err)
	}
	c.botUser = login
	c.botAuthor = fmt.Sprintf("%s <%d+%s@users.noreply.github.com>", login, user.GetID(), login)
	return c.botUser, c.botAuthor, nil
}

// installationTransport returns the cached *ghinstallation.Transport for
// installationID (constructing it on first use).
func (c *Client) installationTransport(installationID int64) (*ghinstallation.Transport, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.transports[installationID]; ok {
		if itr, ok := t.(*ghinstallation.Transport); ok {
			return itr, nil
		}
		return nil, errors.New("github: cached transport is not *ghinstallation.Transport")
	}
	return c.newInstallationTransport(installationID)
}

// CheckRepoAccess does a HEAD-like preflight: GET /repos/{owner}/{repo}
// via the installation transport. Returns nil when the App can read
// the repo, ErrRepoNotFound on 404, ErrRepoForbidden on 403,
// ErrRateLimited on a rate limit (which is a 403 too), and the raw error
// for other failures (network, 5xx, etc.).
//
// Why HEAD-like and not git ls-remote: ls-remote needs the kaniko Job
// to spin up + fail, which costs ~30-60s of pod schedule + image pull
// + clone before we know the repo is unreachable. This is one HTTP
// round-trip, ~150ms.
func (c *Client) CheckRepoAccess(ctx context.Context, installationID int64, owner, repo string) error {
	_, _, err := c.LookupRepo(ctx, installationID, owner, repo)
	return err
}

// LookupRepo is CheckRepoAccess that also returns the repository's GitHub id
// and present full name. GitHub answers for a repo that was renamed or moved
// under its old name, until another one takes that name. Installation 0
// asks without credentials, which only finds public repos.
func (c *Client) LookupRepo(ctx context.Context, installationID int64, owner, repo string) (id int64, fullName string, err error) {
	cli := c.apiClient(nil)
	if installationID != 0 {
		if cli, err = c.Installation(installationID); err != nil {
			return 0, "", err
		}
	}
	r, resp, err := cli.Repositories.Get(ctx, owner, repo)
	if err != nil {
		// GitHub refuses a token for an installation that was removed (404)
		// or suspended (403) before the repo is even asked for.
		var mint *ghinstallation.HTTPError
		if resp == nil && errors.As(err, &mint) && mint.Response != nil {
			resp = &gogithub.Response{Response: mint.Response}
		}
		return 0, "", classifyAPIError("github: get repo", resp, err)
	}
	return r.GetID(), r.GetFullName(), nil
}

// repoRefusal is GitHub's definite answer that a repo can't be read.
type repoRefusal string

func (e repoRefusal) Error() string        { return string(e) }
func (e repoRefusal) Is(target error) bool { return target == builds.ErrNoRepoAccess }

// ErrRepoNotFound is returned by CheckRepoAccess when the App
// installation has no record of the requested repo. Most often
// because the owner removed the repo from the installation, the
// repo was deleted/renamed, or the App was never installed on the
// owner's account.
var ErrRepoNotFound error = repoRefusal("github: repo not found or app has no access")

// ErrRepoForbidden is returned when the App's installation is
// suspended OR the App lacks the required scopes for the repo.
// Less common than ErrRepoNotFound — usually a config issue on the
// GitHub side that an admin needs to look at.
var ErrRepoForbidden error = repoRefusal("github: app installation forbidden from accessing repo")

// ResolveBranchSHA returns the head commit SHA for owner/repo at the
// given branch via the installation client. Empty string + no error
// means the branch was not found.
func (c *Client) ResolveBranchSHA(ctx context.Context, installationID int64, owner, repo, branch string) (string, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return "", err
	}
	br, _, err := cli.Repositories.GetBranch(ctx, owner, repo, branch, 1)
	if err != nil {
		return "", fmt.Errorf("github: get branch: %w", err)
	}
	if br == nil || br.Commit == nil || br.Commit.SHA == nil {
		return "", nil
	}
	return *br.Commit.SHA, nil
}

// CommitOnBranch reports whether sha is branch's head or one of its
// ancestors. A commit that only exists through a fork's PR ref (GitHub
// serves those from the base repo too) compares as "diverged" or
// "behind", so it is refused.
func (c *Client) CommitOnBranch(ctx context.Context, installationID int64, owner, repo, branch, sha string) (bool, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return false, err
	}
	cmp, _, err := cli.Repositories.CompareCommits(ctx, owner, repo, sha, branch, &gogithub.ListOptions{PerPage: 1})
	if err != nil {
		var ge *gogithub.ErrorResponse
		if errors.As(err, &ge) && ge.Response != nil && ge.Response.StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("github: compare commits: %w", err)
	}
	switch cmp.GetStatus() {
	case "ahead", "identical":
		return true, nil
	}
	return false, nil
}

// HasWriteAccess reports whether login may push to owner/repo (admin,
// maintain or write). Someone GitHub doesn't know there has none.
func (c *Client) HasWriteAccess(ctx context.Context, installationID int64, owner, repo, login string) (bool, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return false, err
	}
	lvl, _, err := cli.Repositories.GetPermissionLevel(ctx, owner, repo, login)
	if err != nil {
		var ge *gogithub.ErrorResponse
		if errors.As(err, &ge) && ge.Response != nil && ge.Response.StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("github: permission of %s on %s/%s: %w", login, owner, repo, err)
	}
	switch lvl.GetPermission() {
	case "admin", "write":
		return true, nil
	}
	return false, nil
}

// GetFile fetches a single file from a repo at a ref via the GitHub
// Contents API. Returns ok=false on a 404 (the file does not exist —
// the common, non-error case). The base64 content is decoded for the
// caller. A directory path, or any non-2xx other than 404, is an
// error.
func (c *Client) GetFile(ctx context.Context, installationID int64, owner, repo, ref, path string) ([]byte, bool, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return nil, false, err
	}
	fileContent, _, resp, err := cli.Repositories.GetContents(ctx, owner, repo, path, &gogithub.RepositoryContentGetOptions{Ref: ref})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("github: get contents %s: %w", path, err)
	}
	if fileContent == nil {
		// path resolved to a directory, not a file.
		return nil, false, fmt.Errorf("github: %s is not a file", path)
	}
	decoded, err := fileContent.GetContent()
	if err != nil {
		return nil, false, fmt.Errorf("github: decode contents %s: %w", path, err)
	}
	return []byte(decoded), true, nil
}

// CachedInstallation is the wire shape returned to /api/github/installations.
type CachedInstallation struct {
	ID           int64     `json:"id"`
	AccountLogin string    `json:"accountLogin"`
	AccountType  string    `json:"accountType"`
	AccountID    int64     `json:"accountId"`
	UpdatedAt    time.Time `json:"updatedAt"`
	// Suspended installations get no tokens.
	Suspended bool `json:"suspended,omitempty"`
}

// CachedRepo is the wire shape stored in GithubInstallation.repositoriesJson.
type CachedRepo struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	FullName      string     `json:"fullName"`
	Private       bool       `json:"private"`
	DefaultBranch string     `json:"defaultBranch"`
	PushedAt      *time.Time `json:"pushedAt,omitempty"`
}

// FetchInstallations enumerates every installation visible to the App.
// Used by the install-callback flow + a manual "refresh" admin action.
func (c *Client) FetchInstallations(ctx context.Context) ([]CachedInstallation, error) {
	cli := c.App()
	out := []CachedInstallation{}
	page := 1
	for {
		insts, resp, err := cli.Apps.ListInstallations(ctx, &gogithub.ListOptions{Page: page, PerPage: 100})
		if err != nil {
			return nil, fmt.Errorf("github: list installations: %w", err)
		}
		for _, ins := range insts {
			if ins.GetID() == 0 {
				continue
			}
			out = append(out, CachedInstallation{
				ID:           ins.GetID(),
				AccountLogin: ins.GetAccount().GetLogin(),
				AccountType:  ins.GetAccount().GetType(),
				AccountID:    ins.GetAccount().GetID(),
				UpdatedAt:    time.Now(),
				Suspended:    ins.SuspendedAt != nil,
			})
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		page = resp.NextPage
	}
}

// FetchInstallationRepos pages through every repo accessible to the
// installation.
func (c *Client) FetchInstallationRepos(ctx context.Context, installationID int64) ([]CachedRepo, error) {
	cli, err := c.Installation(installationID)
	if err != nil {
		return nil, err
	}
	out := []CachedRepo{}
	page := 1
	for {
		repos, resp, err := cli.Apps.ListRepos(ctx, &gogithub.ListOptions{Page: page, PerPage: 100})
		if err != nil {
			return nil, fmt.Errorf("github: list repos: %w", err)
		}
		for _, r := range repos.Repositories {
			out = append(out, CachedRepo{
				ID:            r.GetID(),
				Name:          r.GetName(),
				FullName:      r.GetFullName(),
				Private:       r.GetPrivate(),
				DefaultBranch: r.GetDefaultBranch(),
				PushedAt:      pushedAt(r),
			})
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		page = resp.NextPage
	}
}

func pushedAt(r *gogithub.Repository) *time.Time {
	t := r.GetPushedAt().Time
	if t.IsZero() {
		return nil
	}
	return &t
}
