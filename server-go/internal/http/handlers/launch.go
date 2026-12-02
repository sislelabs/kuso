package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/builds"
	"kuso/server/internal/gitremote"
	"kuso/server/internal/launch"
)

// repoReader is the slice of gitremote.Inspector the launch planner reads
// a repo through when the caller sends only its URL.
type repoReader interface {
	Refs(ctx context.Context, repoURL, token string) (*gitremote.Info, error)
	ListDir(ctx context.Context, repoURL, branch, dir, token string) ([]string, error)
	ReadFile(ctx context.Context, repoURL, branch, path, token string) (string, error)
}

// LaunchHandler plans how to run a repo (kuso launch). It changes
// nothing: the caller applies the plan's kuso.yml.
type LaunchHandler struct {
	Remote repoReader
	Logger *slog.Logger
}

func (h *LaunchHandler) Mount(r chi.Router) {
	r.Post("/api/launch/plan", h.Plan)
}

// maxLaunchBody bounds a plan request: the files are capped one by one too.
const maxLaunchBody = 4 << 20

func (h *LaunchHandler) Plan(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLaunchBody+1))
	if err != nil || len(body) > maxLaunchBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "request too large: send only the files kuso launch reads")
		return
	}
	var req apiv1.LaunchPlanRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req.RepoURL = strings.TrimSpace(req.RepoURL)
	if req.RepoURL != "" {
		if err := builds.ValidateRepoURL(req.RepoURL); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if len(req.Names) == 0 && len(req.Files) == 0 && req.RepoURL != "" {
		if err := h.readRemote(ctx, &req); err != nil {
			switch {
			case errors.Is(err, gitremote.ErrNotAccessible):
				writeErr(w, http.StatusNotFound, "can't read the repository: it's private or doesn't exist. Run 'kuso launch' in a checkout instead")
			case errors.Is(err, gitremote.ErrUnsupported):
				writeErr(w, http.StatusBadRequest, "reading a repo by URL works for github.com; run 'kuso launch' in a checkout for other hosts")
			default:
				h.Logger.Info("launch: read repo", "repo", req.RepoURL, "err", err)
				writeErr(w, http.StatusBadGateway, "couldn't read the repository: "+err.Error())
			}
			return
		}
	}
	plan, err := launch.Plan(ctx, req)
	if errors.Is(err, launch.ErrInvalid) {
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "launch: invalid: "))
		return
	}
	if err != nil {
		h.Logger.Error("launch: plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// readRemote fills req from a public github.com repo: the directory's
// entries, the nested ones that matter, and the files the planner reads.
func (h *LaunchHandler) readRemote(ctx context.Context, req *apiv1.LaunchPlanRequest) error {
	if req.Branch == "" {
		info, err := h.Remote.Refs(ctx, req.RepoURL, "")
		if err != nil {
			return err
		}
		req.Branch = info.DefaultBranch
	}
	dir := strings.Trim(req.Path, "/")
	join := func(rel string) string {
		if dir == "" {
			return rel
		}
		return dir + "/" + rel
	}
	names, err := h.Remote.ListDir(ctx, req.RepoURL, req.Branch, dir, "")
	if err != nil {
		return err
	}
	req.Names, req.Files = names, map[string]string{}
	for _, n := range names {
		if strings.HasSuffix(n, "/") && apiv1.LaunchWantsDir(n) {
			sub, err := h.Remote.ListDir(ctx, req.RepoURL, req.Branch, join(strings.TrimSuffix(n, "/")), "")
			if err != nil {
				continue
			}
			for _, s := range sub {
				req.Names = append(req.Names, path.Join(strings.TrimSuffix(n, "/"), s)+suffixOf(s))
			}
		}
	}
	for _, n := range req.Names {
		if !apiv1.LaunchWantsFile(n) {
			continue
		}
		content, err := h.Remote.ReadFile(ctx, req.RepoURL, req.Branch, join(n), "")
		if err != nil {
			return err
		}
		req.Files[n] = content
	}
	return nil
}

func suffixOf(name string) string {
	if strings.HasSuffix(name, "/") {
		return "/"
	}
	return ""
}
