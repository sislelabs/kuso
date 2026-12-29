package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/redact"
)

// Revision endpoints. The CR-mutating endpoints (PatchService,
// SetEnv, etc.) call writeRevision after a successful kube write so
// the History tab can render a chronological list and Revert can
// replay the stored snapshot.
//
// Why these live in a separate file: they share the projects routes'
// chi mounting + 5s timeout, but the read/write/revert path doesn't
// need the projects service at all — only the DB. Keeping them out
// of projects.go makes the projects file shorter and the revision
// surface obviously self-contained.

// revisionSlack absorbs clock skew between kuso-server (revision
// timestamps) and the apiserver (CR creationTimestamp, whole seconds).
const revisionSlack = time.Minute

// revisionVisible hides history recorded before the live project CR was
// created from everyone but instance admins. History outlives a deleted
// project, and whoever re-creates the name becomes its admin; without
// this they'd read (and revert to) the previous owner's snapshots.
func (h *ProjectsHandler) revisionVisible(ctx context.Context, rev *db.Revision) (bool, error) {
	visible, err := h.revisionsVisible(ctx, rev.Project)
	if err != nil {
		return false, err
	}
	return visible(rev), nil
}

// revisionsVisible is revisionVisible for any number of one project's
// revisions, reading the project once.
func (h *ProjectsHandler) revisionsVisible(ctx context.Context, project string) (func(*db.Revision) bool, error) {
	all := func(*db.Revision) bool { return true }
	if claims, ok := auth.ClaimsFromContext(ctx); ok && auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		return all, nil
	}
	if h.Svc == nil {
		return all, nil
	}
	p, err := h.Svc.Get(ctx, project)
	if errors.Is(err, projects.ErrNotFound) {
		return func(*db.Revision) bool { return false }, nil
	}
	if err != nil {
		return nil, err
	}
	cutoff := p.CreationTimestamp.Add(-revisionSlack)
	return func(rev *db.Revision) bool { return !rev.CreatedAt.Before(cutoff) }, nil
}

// ListRevisions returns the most recent revisions for one CR.
// Optional ?limit=N caps the result; default 50, hard cap 200.
func (h *ProjectsHandler) ListRevisions(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil {
		writeJSON(w, http.StatusOK, []db.Revision{})
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	kind := chi.URLParam(r, "kind")
	name := chi.URLParam(r, "name")
	env := strings.TrimSpace(r.URL.Query().Get("env"))
	targets := revisionTargets(h.Kube, h.Namespace, project, kind, name)
	if kind == "service" && env != "" {
		targets = serviceEnvTarget(h.Kube, h.Namespace, project, name, env)
	}
	if !requireEnvScope(ctx, w, project, targets) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	// ?env= on a service lists that environment's own changes, under the
	// name they were recorded with: an env group's clone records
	// "web-staging-production" for web's staging.
	if kind == "service" && env != "" {
		cr, err := h.resolveRevisionEnv(ctx, project, name, env)
		if err != nil {
			h.fail(w, "list revisions", err)
			return
		}
		kind, name = "environment", strings.TrimPrefix(cr, project+"-")
	}
	limit := 50
	if q := r.URL.Query().Get("limit"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			limit = n
		}
	}
	out, err := h.DB.ListRevisions(ctx, project, kind, name, limit)
	if err != nil {
		h.fail(w, "list revisions", err)
		return
	}
	// History outlives what it is of, so only an empty result for a project
	// or object that doesn't exist is a 404 (a typo, not "no revisions").
	if len(out) == 0 && h.Svc != nil {
		if _, gerr := h.Svc.Get(ctx, project); errors.Is(gerr, projects.ErrNotFound) {
			h.fail(w, "list revisions", gerr)
			return
		}
		if h.revisionObjectMissing(ctx, project, kind, name) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("%s %s not found in project %s", kind, name, project))
			return
		}
	}
	isVisible, verr := h.revisionsVisible(ctx, project)
	if verr != nil {
		h.fail(w, "list revisions", verr)
		return
	}
	visible := out[:0]
	for i := range out {
		if isVisible(&out[i]) {
			visible = append(visible, out[i])
		}
	}
	out = visible
	// A service re-created under a deleted one's name starts a fresh
	// history; the old incarnation's revisions aren't replayable onto it.
	// Its env revisions ("api-production") are part of the same history.
	var born time.Time
	switch kind {
	case "service":
		born = serviceBornAt(ctx, h.Kube, h.Namespace, project, name)
	case "environment":
		born = envServiceBornAt(ctx, h.Kube, h.Namespace, project, name)
	}
	if !born.IsZero() {
		kept := out[:0]
		for _, rev := range out {
			if !rev.CreatedAt.Before(born) {
				kept = append(kept, rev)
			}
		}
		out = kept
	}
	for i := range out {
		redactRevisionSnapshotIfNeeded(ctx, h.DB, project, &out[i])
		out[i].ChangedKeys = projects.RevisionChangedKeys(out[i].Snapshot)
	}
	h.markUndoable(ctx, project, out)
	resolveRevisionActors(ctx, out, h.usernameForID)
	writeJSON(w, http.StatusOK, out)
}

