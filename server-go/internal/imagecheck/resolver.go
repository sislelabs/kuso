package imagecheck

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// Resolver looks a tag up before a deploy: the in-cluster registry through
// its own client, any other one over the v2 API with the pull secret's
// login when there is one.
type Resolver struct {
	Checker *Checker
	// InClusterHost is the in-cluster registry; InCluster resolves
	// "<project>/<service>" and a tag there ("" = no such tag).
	InClusterHost string
	InCluster     func(ctx context.Context, repo, tag string) (string, error)
	// InClusterArchs reads the image's CPU architectures there.
	InClusterArchs func(ctx context.Context, repo, tag string) ([]string, error)
}

// resolveTimeout bounds a lookup: it sits inside a deploy request.
const resolveTimeout = 6 * time.Second

// Resolve reports whether repository:tag exists and what it points at.
func (r *Resolver) Resolve(ctx context.Context, repository, tag string, dockerConfig []byte) Result {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	if rest, ok := strings.CutPrefix(repository, r.InClusterHost+"/"); ok && r.InClusterHost != "" {
		if r.InCluster == nil {
			return Result{Status: Unknown, Detail: "in-cluster registry not configured"}
		}
		dg, err := r.InCluster(ctx, rest, tag)
		switch {
		case err != nil:
			return Result{Status: Unknown, Detail: "couldn't reach the in-cluster registry"}
		case dg == "":
			return Result{Status: NotFound, Detail: "the in-cluster registry has no tag " + tag + " for " + rest}
		}
		return Result{Status: Found, Digest: dg}
	}
	ref, err := ParseRef(repository, tag)
	if err != nil {
		return Result{Status: Unknown, Detail: err.Error()}
	}
	c := r.Checker
	if c == nil {
		c = &Checker{}
	}
	return c.CheckAuth(ctx, ref, credFor(dockerConfig, ref.Host))
}

// credFor reads host's login out of a .dockerconfigjson.
func credFor(dockerConfig []byte, host string) *Cred {
	var cfg struct {
		Auths map[string]struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Auth     string `json:"auth"`
		} `json:"auths"`
	}
	if len(dockerConfig) == 0 || json.Unmarshal(dockerConfig, &cfg) != nil {
		return nil
	}
	for key, a := range cfg.Auths {
		if registryHost(key) != registryHost(host) {
			continue
		}
		if a.Username == "" && a.Auth != "" {
			raw, err := base64.StdEncoding.DecodeString(a.Auth)
			if err != nil {
				return nil
			}
			a.Username, a.Password, _ = strings.Cut(string(raw), ":")
		}
		if a.Username == "" {
			return nil
		}
		return &Cred{Username: a.Username, Password: a.Password}
	}
	return nil
}

func registryHost(key string) string {
	key = strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://")
	key, _, _ = strings.Cut(key, "/")
	switch key {
	case "docker.io", "index.docker.io", "registry-1.docker.io":
		return "docker.io"
	}
	return strings.ToLower(key)
}
