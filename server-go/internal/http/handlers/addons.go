package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pgupgrade"
	"kuso/server/internal/trash"
)

// apiv1CreateAddonToDomain converts the wire shape to the internal
// request. apiv1 owns the JSON contract; addons.CreateAddonRequest
// stays as the domain shape so internal callers (preview-DB clone,
// instance-addon resolver) can keep using their private fields
// without round-tripping through the wire type.
func apiv1CreateAddonToDomain(in apiv1.CreateAddonRequest) addons.CreateAddonRequest {
	out := addons.CreateAddonRequest{
		Name:             in.Name,
		Kind:             in.Kind,
		Version:          in.Version,
		Size:             in.Size,
		HA:               in.HA,
		StorageSize:      in.StorageSize,
		Database:         in.Database,
		Variant:          in.Variant,
		UseInstanceAddon: in.UseInstanceAddon,
		TLS:              in.TLS,
		SyncReplication:  in.SyncReplication,
		// Dropping this silently created the source Secret but left the addon
		// non-external — see TestApiv1AddonMappingsCarryExternalCredentials.
		ExternalCredentials: in.ExternalCredentials,
	}
	if in.Placement != nil && (len(in.Placement.Labels) > 0 || len(in.Placement.Nodes) > 0) {
		out.Placement = &kube.KusoPlacement{Labels: in.Placement.Labels, Nodes: in.Placement.Nodes}
	}
	if in.External != nil {
		out.External = &kube.KusoAddonExternal{
			SecretName: in.External.SecretName,
			SecretKeys: in.External.SecretKeys,
		}
	}
	if in.Pooler != nil {
		out.Pooler = &kube.KusoAddonPooler{
			Enabled:         in.Pooler.Enabled,
			ExternalBackend: in.Pooler.ExternalBackend,
			Host:            in.Pooler.Host,
			Port:            in.Pooler.Port,
			PoolSize:        in.Pooler.PoolSize,
		}
	}
	return out
}

// apiv1UpdateAddonToDomain converts the wire PATCH shape. Pointer
// semantics preserved end-to-end.
func apiv1UpdateAddonToDomain(in apiv1.UpdateAddonRequest) addons.UpdateAddonRequest {
	out := addons.UpdateAddonRequest{
		Version:     in.Version,
		Size:        in.Size,
		HA:          in.HA,
		StorageSize: in.StorageSize,
		Database:    in.Database,
		TLS:         in.TLS,

		SyncReplication: in.SyncReplication,
	}
	if in.Backup != nil {
		// A type conversion, not a field copy: a field added to one
		// struct and not the other stops compiling instead of being
		// silently dropped (backup.exempt was).
		b := addons.UpdateBackupPatch(*in.Backup)
		out.Backup = &b
	}
	if in.Pooler != nil {
		out.Pooler = &addons.AddonPoolerPatch{
			Enabled:         in.Pooler.Enabled,
			ExternalBackend: in.Pooler.ExternalBackend,
			Host:            in.Pooler.Host,
			Port:            in.Pooler.Port,
			PoolSize:        in.Pooler.PoolSize,
		}
	}
	return out
}

// AddonsHandler exposes the /api/projects/:p/addons routes.
type AddonsHandler struct {
	Svc    *addons.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
	// Upgrade copies a postgres addon into a new one; nil without a cluster.
	Upgrade *pgupgrade.Service
	// Production is projects.Service.ProductionAddons. Nil leaves connection
	// values to admins.
	Production func(ctx context.Context, project string) (map[string]bool, error)
	// Bin keeps deleted addons for a while. Nil or off deletes right away.
	Bin *trash.Service
}

