package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

// BinItem is a recycle bin entry as the API shows it.
type BinItem struct {
	db.TrashItem
	// Restore is the command that brings it back.
	Restore string `json:"restore"`
	// Label is the name a person reads when Name is how kuso stores it: an
	// environment or an env group's copy of a service as "web · staging".
	Label string `json:"label,omitempty"`
	// Environments are the env groups whose copies of the service go for good
	// with it, each with its databases when no other service is left in it.
	Environments []string `json:"environments,omitempty"`
}

func binItem(it db.TrashItem) BinItem {
	return BinItem{TrashItem: it, Restore: fmt.Sprintf("kuso trash restore %s %s/%s", it.Project, it.Kind, it.Name)}
}

// listed is it as the bin list shows it, with its Label.
func (h *TrashHandler) listed(ctx context.Context, it db.TrashItem) BinItem {
	out := binItem(it)
	if h.Kube == nil {
		return out
	}
	switch it.Kind {
	case trash.KindEnvironment:
		if e, err := h.Kube.GetKusoEnvironment(ctx, it.Namespace, it.Name); err == nil {
			svc := cmp.Or(e.Annotations[kube.AnnEnvGroupSource], e.Spec.Service)
			out.Label = kube.ServiceShort(it.Project, svc) + " · " + cmp.Or(e.Labels[kube.LabelEnv], e.Spec.Kind)
		}
	case trash.KindService:
		if s, err := h.Kube.GetKusoService(ctx, it.Namespace, kube.ServiceFQN(it.Project, it.Name)); err == nil {
			if src := s.Annotations[kube.AnnEnvGroupSource]; src != "" && s.Labels[kube.LabelEnv] != "" {
				out.Label = kube.ServiceShort(it.Project, src) + " · " + s.Labels[kube.LabelEnv]
			}
			copies, err := h.Kube.ListKusoServicesByLabels(ctx, it.Namespace, map[string]string{kube.LabelProject: it.Project})
			if err != nil {
				return out
			}
			for i := range copies {
				if kube.IsEnvGroupCopyOf(&copies[i], s) {
					out.Environments = append(out.Environments, copies[i].Labels[kube.LabelEnv])
				}
			}
			slices.Sort(out.Environments)
		}
	}
	return out
}

// binHolds explains a create that conflicted because what holds the name
// is in the recycle bin, which a bare "already exists" doesn't say. It
// returns err unchanged when err isn't a conflict or nothing in the bin
// matches.
func binHolds(ctx context.Context, bin *trash.Service, err, conflict error, kind, project string, holds func(name string) bool) error {
	if !errors.Is(err, conflict) {
		return err
	}
	if it := heldInBin(ctx, bin, kind, project, holds); it != nil {
		return binHeldErr(conflict, it)
	}
	return err
}

// heldInBin is the bin item of kind in project whose name holds matches:
// a service's or addon's short name, an environment's CR name, the
// project's name. nil when there is none or the bin is off.
func heldInBin(ctx context.Context, bin *trash.Service, kind, project string, holds func(name string) bool) *db.TrashItem {
	if !bin.Enabled() {
		return nil
	}
	items, err := bin.List(ctx, project)
	if err != nil {
		return nil
	}
	for i := range items {
		if items[i].Kind == kind && holds(items[i].Name) {
			return &items[i]
		}
	}
	return nil
}

func binHeldErr(conflict error, it *db.TrashItem) error {
	ref := it.Kind + "/" + it.Name
	return fmt.Errorf("%w: %s %s was deleted and is in the recycle bin until %s, which keeps its name taken. "+
		"Restore it with: kuso trash restore %s %s. Or free the name now, deleting it for good: kuso trash purge %s %s",
		conflict, it.Kind, it.Name, it.PurgeAt.Format(time.RFC3339), it.Project, ref, it.Project, ref)
}

func isName(name string) func(string) bool { return func(n string) bool { return n == name } }

// TrashHandler serves the recycle bin.
type TrashHandler struct {
	Bin       *trash.Service
	DB        *db.DB
	Kube      *kube.Client
	Namespace string
	Audit     *audit.Service
	Logger    *slog.Logger
}

