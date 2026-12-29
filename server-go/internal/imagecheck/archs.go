package imagecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ManifestArchs reads the CPU architectures out of a manifest. An index
// names them itself; a single image names only its config blob, returned
// for the caller to fetch and pass to ConfigArchs. Attestation entries
// ("unknown/unknown") are not images.
func ManifestArchs(body []byte) (archs []string, configDigest string) {
	var m struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Manifests []struct {
			Platform struct {
				Architecture string `json:"architecture"`
				OS           string `json:"os"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if json.Unmarshal(body, &m) != nil {
		return nil, ""
	}
	for _, e := range m.Manifests {
		if a := e.Platform.Architecture; a != "" && a != "unknown" && (e.Platform.OS == "" || e.Platform.OS == "linux") {
			archs = append(archs, nodeArch(a))
		}
	}
	slices.Sort(archs)
	return slices.Compact(archs), m.Config.Digest
}

// nodeArch is the node architecture that runs an image built for a: amd64
// nodes run 32-bit x86 images, and no node calls itself 386.
func nodeArch(a string) string {
	if a == "386" {
		return "amd64"
	}
	return a
}

// ConfigArchs reads the architecture out of an image config blob.
func ConfigArchs(body []byte) []string {
	var c struct {
		Architecture string `json:"architecture"`
	}
	if json.Unmarshal(body, &c) != nil || c.Architecture == "" {
		return nil
	}
	return []string{nodeArch(c.Architecture)}
}

// Archs returns the architectures ref runs on.
func (c *Checker) Archs(ctx context.Context, ref Ref, cred *Cred) ([]string, error) {
	base := url.URL{Scheme: "https", Host: ref.Host, Path: "/v2/" + ref.Repo}
	var auth func(*http.Request)
	get := func(path string) ([]byte, error) {
		for attempt := 0; ; attempt++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String()+path, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Accept", manifestAccept)
			if auth != nil {
				auth(req)
			}
			res, err := c.client().Do(req)
			if err != nil {
				return nil, err
			}
			body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
			_ = res.Body.Close()
			if err != nil {
				return nil, err
			}
			if res.StatusCode == http.StatusUnauthorized && attempt == 0 {
				if auth, err = c.authorize(ctx, res.Header.Get("WWW-Authenticate"), cred); err != nil {
					return nil, err
				}
				continue
			}
			if res.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("%s answered %d", ref.Host, res.StatusCode)
			}
			return body, nil
		}
	}
	body, err := get("/manifests/" + ref.Tag)
	if err != nil {
		return nil, err
	}
	archs, config := ManifestArchs(body)
	if len(archs) > 0 || !ValidDigest(config) {
		return archs, nil
	}
	if body, err = get("/blobs/" + config); err != nil {
		return nil, err
	}
	return ConfigArchs(body), nil
}

// Archs returns the architectures repository:tag runs on, or nil when the
// registry doesn't say in time.
func (r *Resolver) Archs(ctx context.Context, repository, tag string, dockerConfig []byte) []string {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	if rest, ok := strings.CutPrefix(repository, r.InClusterHost+"/"); ok && r.InClusterHost != "" {
		if r.InClusterArchs == nil {
			return nil
		}
		archs, err := r.InClusterArchs(ctx, rest, tag)
		if err != nil {
			return nil
		}
		return archs
	}
	ref, err := ParseRef(repository, tag)
	if err != nil {
		return nil
	}
	c := r.Checker
	if c == nil {
		c = &Checker{}
	}
	archs, err := c.Archs(ctx, ref, credFor(dockerConfig, ref.Host))
	if err != nil {
		return nil
	}
	return archs
}
