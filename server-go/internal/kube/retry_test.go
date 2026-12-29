package kube

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestUpdateWithRetry_TimeoutIsAnError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	dyn, err := dynamic.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	out, err := (&Client{Dynamic: dyn}).UpdateKusoServiceWithRetry(ctx, "ns", "demo-web", func(*KusoService) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || out != nil {
		t.Fatalf("out=%v err=%v, want nil and a deadline error", out, err)
	}
}

func TestRetryOnConflict_ReturnsTheLastError(t *testing.T) {
	t.Parallel()
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "s", errors.New("changed"))
	for name, tc := range map[string]struct {
		errs  []error
		want  error
		calls int
	}{
		"saved after a conflict":       {[]error{conflict, nil}, nil, 2},
		"canceled":                     {[]error{context.Canceled}, context.Canceled, 1},
		"deadline after a conflict":    {[]error{conflict, context.DeadlineExceeded}, context.DeadlineExceeded, 2},
		"conflict on every attempt":    {[]error{conflict, conflict, conflict, conflict}, conflict, 4},
		"another error is not retried": {[]error{fs.ErrInvalid}, fs.ErrInvalid, 1},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			err := RetryOnConflict(DefaultBackoff, func() error { calls++; return tc.errs[calls-1] })
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("err=%v after %d calls, want %v after %d", err, calls, tc.want, tc.calls)
			}
		})
	}
}

// client-go's retry reports a timed-out write as done; only retry.go may use it.
func TestNoDirectClientGoRetry(t *testing.T) {
	t.Parallel()
	seen := false
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if imp.Path.Value != `"k8s.io/client-go/util/retry"` {
				continue
			}
			if filepath.ToSlash(path) == "../../internal/kube/retry.go" {
				seen = true
				continue
			}
			t.Errorf("%s imports client-go's retry; use kube.RetryOnConflict or kube.RetryOnError", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("the walk did not reach retry.go")
	}
}