// Mount registers the routes onto the given chi router.
func (h *AddonsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/addons", h.List)
	r.Get("/api/instance-addons/{name}/overview", timed(h.InstanceOverview))
	r.Post("/api/projects/{project}/addons", h.Add)
	r.Delete("/api/projects/{project}/addons/{addon}", h.Delete)
	// Deleted addons whose data was kept, and bringing one back.
	r.Get("/api/projects/{project}/retained-addons", h.ListRetained)
	r.Post("/api/projects/{project}/addons/{addon}/reattach", h.Reattach)
	// Copy a postgres addon into a new one (newer major, bigger disk, other
	// variant) and switch services to it; see addons_upgrade.go.
	r.Get("/api/projects/{project}/addons/{addon}/upgrade", h.GetUpgrade)
	r.Post("/api/projects/{project}/addons/{addon}/upgrade", h.StartUpgrade)
	r.Post("/api/projects/{project}/addons/{addon}/upgrade/switch", h.SwitchUpgrade)
	r.Post("/api/projects/{project}/addons/{addon}/upgrade/rollback", h.RollbackUpgrade)
	// Edit version / size / HA / storageSize / database.
	r.Patch("/api/projects/{project}/addons/{addon}", h.Update)
	// Pin the addon's StatefulSet to a subset of nodes. PUT replaces
	// the placement struct verbatim; pass empty {} to clear.
	r.Put("/api/projects/{project}/addons/{addon}/placement", h.Placement)
	// Pods backing the addon — the datastore and any sidecar the chart
	// renders (the pooler). Answers "the Service resolves but refuses
	// connections", which is otherwise undiagnosable without cluster access.
	r.Get("/api/projects/{project}/addons/{addon}/pods", h.Pods)
	// Why a datastore won't boot: its recent log lines and kube events,
	// and replacing its pods.
	r.Get("/api/projects/{project}/addons/{addon}/logs", h.Logs)
	r.Get("/api/projects/{project}/addons/{addon}/events", h.Events)
	r.Post("/api/projects/{project}/addons/{addon}/restart", h.Restart)
	r.Get("/api/projects/{project}/addons/{addon}/secret-keys", h.SecretKeys)
	// Plaintext connection values. Gated behind secrets:read at the
	// router level so the autocomplete (keys-only) endpoint above
	// stays open to anyone with addons:read.
	r.Get("/api/projects/{project}/addons/{addon}/secret", h.Secret)
	// Re-mirror the source Secret into the addon's <name>-conn for
	// external addons. Useful after the upstream credentials rotated.
	r.Post("/api/projects/{project}/addons/{addon}/resync-external", h.ResyncExternal)
	// Re-provision the per-project DB on a shared instance addon
	// (Model 2). Rotates the password and refreshes <name>-conn.
	r.Post("/api/projects/{project}/addons/{addon}/resync-instance", h.ResyncInstance)
	// Recover from the helm-chart password drift bug: ALTER USER
	// inside the running postgres pod to match the conn secret.
	r.Post("/api/projects/{project}/addons/{addon}/repair-password", h.RepairPassword)
	// New password for a native postgres/mysql app user (DB, conn Secret,
	// consumer restart); see addons/db_rotate.go.
	r.Post("/api/projects/{project}/addons/{addon}/rotate-password", h.RotateDBPassword)
	r.Post("/api/projects/{project}/addons/{addon}/harden-role", h.HardenRole)
	// S3 credential rotation (two-phase; see addons/s3_rotate.go).
	r.Post("/api/projects/{project}/addons/{addon}/s3/rotate-credentials", h.RotateS3Credentials)
	r.Post("/api/projects/{project}/addons/{addon}/s3/revoke-previous", h.RevokePreviousS3Credentials)
	// Opt-in public TCP endpoint. POST allocates a port from the
	// configured pool and stamps spec.publicTCP; DELETE frees it.
	// Admin-only — a public database is an attack surface.
	r.Post("/api/projects/{project}/addons/{addon}/public-tcp", h.EnablePublicTCP)
	r.Delete("/api/projects/{project}/addons/{addon}/public-tcp", h.DisablePublicTCP)
}

