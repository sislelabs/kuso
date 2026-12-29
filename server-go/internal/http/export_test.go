package http

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

// An export that can't read a secret fails: an import takes a secret missing
// from the archive as one without values.
func TestExport_FailsWhenASecretCantBeRead(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	owner := g.session(t, "owner", nil)
	_, w := g.do(owner, http.MethodPost, "/api/projects/alpha/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body)
	}
	gz, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	tr, found := tar.NewReader(gz), false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		found = found || hdr.Name == "secrets/services/alpha-web.json"
	}
	if !found {
		t.Fatal("the archive has no secrets of web")
	}

	g.cs.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == "alpha-web-secrets" {
			return true, nil, errors.New("etcd timeout")
		}
		return false, nil, nil
	})
	if _, w = g.do(owner, http.MethodPost, "/api/projects/alpha/export", ""); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "nothing was exported") {
		t.Fatalf("export with an unreadable secret: %d %.80q", w.Code, w.Body)
	}
}