// Mount registers the bin routes.
func (h *TrashHandler) Mount(r chi.Router) {
	r.Get("/api/trash", h.ListAll)
	r.Get("/api/projects/{project}/trash", h.List)
	r.Post("/api/projects/{project}/trash/{id}/restore", h.Restore)
	r.Delete("/api/projects/{project}/trash/{id}", h.Purge)
}

// ListAll lists the bin of every project the caller can see.
func (h *TrashHandler) ListAll(w http.ResponseWriter, r *http.Request) {
	items, err := h.Bin.List(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list the recycle bin: "+err.Error())
		return
	}
	out := []BinItem{}
	hidden := 0
	for _, it := range items {
		if callerRoleIn(r.Context(), h.DB, it.Project) == "" {
			continue
		}
		if !h.seesItem(r.Context(), &it) {
			hidden++
			continue
		}
		out = append(out, h.listed(r.Context(), it))
	}
	setBinHidden(w, hidden)
	writeJSON(w, http.StatusOK, out)
}

// headerBinHidden counts the items of the caller's projects left out of a
// bin listing because they belong to environments outside the caller's
// limit, so "empty" isn't claimed of a bin that isn't.
const headerBinHidden = "X-Kuso-Hidden"

func setBinHidden(w http.ResponseWriter, n int) {
	if n > 0 {
		w.Header().Set(headerBinHidden, strconv.Itoa(n))
	}
}

// List lists one project's bin.
func (h *TrashHandler) List(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(r.Context(), w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	items, err := h.Bin.List(r.Context(), project)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list the recycle bin: "+err.Error())
		return
	}
	out := make([]BinItem, 0, len(items))
	hidden := 0
	for _, it := range items {
		if !h.seesItem(r.Context(), &it) {
			hidden++
			continue
		}
		out = append(out, h.listed(r.Context(), it))
	}
	setBinHidden(w, hidden)
	writeJSON(w, http.StatusOK, out)
}

// seesItem reports whether a caller limited to environments may see the
// item: only when every environment it belongs to is in their limit. A
// project, or an item whose environments can't be read, is never shown to
// such a caller.
func (h *TrashHandler) seesItem(ctx context.Context, it *db.TrashItem) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok || !claims.EnvConfined(it.Project) {
		return true
	}
	labels, err := h.itemEnvs(ctx, it)
	return err == nil && claims.AllowsEnvironments(it.Project, labels...)
}

// itemEnvs is the env label of everything a bin item holds; "production"
// for a service's own label left empty.
func (h *TrashHandler) itemEnvs(ctx context.Context, it *db.TrashItem) ([]string, error) {
	if h.Kube == nil {
		return nil, errors.New("no kube client")
	}
	ns := it.Namespace
	switch it.Kind {
	case trash.KindEnvironment:
		e, err := h.Kube.GetKusoEnvironment(ctx, ns, it.Name)
		if err != nil || e.Spec.Project != it.Project {
			return nil, errors.Join(err, errors.New("environment of another project"))
		}
		return []string{e.Labels[kube.LabelEnv]}, nil
	case trash.KindEnvGroup:
		return []string{it.Name}, nil
	case trash.KindAddon:
		a, err := h.Kube.GetKusoAddon(ctx, ns, addons.CRName(it.Project, it.Name))
		if err != nil || a.Labels[kube.LabelProject] != it.Project {
			return nil, errors.Join(err, errors.New("addon of another project"))
		}
		return []string{a.Labels[kube.LabelEnv]}, nil
	case trash.KindService:
		svc, err := h.Kube.GetKusoService(ctx, ns, kube.ServiceFQN(it.Project, it.Name))
		if err != nil || svc.Spec.Project != it.Project {
			return nil, errors.Join(err, errors.New("service of another project"))
		}
		label := svc.Labels[kube.LabelEnv]
		if label == "" {
			label = "production"
		}
		out := []string{label}
		envs, err := h.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: it.Project})
		if err != nil {
			return nil, err
		}
		for i := range envs {
			if envs[i].Spec.Service == svc.Name {
				out = append(out, envs[i].Labels[kube.LabelEnv])
			}
		}
		return out, nil
	}
	return nil, errors.New("not one environment's")
}