// revisionObjectMissing reports that project has no kind called name. A read
// that fails, or a kind without objects of its own, says nothing.
func (h *ProjectsHandler) revisionObjectMissing(ctx context.Context, project, kind, name string) bool {
	gvr, ok := map[string]schema.GroupVersionResource{
		"service": kube.GVRServices, "environment": kube.GVREnvironments, "addon": kube.GVRAddons, "cron": kube.GVRCrons,
	}[kind]
	if !ok || h.Kube == nil {
		return false
	}
	ns := projectNamespace(ctx, h.Kube, h.Namespace, project)
	if ns == "" {
		return false
	}
	for _, cr := range []string{project + "-" + name, name} {
		if _, err := lookupCR(ctx, h.Kube, gvr, ns, cr); !apierrors.IsNotFound(err) {
			return false
		}
	}
	return true
}

func (h *ProjectsHandler) resolveRevisionEnv(ctx context.Context, project, service, env string) (string, error) {
	if h.Kube == nil {
		return "", errors.New("no kube client")
	}
	ns := projectNamespace(ctx, h.Kube, h.Namespace, project)
	if ns == "" {
		return "", fmt.Errorf("%w: project %s", projects.ErrNotFound, project)
	}
	e, err := h.Kube.ResolveServiceEnv(ctx, ns, project, kube.ServiceShort(project, service), env)
	if errors.Is(err, kube.ErrEnvNotFound) {
		return "", fmt.Errorf("%w: environment %s of %s", projects.ErrNotFound, env, service)
	}
	if err != nil {
		return "", err
	}
	return e.Name, nil
}

// usernameForID maps a stored actor that is a user id to that user's
// username. Revisions recorded before actors were stored by name hold
// the opaque id.
func (h *ProjectsHandler) usernameForID(ctx context.Context, id string) (string, bool) {
	u, err := h.DB.FindUserByID(ctx, id)
	if err != nil || u == nil || u.Username == "" {
		return "", false
	}
	return u.Username, true
}

// resolveRevisionActors rewrites each actor that lookup recognises as a
// user id to the username, looking each distinct actor up once. Actors
// it doesn't recognise (already a username, deleted user) are kept.
func resolveRevisionActors(ctx context.Context, revs []db.Revision, lookup func(context.Context, string) (string, bool)) {
	seen := map[string]string{}
	for i := range revs {
		a := revs[i].Actor
		if a == "" {
			continue
		}
		name, done := seen[a]
		if !done {
			name = a
			if u, ok := lookup(ctx, a); ok {
				name = u
			}
			seen[a] = name
		}
		revs[i].Actor = name
	}
}

// GetRevision returns one revision by id (full snapshot included).
func (h *ProjectsHandler) GetRevision(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	id := chi.URLParam(r, "id")
	rev, err := h.DB.GetRevision(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		h.fail(w, "get revision", err)
		return
	}
	// Project-scope gate. Without this, anyone with a valid JWT could
	// fetch any revision snapshot by ID — which includes the full
	// patched JSON of the resource, often containing env-var values
	// and other project-private state.
	if !requireProjectAccess(ctx, w, h.DB, rev.Project, db.ProjectRoleViewer) {
		return
	}
	if ok, verr := h.revisionVisible(ctx, rev); verr != nil {
		h.fail(w, "get revision", verr)
		return
	} else if !ok {
		http.NotFound(w, r)
		return
	}
	redactRevisionSnapshotIfNeeded(ctx, h.DB, rev.Project, rev)
	rev.ChangedKeys = projects.RevisionChangedKeys(rev.Snapshot)
	if name, ok := h.usernameForID(ctx, rev.Actor); ok {
		rev.Actor = name
	}
	writeJSON(w, http.StatusOK, rev)
}