// EnablePublicTCP opts the addon into a public TCP endpoint,
// allocating a port from the cluster's configured pool. An optional
// {sourceRanges, maxConnections} body sets or clears the access
// restrictions (also on an already-enabled addon). Returns
// {port: <N>} on success. Admin-gated.
func (h *AddonsHandler) EnablePublicTCP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireAdmin(w, r) {
		return
	}
	project := chi.URLParam(r, "project")
	name := chi.URLParam(r, "addon")
	cur, err := h.Svc.GetOwned(ctx, project, name)
	if err != nil {
		h.fail(w, "resolve addon", err)
		return
	}
	// Optional body: access restrictions. An empty body keeps the
	// addon's current ones (and allocates with none on first enable).
	var opts addons.PublicTCPOptions
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeStrict(r.Body, &opts); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	pt, err := h.Svc.EnablePublicTCP(ctx, project, name, opts)
	if err != nil {
		h.fail(w, "enable public-tcp", err)
		return
	}
	if h.Audit != nil {
		msg := fmt.Sprintf("addon %s/%s exposed on public TCP port %d", project, name, pt.Port)
		if len(pt.SourceRanges) > 0 {
			msg += fmt.Sprintf("; sourceRanges=%v", pt.SourceRanges)
		}
		if pt.MaxConnections > 0 {
			msg += fmt.Sprintf("; maxConnections=%d", pt.MaxConnections)
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "addon.public_tcp_enable",
			Pipeline: project,
			App:      name,
			Resource: "kusoaddon",
			Message:  msg,
		})
	}
	out := map[string]any{"port": pt.Port}
	if len(pt.SourceRanges) > 0 {
		out["sourceRanges"] = pt.SourceRanges
	}
	if pt.MaxConnections > 0 {
		out["maxConnections"] = pt.MaxConnections
	}
	if warn := addons.PublicTCPWarning(cur.Spec.Kind); warn != "" {
		out["warning"] = warn
	}
	writeJSON(w, http.StatusOK, out)
}

