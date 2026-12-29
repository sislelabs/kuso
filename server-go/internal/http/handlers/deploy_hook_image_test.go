package handlers

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/projects"
)

type fakeImages struct {
	calls []string
	err   error
}

func (f *fakeImages) DeployEnvImage(_ context.Context, project, service, env string, req projects.DeployImageRequest) (*projects.DeployImageResult, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s/%s %s %s repo=%q exec=%v", project, service, env, req.Tag, req.Repository, req.AllowExec))
	return &projects.DeployImageResult{Service: service, Environment: env, Image: "r:" + req.Tag}, f.err
}

func TestDeployHook_Image(t *testing.T) {
	t.Parallel()
	const base = "/api/hooks/deploy/shop/api/"
	for _, c := range []struct {
		name, path string
		err        error
		status     int
		want       string
	}{
		{"names an env", base + "tok?tag=v2&env=staging", nil, http.StatusOK, `shop/api staging v2 repo="" exec=false`},
		{"production by default", base + "tok?tag=v2", nil, http.StatusOK, `shop/api production v2 repo="" exec=false`},
		{"the repository can't be chosen", base + "tok?tag=v2&repository=evil&env=staging", nil, http.StatusOK, `shop/api staging v2 repo="" exec=false`},
		{"missing tag", base + "tok?tag=v9", projects.ErrImageMissing, http.StatusUnprocessableEntity, `shop/api production v9 repo="" exec=false`},
		{"vulnerable", base + "tok?tag=v9", projects.ErrImageBlocked, http.StatusUnprocessableEntity, `shop/api production v9 repo="" exec=false`},
		{"built service", base + "tok?tag=v9", projects.ErrInvalid, http.StatusBadRequest, `shop/api production v9 repo="" exec=false`},
		{"bad token", base + "nope?tag=v2", nil, http.StatusNotFound, ""},
	} {
		hooks, images := &fakeHookBuilds{token: "tok"}, &fakeImages{err: c.err}
		r := chi.NewRouter()
		(&DeployHookHandler{Hooks: hooks, Images: images, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).MountPublic(r)
		rec := postHook(r, c.path, "", "")
		got := ""
		if len(images.calls) > 0 {
			got = images.calls[0]
		}
		if rec.Code != c.status || got != c.want {
			t.Errorf("%s: %d %s, call %q want %q", c.name, rec.Code, rec.Body, got, c.want)
		}
		if len(hooks.created) != 0 {
			t.Errorf("%s: a build was started", c.name)
		}
	}
}