// item resolves {id}, which may also be "<kind>/<name>" or "<kind>:<name>".
func (h *TrashHandler) item(ctx context.Context, w http.ResponseWriter, project string) (*db.TrashItem, bool) {
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return nil, false
	}
	it, err := lookupBinItem(ctx, h.Bin, project, chi.URLParamFromCtx(ctx, "id"))
	if err != nil {
		binFail(w, err)
		return nil, false
	}
	// Bringing back or ending a whole project is the project admin's, as
	// its delete is.
	if (it.Kind == trash.KindProject || it.PurgeData) && !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleAdmin) {
		return nil, false
	}
	return it, true
}

func lookupBinItem(ctx context.Context, bin *trash.Service, project, ref string) (*db.TrashItem, error) {
	if kind, name, ok := cutRef(ref); ok {
		items, err := bin.List(ctx, project)
		if err != nil {
			return nil, err
		}
		if it := matchBinItem(items, project, kind, name); it != nil {
			return it, nil
		}
		return nil, fmt.Errorf("%w: no %s %s in the bin of %s", trash.ErrNotFound, kind, name, project)
	}
	return bin.Get(ctx, project, ref)
}

// matchBinItem finds kind/name in items. A person calls a whole
// environment (envgroup/staging) "environment/staging", so that finds it
// when no single environment has the name.
func matchBinItem(items []db.TrashItem, project, kind, name string) *db.TrashItem {
	for _, k := range []string{kind, trash.KindEnvGroup} {
		for i := range items {
			if items[i].Kind == k && (items[i].Name == name || k == trash.KindProject && name == project) {
				return &items[i]
			}
		}
		if kind != trash.KindEnvironment {
			break
		}
	}
	return nil
}

func cutRef(ref string) (kind, name string, ok bool) {
	for _, sep := range []string{"/", ":"} {
		for _, k := range []string{trash.KindService, trash.KindEnvironment, trash.KindEnvGroup, trash.KindAddon, trash.KindProject} {
			if p := k + sep; len(ref) > len(p) && ref[:len(p)] == p {
				return k, ref[len(p):], true
			}
		}
	}
	return "", "", false
}

// Restore brings an item back as it was before the delete.
func (h *TrashHandler) Restore(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	project := chi.URLParam(r, "project")
	it, ok := h.item(ctx, w, project)
	if !ok {
		return
	}
	if _, err := h.Bin.Restore(ctx, project, it.ID); err != nil {
		binFail(w, err)
		return
	}
	h.audit(ctx, it, "trash.restore", "warn", fmt.Sprintf("restored %s %s from the recycle bin", it.Kind, it.Name))
	writeJSON(w, http.StatusOK, binItem(*it))
}

// Purge deletes an item for good now.
func (h *TrashHandler) Purge(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), projectDeleteBudget)
	defer cancel()
	project := chi.URLParam(r, "project")
	it, ok := h.item(ctx, w, project)
	if !ok {
		return
	}
	if r.URL.Query().Get("confirm") != it.Name {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("purging deletes %s %s for good: set ?confirm=%s to go on", it.Kind, it.Name, it.Name))
		return
	}
	if err := h.Bin.Purge(ctx, it, r.URL.Query().Get("force") == "true"); err != nil {
		binFail(w, err)
		return
	}
	msg := fmt.Sprintf("purged %s %s from the recycle bin", it.Kind, it.Name)
	if it.PurgeData {
		msg += " with its data"
	}
	h.audit(ctx, it, "trash.purge", "critical", msg)
	w.WriteHeader(http.StatusNoContent)
}

func (h *TrashHandler) audit(ctx context.Context, it *db.TrashItem, action, sev, msg string) {
	if h.Audit == nil {
		return
	}
	e := audit.Entry{User: auditUser(ctx), Severity: sev, Action: action, Pipeline: it.Project, Resource: "kuso" + it.Kind, Message: msg}
	if it.Kind != trash.KindProject {
		e.App = it.Name
	}
	h.Audit.Log(ctx, e)
}

