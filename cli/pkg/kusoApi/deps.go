package kusoApi

import (
	"net/url"

	"github.com/go-resty/resty/v2"
)

// BumpPR is one open Renovate PR. State is green, red or waiting; Reason
// is the first failing check's description when red.
type BumpPR struct {
	Project  string `json:"project"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	HeadRef  string `json:"headRef"`
	SHA      string `json:"sha"`
	Major    bool   `json:"major"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	OpenedAt string `json:"openedAt"`
}

// DepsRepoError is a repo whose PRs couldn't be read, or that gets none
// because its GitHub App installation lacks a permission.
type DepsRepoError struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
	Error   string `json:"error"`
}

// DepsPRList is the GET /api/deps/prs response.
type DepsPRList struct {
	PRs    []BumpPR        `json:"prs"`
	Errors []DepsRepoError `json:"errors"`
}

// ListDepsPRs lists open bump PRs, optionally for one project and only
// the red ones.
func (k *KusoClient) ListDepsPRs(project string, failing bool) (*resty.Response, error) {
	q := url.Values{}
	if project != "" {
		q.Set("project", project)
	}
	if failing {
		q.Set("failing", "true")
	}
	path := "/api/deps/prs"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return k.client.Get(path)
}

// RunDeps queues a Renovate run for every project (project ""), one
// project, or the repo of one service in it. The server answers 202; the
// leader starts it on its next tick.
func (k *KusoClient) RunDeps(project, service string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"project": project, "service": service})
	return k.client.Post("/api/deps/run")
}
