package registrybackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const manifestAccept = "application/vnd.docker.distribution.manifest.v2+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.oci.image.index.v1+json"

// HTTPRegistry talks to a registry over the v2 API. HTTP must authenticate
// itself and must not time out: a layer can take minutes.
type HTTPRegistry struct {
	Base string // http://host:port
	HTTP *http.Client
}

func (r *HTTPRegistry) do(ctx context.Context, method, target string, body io.Reader, set func(*http.Request)) (*http.Response, error) {
	if !strings.HasPrefix(target, "http") {
		target = r.Base + target
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("registry request: %w", err)
	}
	if set != nil {
		set(req)
	}
	res, err := r.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	return res, nil
}

// answered closes a response that carries no wanted body and turns its
// status into an error.
func answered(res *http.Response, what string, ok ...int) error {
	defer res.Body.Close()
	for _, s := range ok {
		if res.StatusCode == s {
			return nil
		}
	}
	if res.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s: %w", what, ErrNotInRegistry)
	}
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	return fmt.Errorf("%s: the registry answered %d %s", what, res.StatusCode, strings.TrimSpace(string(msg)))
}

func (r *HTTPRegistry) Manifest(ctx context.Context, repo, ref string) ([]byte, string, string, error) {
	what := repo + ":" + ref
	res, err := r.do(ctx, http.MethodGet, "/v2/"+repo+"/manifests/"+ref, nil, func(q *http.Request) { q.Header.Set("Accept", manifestAccept) })
	if err != nil {
		return nil, "", "", err
	}
	if res.StatusCode != http.StatusOK {
		return nil, "", "", answered(res, what)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, "", "", fmt.Errorf("read %s: %w", what, err)
	}
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if strings.HasPrefix(ref, "sha256:") && ref != digest {
		return nil, "", "", fmt.Errorf("%s is damaged in the registry: its content is %s", what, digest)
	}
	return body, res.Header.Get("Content-Type"), digest, nil
}

func (r *HTTPRegistry) BlobSize(ctx context.Context, repo, digest string) (int64, error) {
	res, err := r.do(ctx, http.MethodHead, "/v2/"+repo+"/blobs/"+digest, nil, nil)
	if err != nil {
		return 0, err
	}
	return res.ContentLength, answered(res, digest, http.StatusOK)
}

func (r *HTTPRegistry) HasBlob(ctx context.Context, repo, digest string) (bool, error) {
	_, err := r.BlobSize(ctx, repo, digest)
	if errors.Is(err, ErrNotInRegistry) {
		return false, nil
	}
	return err == nil, err
}

func (r *HTTPRegistry) Blob(ctx context.Context, repo, digest string) (io.ReadCloser, error) {
	res, err := r.do(ctx, http.MethodGet, "/v2/"+repo+"/blobs/"+digest, nil, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, answered(res, digest)
	}
	return res.Body, nil
}

func (r *HTTPRegistry) PushBlob(ctx context.Context, repo, digest, from string, size int64, open func() (io.ReadCloser, error)) error {
	start := "/v2/" + repo + "/blobs/uploads/"
	if from != "" {
		start += "?" + url.Values{"mount": {digest}, "from": {from}}.Encode()
	}
	res, err := r.do(ctx, http.MethodPost, start, nil, nil)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusCreated {
		return answered(res, digest, http.StatusCreated)
	}
	if err := answered(res, "start upload", http.StatusAccepted); err != nil {
		return err
	}
	loc, err := res.Request.URL.Parse(res.Header.Get("Location"))
	if err != nil {
		return fmt.Errorf("registry upload location: %w", err)
	}
	q := loc.Query()
	q.Set("digest", digest)
	loc.RawQuery = q.Encode()
	src, err := open()
	if err != nil {
		return err
	}
	defer src.Close()
	// The registry checks the digest before it keeps the blob.
	res, err = r.do(ctx, http.MethodPut, loc.String(), io.NopCloser(src), func(q *http.Request) {
		q.ContentLength = size
		q.Header.Set("Content-Type", "application/octet-stream")
		q.Header.Set("Content-Length", strconv.FormatInt(size, 10))
	})
	if err != nil {
		return err
	}
	return answered(res, "upload "+digest, http.StatusCreated)
}

func (r *HTTPRegistry) PushManifest(ctx context.Context, repo, ref, mediaType string, body []byte) error {
	res, err := r.do(ctx, http.MethodPut, "/v2/"+repo+"/manifests/"+ref, bytes.NewReader(body), func(q *http.Request) { q.Header.Set("Content-Type", mediaType) })
	if err != nil {
		return err
	}
	return answered(res, "push "+repo+":"+ref, http.StatusCreated, http.StatusOK)
}
