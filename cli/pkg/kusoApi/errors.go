package kusoApi

import (
	"net/url"

	"github.com/go-resty/resty/v2"
)

// ErrorCounts is one service's error totals over the window.
type ErrorCounts struct {
	Occurrences int64  `json:"occurrences"`
	Groups      int64  `json:"groups"`
	LastSeen    string `json:"lastSeen"`
}

// FleetErrorSummary is the GET /api/errors/summary response: project →
// service → counts. Failed projects could not be read and are absent from
// Projects.
type FleetErrorSummary struct {
	Since    string                            `json:"since"`
	Projects map[string]map[string]ErrorCounts `json:"projects"`
	Failed   []string                          `json:"failed"`
}

// GetFleetErrorSummary reads every visible project's error counts. Empty
// since and env mean the server defaults (24h, every env).
func (k *KusoClient) GetFleetErrorSummary(since, env string) (*resty.Response, error) {
	q := url.Values{}
	if since != "" {
		q.Set("since", since)
	}
	if env != "" {
		q.Set("env", env)
	}
	path := "/api/errors/summary"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return k.client.Get(path)
}
