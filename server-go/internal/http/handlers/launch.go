package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/gitremote"
	"kuso/server/internal/kube"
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
	// Kube, Namespace and DB find what an existing project the caller can
	// see already has; Kube nil skips the check.
	Kube      *kube.Client
	Namespace string
	DB        *db.DB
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
	if err := decodeStrict(bytes.NewReader(body), &req); err != nil {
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
	byURL := len(req.Names) == 0 && len(req.Files) == 0 && req.RepoURL != ""
	if byURL {
		if err := h.readRemote(ctx, &req); err != nil {
			switch {
			case errors.Is(err, gitremote.ErrNotAccessible):
				writeErr(w, http.StatusNotFound, "can't read the repository: it's private or doesn't exist. Run 'kuso launch' in a checkout instead")
			case errors.Is(err, gitremote.ErrUnsupported):
				writeErr(w, http.StatusBadRequest, "reading a repo by URL works for github.com; run 'kuso launch' in a checkout for other hosts")
			default:
				h.Logger.Info("launch: read repo", "repo", kube.StripRepoURLCredentials(req.RepoURL), "err", err)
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
	if taken := h.taken(ctx, plan); len(taken) > 0 {
		plan.Refused = fmt.Sprintf("project %s already has %s, which this plan would overwrite, so applying it is refused. Launch with --project <new name>, or describe the change in kuso.yml and run 'kuso apply'", plan.Project, strings.Join(taken, ", "))
		plan.Warnings = append(plan.Warnings, plan.Refused)
	}
	// LAUNCHHC: by URL kuso reads the files it plans from, not the source,
	// so "no health route" would claim what wasn't looked for.
	if byURL && plan.Service.HealthPath == "" {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("health route not checked: a launch by URL doesn't read the source, so the health check is the port answering. If the app has one, set it after: kuso service set %s %s --healthcheck-path /healthz", plan.Project, plan.Service.Name))
	}
	writeJSON(w, http.StatusOK, plan)
}

// taken names the plan's service and addons that the project, when it
// exists and the caller can see it, already has (r9e:T1).
func (h *LaunchHandler) taken(ctx context.Context, plan *apiv1.LaunchPlan) []string {
	if h.Kube == nil || callerRoleIn(ctx, h.DB, plan.Project) == "" {
		return nil
	}
	ns := projectNamespace(ctx, h.Kube, h.Namespace, plan.Project)
	if ns == "" {
		return nil
	}
	var out []string
	// One in the recycle bin still holds its name until it is purged.
	binned := func(ann map[string]string) string {
		if kube.InBin(ann) {
			return " (in the recycle bin: 'kuso trash list " + plan.Project + "')"
		}
		return ""
	}
	if svcs, err := h.Kube.ListProjectServices(ctx, ns, plan.Project); err == nil {
		for i := range svcs {
			if kube.ServiceShort(plan.Project, svcs[i].Name) == plan.Service.Name {
				out = append(out, "service "+plan.Service.Name+binned(svcs[i].Annotations))
			}
		}
	}
	if list, err := h.Kube.ListProjectAddons(ctx, ns, plan.Project); err == nil {
		for _, a := range plan.Addons {
			if i := slices.IndexFunc(list, func(l kube.KusoAddon) bool { return l.Name == addons.CRName(plan.Project, a.Name) }); i >= 0 {
				out = append(out, "addon "+a.Name+binned(list[i].Annotations))
			}
		}
	}
	return out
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
