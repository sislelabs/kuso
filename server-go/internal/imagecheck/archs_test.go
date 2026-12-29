package imagecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestResolver_Archs(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"/v2/acme/app/manifests/multi":     `{"manifests":[{"platform":{"os":"linux","architecture":"arm64"}},{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"unknown","architecture":"unknown"}},{"platform":{"os":"windows","architecture":"arm"}}]}`,
		"/v2/acme/app/manifests/one":       `{"config":{"digest":"` + testDigest + `"}}`,
		"/v2/acme/app/blobs/" + testDigest: `{"architecture":"arm64","os":"linux"}`,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := bodies[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	r := &Resolver{Checker: &Checker{HTTP: srv.Client()}}
	repo := strings.TrimPrefix(srv.URL, "https://") + "/acme/app"
	for tag, want := range map[string][]string{"multi": {"amd64", "arm64"}, "one": {"arm64"}, "gone": nil} {
		if got := r.Archs(context.Background(), repo, tag, nil); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", tag, got, want)
		}
	}
}

func TestArchs_32BitImagesRunOnAmd64(t *testing.T) {
	got, _ := ManifestArchs([]byte(`{"manifests":[{"platform":{"architecture":"386","os":"linux"}},{"platform":{"architecture":"amd64","os":"linux"}}]}`))
	if len(got) != 1 || got[0] != "amd64" {
		t.Errorf("index: %v", got)
	}
	if got := ConfigArchs([]byte(`{"architecture":"386"}`)); len(got) != 1 || got[0] != "amd64" {
		t.Errorf("config: %v", got)
	}
}