// redactRevisionSnapshotIfNeeded strips secret material from a revision
// snapshot for callers without secrets:read on the project. Snapshots
// are the RAW patch bodies ({"patch": <req>}) — they carry whatever the
// mutating request carried: token-bearing repo URLs, plaintext env-var
// values, addon passwords. The live handlers mask/redact all of those;
// without this the History tab was a viewer-readable side door around
// every one of the read gates. Revert is unaffected — it replays the
// STORED row server-side and never echoes it.
func redactRevisionSnapshotIfNeeded(ctx context.Context, dbConn *db.DB, project string, rev *db.Revision) {
	if rev == nil || len(rev.Snapshot) == 0 || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	var v any
	if err := json.Unmarshal(rev.Snapshot, &v); err != nil {
		// Unparseable snapshot: fail closed — an empty object beats
		// echoing bytes we couldn't inspect.
		rev.Snapshot = json.RawMessage(`{}`)
		return
	}
	b, err := json.Marshal(redactSnapshotValue(v))
	if err != nil {
		rev.Snapshot = json.RawMessage(`{}`)
		return
	}
	rev.Snapshot = b
}

// redactSnapshotValue walks arbitrary snapshot JSON and scrubs the
// secret shapes patch bodies can carry: env-var literals
// ({"name": …, "value": …} pairs), addon "password" fields, repo
// "token" fields (GitLab clone credentials — old rows persisted them
// verbatim before the write path learned to drop them), and
// credential-bearing repo URLs in any string. Shape-based rather than
// schema-based so it holds for service, addon, and future kinds.
func redactSnapshotValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		_, hasName := t["name"].(string)
		for k, val := range t {
			// buildArgs / buildEnv are KEY→VALUE maps whose values are
			// conventionally build-time credentials (NPM_TOKEN, private
			// registry auth, SENTRY_AUTH_TOKEN). The per-key rules below
			// can't catch them: the keys are user-chosen, so nothing is
			// literally named "token". Mask every value, keep every key
			// so History still shows WHICH args changed.
			//
			// The write path now masks buildArgs before persisting, but
			// this read-side pass still matters for rows written before
			// that fix — they hold plaintext on disk today.
			if k == "buildArgs" || k == "buildEnv" {
				if m, ok := val.(map[string]any); ok {
					for mk := range m {
						m[mk] = envMaskSentinel
					}
					t[k] = m
					continue
				}
			}
			if argv, ok := val.([]any); ok && k == "command" {
				t[k] = redactArgv(argv)
				continue
			}
			if s, ok := val.(string); ok && s != "" {
				switch {
				case k == "password" || k == "token":
					t[k] = envMaskSentinel
					continue
				case k == "buildCmd" || k == "previewSeed":
					t[k] = redact.Command(s)
					continue
				case k == "value" && hasName:
					t[k] = envMaskSentinel
					continue
				}
				if kube.RepoURLHasCredentials(s) {
					t[k] = kube.StripRepoURLCredentials(s)
					continue
				}
				continue
			}
			t[k] = redactSnapshotValue(val)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactSnapshotValue(t[i])
		}
		return t
	case string:
		if kube.RepoURLHasCredentials(t) {
			return kube.StripRepoURLCredentials(t)
		}
		return t
	default:
		return v
	}
}

func redactArgv(in []any) []any {
	argv := make([]string, len(in))
	for i, a := range in {
		argv[i] = fmt.Sprint(a)
	}
	out := make([]any, len(in))
	for i, a := range redact.Argv(argv) {
		out[i] = a
	}
	return out
}

