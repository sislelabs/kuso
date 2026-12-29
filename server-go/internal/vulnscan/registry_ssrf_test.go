package vulnscan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A registry names its own token service, so the lookup must not reach
// anything inside the cluster.
func TestPublicDigests_RefusesInternalAddresses(t *testing.T) {
	t.Parallel()
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	resp, err := PublicDigests{}.client().Do(must(http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)))
	if err == nil {
		resp.Body.Close()
	}
	if err == nil || hit {
		t.Errorf("reached %s (err %v)", srv.URL, err)
	}
}

func must(r *http.Request, err error) *http.Request {
	if err != nil {
		panic(err)
	}
	return r
}
