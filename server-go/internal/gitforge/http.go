// Package gitforge talks to self-hosted git hosts kuso has no App for
// (GitLab, Gitea, Forgejo) with the token a service stores for cloning:
// merge/pull request events from deploy hooks become previews, and
// commit statuses and CI state flow through their REST APIs.
package gitforge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"kuso/server/internal/httpx"
	"kuso/server/internal/kube"
)

// httpClient sends the service's stored token, so it may not reach private
// or reserved addresses (unless KUSO_ALLOW_PRIVATE_OUTBOUND) or follow a
// redirect to another host.
var httpClient = httpx.SSRFSafeNoRedirectClient(15 * time.Second)

// maxListPages bounds every paged listing (100 per page).
const maxListPages = 30

// repoAPI splits a clone URL into the host's web root and the repo path:
// https://gitlab.acme.com/group/sub/app.git → (https://gitlab.acme.com,
// group/sub/app). Credentials and scp syntax are dropped.
func repoAPI(repoURL string) (root, path string, err error) {
	id := kube.RepoIdentity(repoURL)
	host, path, ok := strings.Cut(id, "/")
	if !ok || host == "" || path == "" || strings.HasPrefix(id, "invalid:") {
		return "", "", fmt.Errorf("repo URL %q has no host/path", kube.StripRepoURLCredentials(repoURL))
	}
	scheme := "https://"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(repoURL)), "http://") {
		// The token would travel in the clear: only for hosts on a private
		// network the operator allowed.
		if !httpx.PrivateOutboundAllowed() {
			return "", "", fmt.Errorf("repo URL %q is plain http; kuso sends the stored token only over https", kube.StripRepoURLCredentials(repoURL))
		}
		scheme = "http://"
	}
	return scheme + host, path, nil
}

// IsUnauthorized reports whether err is the host refusing the token (401
// or 403): a deploy token, or one without the api scope.
func IsUnauthorized(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403)
}

// apiError is a non-2xx answer.
type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("status %d: %s", e.Status, e.Body)
}

// call sends one API request. out (may be nil) receives the JSON body; the
// response headers are returned for paging.
func call(ctx context.Context, method, url string, auth map[string]string, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	for k, v := range auth {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.Header, &apiError{Status: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
			return resp.Header, fmt.Errorf("decode %s: %w", url, err)
		}
	}
	return resp.Header, nil
}

// flexTime decodes the timestamp shapes hosts send: RFC 3339, and
// GitLab's older "2006-01-02 15:04:05 UTC".
type flexTime struct{ time.Time }

func (t *flexTime) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil || s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if v, err := time.Parse(layout, s); err == nil {
			t.Time = v
			return nil
		}
	}
	return nil
}