// RevertRevision with ?mode=undo restores the variables to their state from
// before the revision (see undoVarRevision). Otherwise it replays the stored snapshot back through the
// matching update path (service, environment, addon). Informational
// revisions — ones that record a change without replayable state —
// get a 422 naming why.
//
// We don't auto-create a "revert revision" before applying — the
// PATCH itself triggers a fresh InsertRevision via the standard
// write path. So the History tab shows: original save → revert
// (which is itself a new revision) → user can revert that to roll
// forward again. No special-case state to keep in sync.
func (h *ProjectsHandler) RevertRevision(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "revisions disabled")
		return
	}
	// No JWT-perm pre-gate here: in role-system v2 services:write is a
	// per-project perm not present in any token, so a requirePerm check
	// would block everyone. The authoritative gate is the project-scoped
	// requireProjectAccess(...Editor) below, once we know the revision's
	// project. Revision IDs are opaque and we 404 on not-found, so
	// loading the revision before the gate doesn't leak.
	ctx, cancel := projectCtx(r)
	defer cancel()
	id := chi.URLParam(r, "id")
	h.allowImageRevert(r.WithContext(ctx), id)
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), h.revertTargets(chi.URLParam(r, "project"), id, strings.TrimSpace(r.URL.Query().Get("env")))) {
		return
	}
	rev, err := h.DB.GetRevision(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		h.fail(w, "get revision", err)
		return
	}
	// Project-scope gate. Pre-fix any caller with services:write could
	// revert any revision regardless of which project it belonged to —
	// effectively cross-project mutation. Gate on Deployer-or-higher
	// on the revision's project; 404 (not 403) so probing for revision
	// IDs doesn't leak existence.
	if !requireProjectAccess(ctx, w, h.DB, rev.Project, db.ProjectRoleEditor) {
		return
	}
	if ok, verr := h.revisionVisible(ctx, rev); verr != nil {
		h.fail(w, "revert revision", verr)
		return
	} else if !ok {
		http.NotFound(w, r)
		return
	}
	if envConfined(ctx, rev.Project) && !confinedRevert(rev, strings.TrimSpace(r.URL.Query().Get("env")), r.URL.Query().Get("mode") == "undo") {
		writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can roll an image, a plain setting or one environment's variables back, not this change")
		return
	}
	// A service snapshot can carry a repo or installation that was bound
	// when it was taken but isn't any more; replaying it is the same
	// write as a PATCH and takes the same repo-binding gate.
	if rev.Kind == "service" {
		var snap struct {
			Patch struct {
				Repo *struct {
					URL            string `json:"url"`
					InstallationID int64  `json:"installationId"`
				} `json:"repo"`
				PrivateSubmodules *[]string `json:"privateSubmodules"`
			} `json:"patch"`
		}
		if json.Unmarshal(rev.Snapshot, &snap) == nil {
			if snap.Patch.Repo != nil && !h.requireRepoBound(ctx, w, rev.Project, []string{snap.Patch.Repo.URL}, []int64{snap.Patch.Repo.InstallationID}) {
				return
			}
			if !h.requireSubmodulesBound(ctx, w, rev.Project, rev.Name, snap.Patch.PrivateSubmodules) {
				return
			}
		}
	}
	if rev.Kind == "addon" && h.AddonReverter != nil && !projects.RevisionInformational(rev.Snapshot) {
		var snap struct {
			Patch json.RawMessage `json:"patch"`
		}
		if json.Unmarshal(rev.Snapshot, &snap) == nil && len(snap.Patch) > 0 {
			pooler, bucket, merr := h.AddonReverter.RevertMoves(ctx, rev.Project, rev.Name, snap.Patch)
			switch {
			case merr != nil:
				h.fail(w, "revert addon", merr)
				return
			case pooler && !callerCanReadSecrets(ctx, h.DB, rev.Project):
				refusePoolerTarget(w)
				return
			case bucket && !isInstanceAdmin(ctx):
				writeErr(w, http.StatusForbidden, "changing an addon's backup bucket needs an instance admin")
				return
			}
		}
	}
	scopedEnv := strings.TrimSpace(r.URL.Query().Get("env"))
	undo := r.URL.Query().Get("mode") == "undo"
	dryRun, ok := queryDryRun(w, r)
	if !ok {
		return
	}
	if rev.Kind == "service" && undo && scopedEnv == "" {
		if snap, ok := projects.UndoSnapshot(rev.Snapshot); ok {
			h.undoConfig(ctx, w, rev, snap, dryRun)
			return
		}
	}
	if undo || (scopedEnv == "" && h.varHistoryCovers(ctx, rev)) {
		h.restoreVars(ctx, w, rev, undo, dryRun)
		return
	}
	if dryRun {
		writeErr(w, http.StatusUnprocessableEntity, "a dry run is only available for undo")
		return
	}
	if !mayExec(ctx, h.DB, rev.Project) {
		fields, ferr := h.Svc.RevisionExecFields(ctx, rev.Project, rev.Kind, rev.Name, scopedEnv, rev.Snapshot)
		if ferr != nil {
			h.fail(w, "revert revision", ferr)
			return
		}
		if len(fields) > 0 {
			refuseExecFields(w, fields)
			return
		}
	}
	var kind string
	if env := scopedEnv; env != "" && rev.Kind == "environment" {
		kind, err = "environment", h.replayEnvImage(projects.WithRevertOf(ctx, rev.ID), rev, env)
	} else if env != "" {
		// Scoped rollback: only that environment moves to the revision's
		// image. The default (no env) replays the service-wide change.
		kind, err = "environment", h.revertImageToEnv(projects.WithRevertOf(ctx, rev.ID), rev, env)
	} else {
		kind, err = h.replayRevision(projects.WithRevertOf(ctx, rev.ID), rev)
	}
	switch {
	case err == nil:
		h.auditRevert(ctx, rev, scopedEnv, false)
		writeJSON(w, http.StatusOK, map[string]string{"status": "reverted", "kind": kind})
	case errors.Is(err, projects.ErrNotRevertable):
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("revision %s (%s) can't be reverted: %s", rev.ID, rev.Summary, err.Error()))
	case errors.Is(err, errRevertUnsupported), errors.Is(err, errRevertUnavailable):
		status := http.StatusNotImplemented
		if errors.Is(err, errRevertUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err.Error())
	default:
		h.fail(w, "revert "+rev.Kind, err)
	}
}

