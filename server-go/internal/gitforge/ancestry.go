package gitforge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"kuso/server/internal/kube"
)

// githubAPI is GitHub's REST root; tests point it at a fake.
var githubAPI = "https://api.github.com"

// giteaHistoryPages is how far back a Gitea commit listing is read (50 a
// page) when looking for an ancestor.
const giteaHistoryPages = 2

// IsAncestor reports whether commit ancestor is descendant or part of its
// history, for a repo no GitHub App covers: it asks the host's REST API
// with the service's stored token. true is certain. false means the host
// did not show it: Gitea is only asked for descendant's most recent
// commits. provider is the service's spec.repo.provider, "" to go by the
// URL.
func IsAncestor(ctx context.Context, repoURL, provider, token, ancestor, descendant string) (bool, error) {
	if ancestor == "" || descendant == "" {
		return false, errors.New("ancestry needs two commits")
	}
	if sameCommit(ancestor, descendant) {
		return true, nil
	}
	root, path, err := repoAPI(repoURL)
	if err != nil {
		return false, err
	}
	host := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(root, "https://"), "http://"))
	switch {
	case host == "github.com":
		return githubIsAncestor(ctx, path, token, ancestor, descendant)
	case host == "bitbucket.org":
		return false, errors.New("ancestry is not read from Bitbucket")
	case kube.RepoProviderForRef(&kube.KusoRepoRef{URL: repoURL, Provider: provider}) == kube.ProviderGitLab:
		return gitlabIsAncestor(ctx, root, path, token, ancestor, descendant)
	}
	on, err := giteaIsAncestor(ctx, root, path, token, ancestor, descendant)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 404 {
		// A self-hosted GitLab whose host name doesn't say so.
		if on, glErr := gitlabIsAncestor(ctx, root, path, token, ancestor, descendant); glErr == nil {
			return on, nil
		}
	}
	return on, err
}

// sameCommit compares two SHAs of which either may be abbreviated.
func sameCommit(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

func githubIsAncestor(ctx context.Context, path, token, ancestor, descendant string) (bool, error) {
	var auth map[string]string
	if token != "" {
		auth = map[string]string{"Authorization": "Bearer " + token}
	}
	var out struct {
		Status string `json:"status"`
	}
	u := fmt.Sprintf("%s/repos/%s/compare/%s...%s", githubAPI, path, url.PathEscape(ancestor), url.PathEscape(descendant))
	if _, err := call(ctx, "GET", u, auth, nil, &out); err != nil {
		return false, err
	}
	return out.Status == "ahead" || out.Status == "identical", nil
}

func gitlabIsAncestor(ctx context.Context, root, path, token, ancestor, descendant string) (bool, error) {
	g := &GitLab{root: root, path: path, token: token}
	var base struct {
		ID string `json:"id"`
	}
	q := url.Values{"refs[]": {ancestor, descendant}}
	if _, err := call(ctx, "GET", g.api("/repository/merge_base?"+q.Encode()), g.auth(), nil, &base); err != nil {
		return false, err
	}
	return sameCommit(base.ID, ancestor), nil
}

func giteaIsAncestor(ctx context.Context, root, path, token, ancestor, descendant string) (bool, error) {
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || strings.Contains(repo, "/") {
		return false, fmt.Errorf("repo path %q is not owner/name", path)
	}
	g := &Gitea{root: root, owner: owner, repo: repo, token: token}
	for page := 1; page <= giteaHistoryPages; page++ {
		var batch []struct {
			SHA string `json:"sha"`
		}
		rest := fmt.Sprintf("/commits?sha=%s&limit=50&page=%d&stat=false&verification=false&files=false", url.QueryEscape(descendant), page)
		hdr, err := call(ctx, "GET", g.api(rest), g.auth(), nil, &batch)
		if err != nil {
			return false, err
		}
		for _, c := range batch {
			if sameCommit(c.SHA, ancestor) {
				return true, nil
			}
		}
		if len(batch) == 0 || hdr.Get("X-HasMore") == "false" {
			break
		}
	}
	return false, nil
}