// callerRoleIn is the caller's role in project: admin for an instance
// admin, "" for none.
func callerRoleIn(ctx context.Context, d *db.DB, project string) db.ProjectRole {
	claims, ok := auth.ClaimsFromContext(ctx)
	switch {
	case !ok:
		return ""
	case auth.CallerIsInstanceAdmin(claims):
		return db.ProjectRoleAdmin
	case d == nil:
		return ""
	}
	tenancy, err := d.ListUserTenancyCached(ctx, claims.UserID)
	if err != nil {
		return ""
	}
	return auth.CallerProjectRole(claims, tenancy, project)
}

func binFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, addons.ErrReferenced):
		writeErrCode(w, http.StatusConflict, err.Error(), addonReferencedCode)
	case errors.Is(err, trash.ErrNotFound), errors.Is(err, projects.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, trash.ErrInBin), errors.Is(err, trash.ErrBusy), errors.Is(err, trash.ErrNotPurged), errors.Is(err, projects.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, projects.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func keepsInBin(r *http.Request, bin *trash.Service) bool {
	return bin.Enabled() && r.URL.Query().Get("now") != "true"
}

// forgetBinned drops the bin item of what a delete outside the bin has just
// removed for good; purged says the delete erased the data too. When the
// item was to erase data this delete kept, the answer carries a warning that
// the purge is off (trash.Forget). The delete itself is done, so a failure
// is only logged.
func forgetBinned(ctx context.Context, w http.ResponseWriter, bin *trash.Service, logger *slog.Logger, kind, project, name string, purged bool) {
	cancelled, err := bin.Forget(context.WithoutCancel(ctx), kind, project, name, purged)
	if err != nil && logger != nil {
		logger.Warn("delete: could not drop the recycle bin item", "kind", kind, "project", project, "name", name, "err", err)
	}
	if cancelled {
		w.Header().Add(headerKusoWarning, "the earlier delete was to erase the data when its time in the recycle bin was up; this delete kept the data and called that off. Delete with --purge-data --now to erase it")
	}
}

// moveToBin is a delete that keeps what it deletes in the recycle bin. It
// answers and returns true when it did; false means the caller deletes
// right away, as before the bin: the bin is off, ?now=true asked for it,
// or the object is never kept (a pull request's preview), or a purge of
// data whose object is gone already, which the bin has nothing to keep of.
func moveToBin(ctx context.Context, w http.ResponseWriter, r *http.Request, bin *trash.Service, a *audit.Service, kind, project, name string, purgeData bool) bool {
	return moveToBinNoting(ctx, w, r, bin, a, kind, project, name, purgeData, nil)
}

// moveToBinNoting is moveToBin with what else the answer says: a note that
// follows the message, and fields of its own.
func moveToBinNoting(ctx context.Context, w http.ResponseWriter, r *http.Request, bin *trash.Service, a *audit.Service, kind, project, name string, purgeData bool, note func() (string, map[string]any)) bool {
	if !keepsInBin(r, bin) {
		return false
	}
	it, err := bin.Put(ctx, kind, project, name, auditUser(ctx), trash.PutOptions{PurgeData: purgeData, Force: r.URL.Query().Get("force") == "true"})
	if errors.Is(err, trash.ErrNotKept) || purgeData && errors.Is(err, trash.ErrNotFound) {
		return false
	}
	if err != nil {
		binFail(w, err)
		return true
	}
	if a != nil {
		e := audit.Entry{User: auditUser(ctx), Severity: "warn", Action: kind + ".delete", Pipeline: project, Resource: "kuso" + kind,
			Message: fmt.Sprintf("moved %s %s to the recycle bin until %s", kind, it.Name, it.PurgeAt.Format(time.RFC3339))}
		if kind != trash.KindProject {
			e.App = it.Name
		}
		a.Log(ctx, e)
	}
	body := map[string]any{
		"inBin": true,
		"item":  binItem(*it),
		"message": fmt.Sprintf("%s %s is in the recycle bin until %s. Restore it with: kuso trash restore %s %s/%s",
			kind, it.Name, it.PurgeAt.Format(time.RFC3339), project, kind, it.Name),
	}
	if note != nil {
		text, fields := note()
		if text != "" {
			body["message"] = fmt.Sprintf("%s\n%s", body["message"], text)
		}
		maps.Copy(body, fields)
	}
	writeJSON(w, http.StatusOK, body)
	return true
}