// allowImageRevert lets an editor put back an image the environment already
// ran, production's included. Anything else a revision holds is production's
// configuration.
func (h *ProjectsHandler) allowImageRevert(r *http.Request, id string) {
	project := chi.URLParam(r, "project")
	claims, _ := auth.ClaimsFromContext(r.Context())
	if !claims.ProductionGated(project) || r.URL.Query().Get("mode") == "undo" {
		return
	}
	rev, err := h.DB.GetRevision(r.Context(), id)
	if err != nil || rev.Project != project {
		return
	}
	var snap struct {
		Op    string                     `json:"op"`
		Patch map[string]json.RawMessage `json:"patch"`
	}
	if json.Unmarshal(rev.Snapshot, &snap) != nil {
		return
	}
	imageOnly := len(snap.Patch) == 1 && snap.Patch["image"] != nil && snap.Op == ""
	if rev.Kind == "environment" && snap.Op == "environment.image" ||
		rev.Kind == "service" && imageOnly && strings.TrimSpace(r.URL.Query().Get("env")) != "" {
		claims.AllowServing(project)
	}
}

// revertTargets is what reverting revision id would act on. The revision is
// loaded before its project is known to be the caller's; nothing of it is
// answered unless the check that uses this passes.
func (h *ProjectsHandler) revertTargets(project, id, env string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if h.DB.DB == nil {
			return nil, sql.ErrConnDone
		}
		rev, err := h.DB.GetRevision(ctx, id)
		if err != nil {
			return nil, err
		}
		if rev.Project != project {
			return nil, sql.ErrNoRows
		}
		if rev.Kind == "service" && env != "" {
			return serviceEnvTarget(h.Kube, h.Namespace, project, rev.Name, env)(ctx)
		}
		return revisionTargets(h.Kube, h.Namespace, project, rev.Kind, rev.Name)(ctx)
	}
}