// DisablePublicTCP frees the addon's allocated TCP port back to the
// pool and removes the Traefik IngressRouteTCP on the next reconcile.
// Admin-gated. Idempotent.
func (h *AddonsHandler) DisablePublicTCP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireAdmin(w, r) {
		return
	}
	project := chi.URLParam(r, "project")
	name := chi.URLParam(r, "addon")
	if !h.requireAddonOwned(ctx, w, project, name) {
		return
	}
	if err := h.Svc.DisablePublicTCP(ctx, project, name); err != nil {
		h.fail(w, "disable public-tcp", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "addon.public_tcp_disable",
			Pipeline: project,
			App:      name,
			Resource: "kusoaddon",
			Message:  fmt.Sprintf("addon %s/%s public TCP endpoint removed", project, name),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// RepairPassword puts back an addon's lost Secrets and sets its datastore
// to the password they hold.
func (h *AddonsHandler) RepairPassword(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	if !h.requireAddonOwned(ctx, w, chi.URLParam(r, "project"), chi.URLParam(r, "addon")) {
		return
	}
	res, err := h.Svc.Repair(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"))
	if err != nil {
		h.fail(w, "repair addon password", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ResyncInstance re-provisions the per-project DB on a shared
// instance addon and rotates the password.
func (h *AddonsHandler) ResyncInstance(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	if !h.requireAddonOwned(ctx, w, chi.URLParam(r, "project"), chi.URLParam(r, "addon")) {
		return
	}
	if err := h.Svc.ResyncInstanceAddon(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon")); err != nil {
		h.fail(w, "resync instance addon", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ResyncExternal triggers a re-mirror of the user-provided Secret
// for an external addon. 404 if not external.
func (h *AddonsHandler) ResyncExternal(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	// Optional body: rotated credentials to merge into the source Secret
	// before re-mirroring. An empty body is a plain resync.
	var body struct {
		Credentials map[string]string `json:"credentials"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeStrict(r.Body, &body); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	if keys := addons.EndpointKeys(body.Credentials); len(keys) > 0 && !callerCanReadSecrets(ctx, h.DB, chi.URLParam(r, "project")) {
		writeErr(w, http.StatusForbidden, fmt.Sprintf(
			"forbidden: changing %s requires the project admin role, because the password kept with it would be sent to the new endpoint",
			strings.Join(keys, ", ")))
		return
	}
	if err := h.Svc.ResyncExternal(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"), body.Credentials); err != nil {
		h.fail(w, "resync external addon", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Secret returns the addon's connection secret as a key→value map.
// Plaintext — gate at the router with secrets:read. Used by the addon
// overview's "Connection" panel so the user can copy DATABASE_URL etc.
// to connect from psql / their app / a tunnel.
//
// Modes: no params = every plaintext value (audited; the CLI relies on
// this); ?masked=1 = credentials masked, not audited; ?key=NAME = one
// plaintext value, audited naming the key.
func (h *AddonsHandler) Secret(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	// Plaintext connection values (DB passwords, DATABASE_URL, etc.) are
	// secret VALUES: the admin role, the same boundary as reading env
	// values or opening a shell. The exception is an addon the caller may
	// tunnel to, which its credentials are for (addonTunnels).
	// SecretKeys (names only) stays at viewer.
	if !requireEnvScope(ctx, w, project, addonEnvTargets(h.Svc.Kube, h.Svc.Namespace, project, addon)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if envConfined(ctx, project) || !callerCanReadSecrets(ctx, h.DB, project) {
		t := &addonTunnels{Kube: h.Svc.Kube, Namespace: h.Svc.Namespace, DB: h.DB, Production: h.Production}
		if err := t.check(ctx, project, addon); err != nil {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
	}
	if !h.requireAddonOwned(ctx, w, project, addon) {
		return
	}
	q := r.URL.Query()
	if q.Has("key") && q.Get("masked") != "" {
		writeErr(w, http.StatusBadRequest, "masked and key are mutually exclusive")
		return
	}
	if q.Has("key") && q.Get("key") == "" {
		writeErr(w, http.StatusBadRequest, "key must not be empty")
		return
	}
	values, err := h.Svc.SecretValues(ctx, project, addon)
	if err != nil {
		h.fail(w, "addon secret", err)
		return
	}
	// ?masked=1 discloses no credential (only coordinates like host/port
	// and redacted URLs), so it is not audited — the overview polls it.
	if q.Get("masked") == "1" || q.Get("masked") == "true" {
		display, masked := maskConnValues(values)
		writeJSON(w, http.StatusOK, map[string]any{"values": display, "masked": masked})
		return
	}
	if key := q.Get("key"); key != "" {
		v, ok := values[key]
		if !ok {
			writeErr(w, http.StatusNotFound, "key not found")
			return
		}
		if h.Audit != nil {
			h.Audit.Log(ctx, audit.Entry{
				User:     auditUser(ctx),
				Severity: "warn",
				Action:   "addon.secret_read",
				Pipeline: project,
				App:      addon,
				Resource: "kusoaddon",
				Message:  fmt.Sprintf("connection credential %s read for addon %s/%s", key, project, addon),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"values": map[string]string{key: v}})
		return
	}
	// Audit the plaintext-credential read. The mutating addon actions are
	// already logged; the read that actually discloses DB passwords /
	// DATABASE_URL must leave a trail too, so an incident responder can
	// see what a compromised admin token exfiltrated. Values are never
	// recorded — only that a disclosure happened, by whom.
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "addon.secret_read",
			Pipeline: project,
			App:      addon,
			Resource: "kusoaddon",
			Message:  fmt.Sprintf("connection credentials read for addon %s/%s", project, addon),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"values": values})
}

// SecretKeys is GET /api/projects/{project}/addons/{addon}/secret-keys.
// Lists keys in the addon's connection secret without ever exposing the
// values. Used by the frontend ${{ }} reference autocomplete.
func (h *AddonsHandler) SecretKeys(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	if !h.requireAddonOwned(ctx, w, chi.URLParam(r, "project"), chi.URLParam(r, "addon")) {
		return
	}
	keys, err := h.Svc.SecretKeys(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"))
	if err != nil {
		h.fail(w, "addon secret keys", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// addonDeleteBudget covers a drop on the shared server and one write per env.
const addonDeleteBudget = time.Minute

func addonsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 10*time.Second)
}

// requireAddonOwned verifies that the {addon} URL param resolves to a CR
// actually owned by {project} (addons.Service.GetOwned) and writes the
// error response when it doesn't. Addon names are accepted in both the
// short ("pg") and pre-qualified ("myproj-pg") forms, and with
// overlapping project names (foo vs foo-bar) the pre-qualified form can
// resolve to a sibling project's CR — requireProjectAccess alone doesn't
// catch that. Add/Update/Placement/Delete enforce ownership inside
// addons.Service; this guard covers the routes whose implementations
// fetch by CR name in sibling files (secret keys/values, public-tcp,
// repair, instance resync).
func (h *AddonsHandler) requireAddonOwned(ctx context.Context, w http.ResponseWriter, project, addon string) bool {
	if _, err := h.Svc.GetOwned(ctx, project, addon); err != nil {
		h.fail(w, "resolve addon", err)
		return false
	}
	return true
}

func (h *AddonsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	if !requireParent(ctx, w, h.Svc.Kube, h.Svc.Namespace, chi.URLParam(r, "project"), "") {
		return
	}
	out, err := h.Svc.List(ctx, chi.URLParam(r, "project"))
	if err != nil {
		h.fail(w, "list addons", err)
		return
	}
	writeJSON(w, http.StatusOK, h.Svc.WithLiveStatus(notInBin(out)))
}

func (h *AddonsHandler) Pods(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, addonEnvTargets(h.Svc.Kube, h.Svc.Namespace, project, chi.URLParam(r, "addon"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListPods(ctx, project, chi.URLParam(r, "addon"))
	if err != nil {
		h.fail(w, "list addon pods", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// Logs is Editor, not Viewer like a service's: a datastore logs the
// statements that fail, data included.
func (h *AddonsHandler) Logs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, addonEnvTargets(h.Svc.Kube, h.Svc.Namespace, project, chi.URLParam(r, "addon"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	tail, _ := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64)
	out, err := h.Svc.Logs(ctx, project, chi.URLParam(r, "addon"), tail)
	if err != nil {
		h.fail(w, "addon logs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": out})
}

func (h *AddonsHandler) Events(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, addonEnvTargets(h.Svc.Kube, h.Svc.Namespace, project, chi.URLParam(r, "addon"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.Events(ctx, project, chi.URLParam(r, "addon"))
	if err != nil {
		h.fail(w, "addon events", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

func (h *AddonsHandler) Restart(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	restarted, err := h.Svc.Restart(ctx, project, addon)
	if err != nil {
		h.fail(w, "restart addon", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "addon.restart",
			Pipeline: project,
			App:      addon,
			Resource: "kusoaddon",
			Message:  fmt.Sprintf("restarted addon %q in project %q (%s)", addon, project, strings.Join(restarted, ", ")),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"restarted": restarted})
}

func (h *AddonsHandler) Add(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.CreateAddonRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	req := apiv1CreateAddonToDomain(wire)
	if req.AdoptsWithPoolerTarget() && !callerCanReadSecrets(ctx, h.DB, project) {
		refusePoolerTarget(w)
		return
	}
	out, err := h.Svc.Add(ctx, project, req)
	if err != nil && !(errors.Is(err, addons.ErrEnvRefresh) && out != nil) {
		err = binHolds(ctx, h.Bin, err, addons.ErrConflict, trash.KindAddon, project, isName(req.Name))
		h.fail(w, "add addon", err)
		return
	}
	var warns []string
	if err != nil {
		// The addon exists; only the envFrom refresh failed. A 500 here
		// made the client retry into a 409.
		h.Logger.Warn("add addon: env refresh", "project", project, "addon", req.Name, "err", err)
		warns = append(warns, err.Error())
	}
	if warn := noBackupWarning(out); warn != "" {
		warns = append(warns, warn)
	}
	warns = append(warns, h.mountWarnings(ctx, project, req.Name, out)...)
	setWarning(w, warns)
	if h.Audit != nil {
		// Addon provisioning is privileged: it allocates persistent
		// storage and (for Postgres/Redis/etc) generates credentials
		// auto-injected into every service env in the project.
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "addon.create",
			Pipeline: project,
			App:      req.Name,
			Resource: "kusoaddon",
			Message:  fmt.Sprintf("created addon %q (%s) in project %q", req.Name, req.Kind, project),
		})
	}
	writeJSON(w, http.StatusCreated, out)
}

// mountWarnings says which services a new addon did not reach, or reached in
// a way its user may not expect.
func (h *AddonsHandler) mountWarnings(ctx context.Context, project, name string, a *kube.KusoAddon) []string {
	if a == nil {
		return nil
	}
	if why := a.Annotations[kube.AnnotationMountOnRequest]; why != "" {
		return []string{fmt.Sprintf("not mounted anywhere: %s, so mounting it would repoint running services. To use it in one: kuso project addon subscribe %s <service> %s (it then replaces those variables)", why, project, name)}
	}
	envs, err := h.Svc.NamedEnvsMounting(ctx, project, a)
	if err != nil {
		return []string{"could not check which environments share it: " + err.Error()}
	}
	if len(envs) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s also use this addon, sharing its data with production: they have no copy of their own (recreate the environment to give it one)", strings.Join(envs, ", "))}
}

// setWarning puts warns in the warning header, which holds one line.
func setWarning(w http.ResponseWriter, warns []string) {
	if len(warns) > 0 {
		w.Header().Set(headerKusoWarning, strings.Join(strings.Fields(strings.Join(warns, "; ")), " "))
	}
}

// noBackupWarning says that kuso cannot back up what the new addon will hold.
func noBackupWarning(a *kube.KusoAddon) string {
	if a == nil || kube.AddonKindHasBackupProducer(a.Spec.Kind) || a.Spec.UseInstanceAddon != "" || isExternalAddon(a) {
		return ""
	}
	return "not backed up: kuso has no backup for " + a.Spec.Kind + " addons; if the volume is lost or the addon is purged, its data is gone"
}

// Update applies a partial update to the addon spec. Body shape is
// apiv1.UpdateAddonRequest — pointer fields, nil means "leave
// alone". Returns the updated CR so the UI can re-baseline.
func (h *AddonsHandler) Update(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.UpdateAddonRequest
	if err := decodeStrict(r.Body, &wire); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	// The backup bucket is where production dumps get written with the
	// instance's S3 credentials, which can reach buckets no project owns
	// (BLOB-10): moving it is an instance-admin action, and the new bucket
	// must be one that key can actually reach. Re-sending the current
	// value (whole-form saves) stays at Editor.
	if wire.Backup != nil && wire.Backup.Bucket != nil {
		cur, err := h.Svc.GetOwned(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"))
		if err != nil {
			h.fail(w, "update addon", err)
			return
		}
		current := ""
		if cur.Spec.Backup != nil {
			current = cur.Spec.Backup.Bucket
		}
		if next := strings.TrimSpace(*wire.Backup.Bucket); next != current {
			if !isInstanceAdmin(ctx) {
				writeErr(w, http.StatusForbidden, "changing an addon's backup bucket needs an instance admin")
				return
			}
			if next != "" && h.Svc.Kube != nil && h.Svc.Kube.Clientset != nil {
				if err := backupBucketReachable(ctx, h.Svc.Kube, h.Svc.Namespace, next); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
			}
		}
	}
	req := apiv1UpdateAddonToDomain(wire)
	if req.Pooler != nil && !callerCanReadSecrets(ctx, h.DB, chi.URLParam(r, "project")) {
		cur, err := h.Svc.GetOwned(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"))
		if err != nil {
			h.fail(w, "update addon", err)
			return
		}
		if addons.PoolerTargetChanged(cur.Spec, req.Pooler) {
			refusePoolerTarget(w)
			return
		}
	}
	dryRun, ok := queryDryRun(w, r)
	if !ok {
		return
	}
	if dryRun {
		prev, err := h.Svc.PreviewUpdate(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"), req)
		if err != nil {
			h.fail(w, "preview addon update", err)
			return
		}
		writeJSON(w, http.StatusOK, prev)
		return
	}
	out, err := h.Svc.Update(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"), req)
	if err != nil {
		h.fail(w, "update addon", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// refusePoolerTarget answers a caller who may not read the addon's password
// but picked the host the pooler would send it to.
func refusePoolerTarget(w http.ResponseWriter) {
	writeErr(w, http.StatusForbidden, "forbidden: changing the pooler's host, port or external backend requires the project admin role, because the addon's password is sent there")
}

// Placement updates spec.placement on a KusoAddon CR. Body shape
// matches kube.KusoPlacement: {labels: {…}, nodes: […]}. An empty
// body / null clears placement (schedule anywhere).
func (h *AddonsHandler) Placement(w http.ResponseWriter, r *http.Request) {
	var body kube.KusoPlacement
	if err := decodeStrict(r.Body, &body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := addonsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	// Pass nil when both fields are empty so the server stores no
	// placement at all (and the helm chart skips the nodeSelector
	// block) instead of an empty struct that some clients might
	// surface as "is set, just empty."
	var p *kube.KusoPlacement
	if len(body.Labels) > 0 || len(body.Nodes) > 0 {
		p = &body
	}
	if err := h.Svc.SetPlacement(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "addon"), p); err != nil {
		h.fail(w, "addon placement", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *AddonsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	// Detached: cut off halfway, the addon is gone and its data is not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), addonDeleteBudget)
	defer cancel()
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// Typed-confirmation guard: caller must echo the addon name in
	// ?confirm=<addon>. The PVC's reclaim policy is the cluster
	// default (Delete on a stock k3s install) — without this gate a
	// stray DELETE wipes the customer DB with no recovery. The UI
	// makes the user type the addon name into a confirm field;
	// CLI / API callers pass it explicitly.
	if r.URL.Query().Get("confirm") != addon {
		writeErr(w, http.StatusBadRequest, "addon delete requires ?confirm=<addon-name> to acknowledge data loss")
		return
	}
	purge := r.URL.Query().Get("purgeData") == "true"
	if moveToBin(ctx, w, r, h.Bin, h.Audit, trash.KindAddon, project, addon, purge) {
		return
	}
	// Dropping the data right away is what purging it from the bin is.
	if purge && !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleAdmin) {
		return
	}
	if err := h.Svc.DeleteWith(ctx, project, addon, addons.DeleteOptions{PurgeData: purge, Force: r.URL.Query().Get("force") == "true"}); err != nil {
		if errors.Is(err, addons.ErrPurgeIncomplete) && h.Audit != nil {
			h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "critical", Action: "addon.delete", Pipeline: project, App: addon,
				Resource: "kusoaddon", Message: err.Error()})
		}
		if errors.Is(err, addons.ErrPurgeIncomplete) || !errors.Is(err, addons.ErrEnvRefresh) {
			h.fail(w, "delete addon", err)
			return
		}
		// The CR (and with purge, the data) is already gone: report
		// success and keep the audit record of the destructive step.
		h.Logger.Warn("delete addon: env refresh", "project", project, "addon", addon, "err", err)
		w.Header().Set(headerKusoWarning, err.Error())
	}
	forgetBinned(ctx, w, h.Bin, h.Logger, trash.KindAddon, project, addon, purge)
	if h.Audit != nil {
		uid := ""
		if c, ok := auth.ClaimsFromContext(ctx); ok && c != nil {
			uid = c.UserID
		}
		sev, msg := "warn", "addon deleted; data kept"
		if purge {
			sev, msg = "critical", "addon deleted with its data"
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     uid,
			Severity: sev,
			Action:   "addon.delete",
			Pipeline: project,
			App:      addon,
			Resource: "kusoaddon",
			Message:  msg,
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// addonReferencedCode marks the refusal ?force=true overrides.
const addonReferencedCode = "addon_referenced"

// headerKusoWarning carries a non-fatal problem on an otherwise
// successful write (the change landed; a follow-up step didn't).
const headerKusoWarning = "X-Kuso-Warning"

// InstanceOverview reports one shared instance Postgres: the server, every
// database on it and who uses each. Admin-only (it reads every project).
// GET /api/instance-addons/{name}/overview.
func (h *AddonsHandler) InstanceOverview(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	out, err := h.Svc.InstanceOverview(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		h.fail(w, "instance overview", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *AddonsHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, addons.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, addons.ErrNotFound, "addon"))
	case errors.Is(err, addons.ErrReferenced):
		writeErrCode(w, http.StatusConflict, err.Error(), addonReferencedCode)
	case errors.Is(err, addons.ErrConflict):
		// Pass the wrapped error through so the UI can show
		// "addon kuso-hello-go/postgres already exists" instead of
		// a bare "409 Conflict" toast.
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, addons.ErrPurge), errors.Is(err, addons.ErrPurgeIncomplete):
		h.Logger.Error("addons handler", "op", op, "err", err)
		writeErr(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, addons.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		if status, ok := kubeErrStatus(err); ok {
			writeErr(w, status, err.Error())
			return
		}
		h.Logger.Error("addons handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
