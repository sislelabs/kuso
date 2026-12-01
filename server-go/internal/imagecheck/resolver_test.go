package imagecheck

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var testDigest = "sha256:" + strings.Repeat("ab", 32)

func TestResolver_PrivateRegistryUsesPullSecretLogin(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"bearer", "basic"} {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, _ := r.BasicAuth()
			login := user == "ci" && pass == "pw"
			if r.URL.Path == "/token" {
				if !login {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"token":"tok"}`))
				return
			}
			if scheme == "bearer" && r.Header.Get("Authorization") != "Bearer tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",scope="x"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if scheme == "basic" && !login {
				w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/manifests/v2") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", testDigest)
		}))
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "https://")
		r := &Resolver{Checker: &Checker{HTTP: srv.Client()}}
		cfg := []byte(fmt.Sprintf(`{"auths":{%q:{"auth":%q}}}`, host, base64.StdEncoding.EncodeToString([]byte("ci:pw"))))
		if got := r.Resolve(context.Background(), host+"/acme/app", "v2", cfg); got.Status != Found || got.Digest != testDigest {
			t.Errorf("%s: %+v", scheme, got)
		}
		if got := r.Resolve(context.Background(), host+"/acme/app", "v3", cfg); got.Status != NotFound {
			t.Errorf("%s missing tag: %+v", scheme, got)
		}
		if got := r.Resolve(context.Background(), host+"/acme/app", "v2", nil); got.Status != Unknown {
			t.Errorf("%s anonymous: %+v", scheme, got)
		}
		other := []byte(`{"auths":{"ghcr.io":{"username":"ci","password":"pw"}}}`)
		if got := r.Resolve(context.Background(), host+"/acme/app", "v2", other); got.Status != Unknown {
			t.Errorf("%s: another registry's login was used: %+v", scheme, got)
		}
	}
}

func TestResolver_InClusterRegistry(t *testing.T) {
	t.Parallel()
	r := &Resolver{InClusterHost: "reg:5000", InCluster: func(_ context.Context, repo, tag string) (string, error) {
		switch {
		case repo != "acme/web":
			return "", errors.New("unexpected " + repo)
		case tag == "v1":
			return testDigest, nil
		}
		return "", nil
	}}
	if got := r.Resolve(context.Background(), "reg:5000/acme/web", "v1", nil); got.Status != Found || got.Digest != testDigest {
		t.Errorf("v1: %+v", got)
	}
	if got := r.Resolve(context.Background(), "reg:5000/acme/web", "v9", nil); got.Status != NotFound {
		t.Errorf("v9: %+v", got)
	}
}