// confinedRevert reports whether access limited to environments may replay
// rev: an image, settings it could also set, or an undo of one
// environment's variables (restoreVars holds that to the exec gate).
func confinedRevert(rev *db.Revision, env string, undo bool) bool {
	var snap struct {
		Op     string                       `json:"op"`
		Patch  projects.PatchServiceRequest `json:"patch"`
		Before projects.PatchServiceRequest `json:"before"`
	}
	if json.Unmarshal(rev.Snapshot, &snap) != nil {
		return false
	}
	if rev.Kind == "environment" {
		_, _, _, isVar := projects.RevisionUndoRef(rev.Snapshot)
		return snap.Op == "environment.image" || undo && isVar
	}
	if rev.Kind != "service" || snap.Op != "" {
		return false
	}
	return env != "" || len(projects.ConfinedPatchRefused(snap.Patch)) == 0 && len(projects.ConfinedPatchRefused(snap.Before)) == 0
}

// replayEnvImage replays an environment's own image change when env names
// that environment, as "Roll back to this image" in its history does.
func (h *ProjectsHandler) replayEnvImage(ctx context.Context, rev *db.Revision, env string) error {
	var snap struct {
		Op      string `json:"op"`
		Service string `json:"service"`
	}
	if json.Unmarshal(rev.Snapshot, &snap) != nil || snap.Op != "environment.image" || snap.Service == "" {
		return fmt.Errorf("%w: only image rollbacks can target one environment", projects.ErrNotRevertable)
	}
	ns := projectNamespace(ctx, h.Kube, h.Namespace, rev.Project)
	if ns == "" {
		return fmt.Errorf("%w: project %s", projects.ErrNotFound, rev.Project)
	}
	cur, err := h.Kube.ResolveServiceEnv(ctx, ns, rev.Project, snap.Service, env)
	if err != nil {
		return fmt.Errorf("%w: %v", projects.ErrNotRevertable, err)
	}
	if cur.Name != rev.Project+"-"+rev.Name {
		return fmt.Errorf("%w: this image change belongs to another environment", projects.ErrNotRevertable)
	}
	return h.Svc.RevertEnvironmentSnapshot(ctx, rev.Project, rev.Name, rev.Snapshot)
}

// revertImageToEnv replays the image of a service revision onto one
// environment. Only a revision that set nothing but the image qualifies:
// any other field lives on the service and can't be scoped to one env.
func (h *ProjectsHandler) revertImageToEnv(ctx context.Context, rev *db.Revision, env string) error {
	if rev.Kind != "service" {
		return fmt.Errorf("%w: only image rollbacks can target one environment", projects.ErrNotRevertable)
	}
	var snap struct {
		Patch map[string]json.RawMessage `json:"patch"`
	}
	if err := json.Unmarshal(rev.Snapshot, &snap); err != nil || len(snap.Patch) != 1 || snap.Patch["image"] == nil {
		return fmt.Errorf("%w: only image rollbacks can target one environment", projects.ErrNotRevertable)
	}
	var img struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
	}
	if err := json.Unmarshal(snap.Patch["image"], &img); err != nil || img.Repository == "" {
		return fmt.Errorf("%w: the revision has no image to roll back to", projects.ErrNotRevertable)
	}
	return h.Svc.SetEnvironmentImage(ctx, rev.Project, rev.Name, env, img.Repository, img.Tag)
}

// undoConfig takes a service setting change back by replaying the values
// it replaced, under the same gates as setting them.
func (h *ProjectsHandler) undoConfig(ctx context.Context, w http.ResponseWriter, rev *db.Revision, snap []byte, dryRun bool) {
	var repo struct {
		Patch struct {
			Repo *struct {
				URL            string `json:"url"`
				InstallationID int64  `json:"installationId"`
			} `json:"repo"`
			PrivateSubmodules *[]string `json:"privateSubmodules"`
		} `json:"patch"`
	}
	if json.Unmarshal(snap, &repo) == nil {
		if repo.Patch.Repo != nil && !h.requireRepoBound(ctx, w, rev.Project, []string{repo.Patch.Repo.URL}, []int64{repo.Patch.Repo.InstallationID}) {
			return
		}
		if !h.requireSubmodulesBound(ctx, w, rev.Project, rev.Name, repo.Patch.PrivateSubmodules) {
			return
		}
	}
	if !mayExec(ctx, h.DB, rev.Project) {
		fields, err := h.Svc.RevisionExecFields(ctx, rev.Project, rev.Kind, rev.Name, "", snap)
		if err != nil {
			h.fail(w, "undo revision", err)
			return
		}
		if len(fields) > 0 {
			refuseExecFields(w, fields)
			return
		}
	}
	if dryRun {
		shown := db.Revision{Snapshot: snap}
		redactRevisionSnapshotIfNeeded(ctx, h.DB, rev.Project, &shown)
		writeJSON(w, http.StatusOK, map[string]any{"status": "planned", "kind": rev.Kind, "variables": []string{}, "changes": []any{}, "config": json.RawMessage(shown.Snapshot)})
		return
	}
	if err := h.Svc.RevertServiceSnapshot(projects.WithRevertOf(ctx, rev.ID), rev.Project, rev.Name, snap); err != nil {
		if errors.Is(err, projects.ErrNotRevertable) {
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s can't be undone: %s", rev.Summary, err.Error()))
			return
		}
		h.fail(w, "undo revision", err)
		return
	}
	h.auditRevert(ctx, rev, "", true)
	writeJSON(w, http.StatusOK, map[string]string{"status": "reverted", "kind": rev.Kind})
}

// markUndoable flags the variable revisions whose earlier values are still
// stored. One Secret read per service, and only when a row could be undone.
func (h *ProjectsHandler) markUndoable(ctx context.Context, project string, revs []db.Revision) {
	held := map[string]map[string]bool{}
	for i := range revs {
		service, _, undo, ok := projects.RevisionUndoRef(revs[i].Snapshot)
		if !ok || undo == "" || h.Svc == nil {
			continue
		}
		if revs[i].Kind == "service" {
			service = revs[i].Name
		}
		ids, read := held[service]
		if !read {
			ids, _ = h.Svc.UndoableVarHistory(ctx, project, service)
			held[service] = ids
		}
		revs[i].Undoable = ids[undo]
	}
}

// varRun is the variable changes to take back, newest first: those after
// rev, and with undo rev itself. A set applied together is one change, so
// the rest of rev's own set never counts as "after" it.
func (h *ProjectsHandler) varRun(ctx context.Context, rev *db.Revision, undo bool) ([]projects.VarRevision, error) {
	return varRunOf(ctx, h.DB, rev, undo)
}

func varRunOf(ctx context.Context, d *db.DB, rev *db.Revision, undo bool) ([]projects.VarRevision, error) {
	all, err := d.ListRevisions(ctx, rev.Project, rev.Kind, rev.Name, db.RevisionMaxPerCR)
	if err != nil {
		return nil, err
	}
	_, _, own, _ := projects.RevisionUndoRef(rev.Snapshot)
	var run []projects.VarRevision
	for i := range all {
		_, _, id, isVar := projects.RevisionUndoRef(all[i].Snapshot)
		if isVar && (undo || (id != own || own == "") && all[i].ID != rev.ID) {
			run = append(run, projects.VarRevision{ID: all[i].ID, Summary: all[i].Summary, Snapshot: all[i].Snapshot})
		}
		if all[i].ID == rev.ID {
			return run, nil
		}
	}
	return nil, sql.ErrNoRows
}

// varTarget is the service and environment a variable revision belongs to.
func varTarget(rev *db.Revision) (service, env string, ok bool) {
	service, env, _, ok = projects.RevisionUndoRef(rev.Snapshot)
	switch rev.Kind {
	case "service":
		return rev.Name, "", ok
	case "environment":
		return service, env, ok && service != "" && env != ""
	}
	return "", "", false
}

// varHistoryCovers reports whether a plain revert of rev can restore the
// exact state after it. A masked list alone can't: it keeps today's value
// for every secret. Rows from before values were kept replay as they did.
func (h *ProjectsHandler) varHistoryCovers(ctx context.Context, rev *db.Revision) bool {
	service, env, ok := varTarget(rev)
	if !ok {
		return false
	}
	run, err := h.varRun(ctx, rev, false)
	if err != nil || len(run) == 0 {
		return false
	}
	_, err = h.Svc.PlanVarUndo(ctx, rev.Project, service, env, run)
	return err == nil
}

// restoreVars puts variables back to what they were after rev, or with
// undo before it, taking back every later variable change with it: only
// that exact earlier state is known to have run. dryRun answers with the
// variables it would touch and changes nothing.
func (h *ProjectsHandler) restoreVars(ctx context.Context, w http.ResponseWriter, rev *db.Revision, undo, dryRun bool) {
	service, env, ok := varTarget(rev)
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, "only variable changes can be undone; revert to an earlier revision instead")
		return
	}
	run, err := h.varRun(ctx, rev, undo)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "revision not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.fail(w, "undo revision", err)
		return
	}
	plan, err := h.Svc.PlanVarUndo(ctx, rev.Project, service, env, run)
	if err == nil {
		if !mayExec(ctx, h.DB, rev.Project) {
			if fields := plan.ExecFields(); len(fields) > 0 {
				refuseExecFields(w, fields)
				return
			}
		}
		if dryRun {
			changes, cerr := h.Svc.VarUndoChanges(ctx, plan)
			if cerr != nil {
				h.fail(w, "plan undo", cerr)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "planned", "kind": rev.Kind, "variables": plan.Names(), "changes": changes})
			return
		}
		err = h.Svc.ApplyVarUndo(projects.WithRevertOf(ctx, rev.ID), plan)
	}
	switch {
	case err == nil:
		h.auditRevert(ctx, rev, env, undo)
		writeJSON(w, http.StatusOK, map[string]any{"status": "reverted", "kind": rev.Kind, "variables": plan.Names()})
	case errors.Is(err, projects.ErrNotRevertable):
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s can't be undone: %s", rev.Summary, err.Error()))
	default:
		h.fail(w, "undo variables", err)
	}
}

var (
	errRevertUnsupported = errors.New("revert not supported for this kind")
	errRevertUnavailable = errors.New("revert unavailable")
)

// replayRevision dispatches a stored snapshot to the mutator that can replay
// it. Informational snapshots (secret writes, env creation, renames, every
// cron revision) are refused up front with ErrNotRevertable rather than
// silently no-oping.
func (h *ProjectsHandler) replayRevision(ctx context.Context, rev *db.Revision) (string, error) {
	if projects.RevisionInformational(rev.Snapshot) {
		return rev.Kind, fmt.Errorf("%w: it records what changed but stores no state to replay", projects.ErrNotRevertable)
	}
	switch rev.Kind {
	case "service":
		return "service", h.Svc.RevertServiceSnapshot(ctx, rev.Project, rev.Name, rev.Snapshot)
	case "environment":
		return "environment", h.Svc.RevertEnvironmentSnapshot(ctx, rev.Project, rev.Name, rev.Snapshot)
	case "addon":
		if h.AddonReverter == nil {
			return "addon", fmt.Errorf("%w: addon revert", errRevertUnavailable)
		}
		var snap struct {
			Patch json.RawMessage `json:"patch"`
		}
		if err := json.Unmarshal(rev.Snapshot, &snap); err != nil {
			return "addon", fmt.Errorf("decode addon revision: %w", err)
		}
		return "addon", h.AddonReverter.RevertAddon(ctx, rev.Project, rev.Name, snap.Patch)
	default:
		return rev.Kind, fmt.Errorf("%w: kind=%s", errRevertUnsupported, rev.Kind)
	}
}

// auditRevert records a revert or undo against the service it moved, so
// the service's own trail answers "who rolled this back".
func (h *ProjectsHandler) auditRevert(ctx context.Context, rev *db.Revision, env string, undo bool) {
	if h.Audit == nil {
		return
	}
	app := rev.Name
	if rev.Kind != "service" && rev.Kind != "addon" {
		var snap struct {
			Service string `json:"service"`
		}
		_ = json.Unmarshal(rev.Snapshot, &snap)
		app = snap.Service
	}
	action, verb := "revision.revert", "rolled back to"
	if undo {
		action, verb = "revision.undo", "undid"
	}
	where := ""
	if env != "" {
		where = " in " + env
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "info",
		Action:   action,
		Pipeline: rev.Project,
		App:      app,
		Phase:    env,
		Resource: "revision",
		Message:  fmt.Sprintf("%s %s change %q%s (revision %s)", verb, rev.Kind, rev.Summary, where, rev.ID),
	})
}
