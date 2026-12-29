package handlers

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/version"
)

// ExportHandler sends a project's full spec (project + services +
// envs + addons + secrets) as a tar.gz over a single HTTP response.
//
// Scope: this is a SPEC export. Addon data (postgres rows, redis
// keys, S3 objects) is NOT included — moving live data is a separate
// concern handled by `kuso addon-backup`. Including pg_dump inside an
// HTTP response would block the request for the duration of the dump
// and hold the data in memory; the addon-backup tooling
// streams to S3 directly and is the right primitive for data motion.
//
// The export is deterministic enough for `diff` to be useful between
// two snapshots taken in quick succession, but timestamps in the
// underlying CRs will of course drift across them.
type ExportHandler struct {
	Projects       ProjectsAPI
	Addons         *addons.Service
	ProjectSecrets *projectsecrets.Service
	Kube           *kube.Client
	NSResolver     *kube.ProjectNamespaceResolver
	Namespace      string
	DB             *db.DB
	Logger         *slog.Logger
	// Audit records the export. This is the largest single credential
	// disclosure in the API — a tarball of every secret in the project —
	// and it was going unlogged while a single addon's secret read WAS
	// audited. The Mount comment below has always claimed the POST verb
	// was chosen because export "produces a side effect (audit log
	// entry)"; this field is what finally makes that true. nil = no
	// audit sink wired (kube-less/test installs).
	Audit *audit.Service
}

// Mount registers POST /api/projects/{project}/export on the bearer
// router. POST because it produces a side effect (audit log entry)
// and to mirror the /import endpoint. Also wires POST
// /api/projects/import to ingest a tarball produced by Export.
func (h *ExportHandler) Mount(r chi.Router) {
	r.Post("/api/projects/{project}/export", h.Export)
	r.Post("/api/projects/import", h.Import)
}

// exportManifest is the top-level JSON written to manifest.json in
// every export tarball. version is the source instance's kuso build;
// schema is the export format version (bump on breaking changes).
type exportManifest struct {
	Schema      int       `json:"schema"`
	KusoVersion string    `json:"kusoVersion"`
	ExportedAt  time.Time `json:"exportedAt"`
	Project     string    `json:"project"`
	// Counts so the importer can sanity-check it isn't truncated.
	Services     int `json:"services"`
	Environments int `json:"environments"`
	Addons       int `json:"addons"`
	// IncludesAddonData is always false today — the field is here so
	// future versions that DO bundle pg_dump can flip it without a
	// schema bump.
	IncludesAddonData bool `json:"includesAddonData"`
}

// Export writes a tar.gz with the project's spec + secrets. See the
// package comment on this type for what's in scope.
func (h *ExportHandler) Export(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	if project == "" {
		writeErr(w, http.StatusBadRequest, "missing project")
		return
	}
	// Export tars the WHOLE project including resolved secret values +
	// inline env-var values — a one-shot mass credential exfiltration
	// surface. In role-system v2 that's admin-only (the same boundary as
	// reading any single secret value, and matching Import, which is
	// already admin-gated). callerCanReadSecrets is the project-scoped
	// admin check.
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: exporting a project (which includes secret values) requires the admin role")
		return
	}
	if h.Projects == nil || h.Addons == nil || h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "export not wired")
		return
	}

	// Pull spec data up-front so we can include accurate counts in
	// the manifest. The describe path uses the projects.Service's
	// own caches so this is cheap.
	desc, err := h.Projects.Describe(ctx, project)
	if err != nil {
		if errors.Is(err, projects.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		h.Logger.Error("export: describe", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	addonList, err := h.Addons.List(ctx, project)
	if err != nil {
		h.Logger.Error("export: list addons", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}

	manifest := exportManifest{
		Schema:       1,
		KusoVersion:  version.Version(),
		ExportedAt:   time.Now().UTC(),
		Project:      project,
		Services:     len(desc.Services),
		Environments: len(desc.Environments),
		Addons:       len(addonList),
	}

	// The archive is complete before the first byte goes out: a secret that
	// can't be read fails the export, since an import takes one that isn't in
	// the archive as one that had no values.
	archive, err := h.exportArchive(ctx, project, manifest, desc, addonList)
	if err != nil {
		h.Logger.Error("export", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "the project could not be read in full, so nothing was exported; try again")
		return
	}

	// Audited before the archive is sent, so a download cut short is on
	// record too, and at severity=warn to match addon.secret_read — this is
	// the strictly larger disclosure of the two (every secret in the project,
	// not one addon's). Values are never recorded.
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "project.export",
			Pipeline: project,
			Resource: "kusoproject",
			Message: fmt.Sprintf("project %s exported with secret values (%d services, %d envs, %d addons)",
				project, manifest.Services, manifest.Environments, manifest.Addons),
		})
	}
	h.Logger.Info("project exported",
		"project", project,
		"services", manifest.Services,
		"envs", manifest.Environments,
		"addons", manifest.Addons,
	)

	filename := fmt.Sprintf("kuso-export-%s-%s.tar.gz", project, time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
	if _, err := w.Write(archive); err != nil {
		h.Logger.Warn("export: send", "project", project, "err", err)
	}
}

// exportArchive builds the tar.gz of a project.
func (h *ExportHandler) exportArchive(ctx context.Context, project string, manifest exportManifest, desc *projects.DescribeResponse, addonList []kube.KusoAddon) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeJSON := func(path string, v any) error {
		body, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: path, Size: int64(len(body)), Mode: 0o600, ModTime: time.Now().UTC()}); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if _, err := tw.Write(body); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	}
	// writeSecret stores data, or nothing when the Secret isn't there.
	writeSecret := func(path string, data map[string]string, err error) error {
		if err != nil {
			return fmt.Errorf("read for %s: %w", path, err)
		}
		if data == nil {
			return nil
		}
		return writeJSON(path, data)
	}

	if err := writeJSON("manifest.json", manifest); err != nil {
		return nil, err
	}
	if err := writeJSON("project.json", desc.Project); err != nil {
		return nil, err
	}
	// Strip server-only metadata so re-import doesn't accidentally
	// preserve managedFields / resourceVersion that would be wrong on
	// the destination cluster. We keep .spec and .metadata.{name,
	// labels, annotations} which is all the importer needs.
	for i := range desc.Services {
		stripServerMeta(&desc.Services[i].ObjectMeta)
		if err := writeJSON(fmt.Sprintf("services/%s.json", desc.Services[i].Name), desc.Services[i]); err != nil {
			return nil, err
		}
	}
	for i := range desc.Environments {
		stripServerMeta(&desc.Environments[i].ObjectMeta)
		if err := writeJSON(fmt.Sprintf("envs/%s.json", desc.Environments[i].Name), desc.Environments[i]); err != nil {
			return nil, err
		}
	}
	for i := range addonList {
		stripServerMeta(&addonList[i].ObjectMeta)
		if err := writeJSON(fmt.Sprintf("addons/%s.json", addonList[i].Name), addonList[i]); err != nil {
			return nil, err
		}
	}

	ns := h.nsFor(ctx, project)
	// The project's shared secrets.
	if h.ProjectSecrets != nil {
		var data map[string]string
		sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, projectsecrets.SecretName(project), metav1.GetOptions{})
		switch {
		case err == nil:
			data = secretStringData(sec)
		case apierrors.IsNotFound(err):
			err = nil
		}
		if err := writeSecret("secrets/project.json", data, err); err != nil {
			return nil, err
		}
	}

	// Per-env Secrets, "<env>-secrets" in the project's namespace.
	for _, env := range desc.Environments {
		data, err := h.ownedSecretData(ctx, ns, project, env.Name+"-secrets")
		if err := writeSecret(fmt.Sprintf("secrets/envs/%s.json", env.Name), data, err); err != nil {
			return nil, err
		}
	}

	// Service-scoped Secrets (<project>-<service>-secrets): where `kuso env
	// set` literals and `kuso secret set` without --env live. Keyed by the
	// service CR name; the importer rebuilds the Secret name from it.
	for _, svc := range desc.Services {
		short := strings.TrimPrefix(svc.Name, project+"-")
		data, err := h.ownedSecretData(ctx, ns, project, kube.ServiceSecretName(project, short))
		if err := writeSecret(fmt.Sprintf("secrets/services/%s.json", svc.Name), data, err); err != nil {
			return nil, err
		}
	}

	// External addons' credentials. Only a source Secret kuso minted for the
	// addon (external-source=true) is exported; a Secret the user adopted
	// with --secret is theirs and the importer reports it as missing.
	for i := range addonList {
		a := &addonList[i]
		if a.Spec.External == nil || a.Spec.External.SecretName == "" {
			continue
		}
		data, err := h.externalSourceData(ctx, ns, project, a)
		if err := writeSecret(fmt.Sprintf("secrets/external/%s.json", a.Name), data, err); err != nil {
			return nil, err
		}
	}

	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ownedSecretData returns the decoded data of the Secret name, or nil when
// it is missing or belongs to another project. The name is built by
// concatenation ("<env>-secrets" for env "a-b-c" is also project "a-b"'s
// service "c" Secret), so a plain Get put other projects' values in the
// archive.
func (h *ExportHandler) ownedSecretData(ctx context.Context, ns, project, name string) (map[string]string, error) {
	sec, err := h.Kube.GetOwnedSecret(ctx, ns, project, name)
	if err != nil {
		if kube.IsNotFoundOrNotOwned(err) {
			return nil, nil
		}
		return nil, err
	}
	return secretStringData(sec), nil
}

// stripPITR drops WAL archiving, a past restore and an upgrade from an
// imported addon: they belong to the source's data, which an import does not
// carry.
func stripPITR(a *kube.KusoAddon) {
	a.Spec.RestoreFrom = nil
	if a.Spec.Backup != nil {
		a.Spec.Backup.PITR = nil
	}
	for _, k := range []string{pitr.EnabledAtAnnotation, pitr.CleanupAnnotation, pitr.RestoreResultAnnotation, kube.AnnotationPGUpgrade, kube.AnnotationFrozenFor} {
		delete(a.Annotations, k)
	}
}

// externalSourceData returns the external addon's source Secret data when
// kuso created that Secret for this addon, else nil.
func (h *ExportHandler) externalSourceData(ctx context.Context, ns, project string, a *kube.KusoAddon) (map[string]string, error) {
	sec, err := h.Kube.GetOwnedSecret(ctx, ns, project, a.Spec.External.SecretName)
	if err != nil {
		if kube.IsNotFoundOrNotOwned(err) {
			return nil, nil
		}
		return nil, err
	}
	if sec.Labels[externalSourceLabel] != "true" || sec.Labels[addonLabel] != a.Name {
		return nil, nil
	}
	return secretStringData(sec), nil
}

const (
	externalSourceLabel = "kuso.sislelabs.com/external-source"
	addonLabel          = "kuso.sislelabs.com/addon"
)

func secretStringData(sec *corev1.Secret) map[string]string {
	data := make(map[string]string, len(sec.Data))
	for k, v := range sec.Data {
		data[k] = string(v)
	}
	return data
}

// restoreSecret creates or refreshes an imported Secret in the project's
// namespace. Only "<project>-…" names are written, and an existing Secret
// another project owns is never overwritten: the archive is caller input
// and the namespace may be shared.
func (h *ExportHandler) restoreSecret(ctx context.Context, ns, project, name string, labels, data map[string]string) error {
	if !strings.HasPrefix(name, project+"-") {
		return fmt.Errorf("refusing to write %s: not a %s-… name", name, project)
	}
	byteData := make(map[string][]byte, len(data))
	for k, v := range data {
		byteData[k] = []byte(v)
	}
	all := map[string]string{kube.LabelProject: project}
	for k, v := range labels {
		all[k] = v
	}
	secrets := h.Kube.Clientset.CoreV1().Secrets(ns)
	_, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: all},
		Data:       byteData,
	}, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create: %w", err)
	}
	// Update in place: an idempotent re-import refreshes the values.
	existing, err := h.Kube.GetOwnedSecret(ctx, ns, project, name)
	if err != nil {
		if errors.Is(err, kube.ErrNotOwned) {
			return fmt.Errorf("a Secret of that name belongs to another project; not overwritten")
		}
		return fmt.Errorf("get existing: %w", err)
	}
	existing.Data = byteData
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	for k, v := range all {
		existing.Labels[k] = v
	}
	if _, err := secrets.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update: %w", err)
	}
	return nil
}

// restoreExternalSource recreates an external addon's kuso-created source
// Secret from the archive, before the addon CR, so the conn mirror has
// something to read. Returns the number of keys restored.
func (h *ExportHandler) restoreExternalSource(ctx context.Context, ns, project string, a *kube.KusoAddon, raw []byte) (int, error) {
	if raw == nil {
		if _, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, a.Spec.External.SecretName, metav1.GetOptions{}); err == nil {
			return 0, nil
		}
		return 0, fmt.Errorf("source secret %s is not in the archive (it was not created by kuso); create it, then run `kuso project addon resync-external`", a.Spec.External.SecretName)
	}
	var data map[string]string
	if err := json.Unmarshal(raw, &data); err != nil {
		return 0, fmt.Errorf("decode source secret: %w", err)
	}
	labels := map[string]string{externalSourceLabel: "true", addonLabel: a.Name}
	if err := h.restoreSecret(ctx, ns, project, a.Spec.External.SecretName, labels, data); err != nil {
		return 0, fmt.Errorf("source secret %s: %w", a.Spec.External.SecretName, err)
	}
	return len(data), nil
}

// Import ingest limits. MaxImportRequestBytes is exported because the
// router's global body-cap middleware (1 MiB everywhere else) must
// carve out the import route for the documented 16 MiB to actually
// work — MaxBytesReader wrapping is outermost-wins, so the handler's
// own cap can't raise it. The decompression-side limits bound what a
// hostile (or corrupt) tarball can expand to in memory: total
// decompressed bytes, per-entry size, and entry count.
const (
	MaxImportRequestBytes = 16 << 20 // compressed upload cap (documented)
	maxImportDecompressed = 64 << 20 // total decompressed budget
	maxImportEntryBytes   = 16 << 20 // single tar entry cap
	maxImportEntries      = 4096     // tar entry count cap
)

// importResult is what /api/projects/import returns on success.
type importResult struct {
	Project      string   `json:"project"`
	Services     int      `json:"services"`
	Environments int      `json:"environments"`
	Addons       int      `json:"addons"`
	Secrets      int      `json:"secrets"`
	Warnings     []string `json:"warnings,omitempty"`
}

// Import ingests a tar.gz produced by Export and recreates the
// project + services + envs + addons + secrets on this cluster.
//
// Body: the raw tar.gz from Export (Content-Type doesn't matter; we
// sniff gzip magic).
//
// Query params:
//
//	policy=error    — refuse if the project name already exists (default)
//	policy=rename   — auto-suffix the project name on conflict, e.g.
//	                  "shop" → "shop-imported-20260512-1530"
//	policy=overwrite — delete the existing project first (DESTRUCTIVE).
//	                  Addon data stays and the imported addons pick it up.
//
// Domains in the spec are preserved. The handler does NOT warn on
// host clashes during ingest — the user explicitly asked to keep
// domains and we trust their judgement. Operators about to import
// over the same cluster's existing project should use policy=rename
// or policy=overwrite, not error.
//
// Admin-only because the import creates resources across the whole
// project namespace and bypasses the per-resource Deployer gate.
func (h *ExportHandler) Import(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Projects == nil || h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "import not wired")
		return
	}
	// Long deadline — recreating ~20 CRs across the operator's
	// 60s reconcile cadence can take a couple of minutes. The
	// individual kube writes are sub-second; this is mostly for
	// the operator handshake on each helm release. Detached: a client that
	// gives up must not stop it between the delete and the recreate.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 6*time.Minute)
	defer cancel()

	// Cap upload size at 16 MiB. A spec-only export is typically
	// tens of KB; 16 MiB is room for an unusually-busy project
	// while bounding the memory we'll hold. The router's global
	// 1 MiB body-cap middleware exempts this route (it keys on
	// MaxImportRequestBytes) — this inner reader is belt-and-braces.
	body := http.MaxBytesReader(w, r.Body, MaxImportRequestBytes)
	defer body.Close()

	gz, err := gzip.NewReader(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "expected gzip-compressed tar (Export output)")
		return
	}
	defer gz.Close()
	// Bound the DECOMPRESSED size too: the request cap above only
	// limits compressed bytes, and gzip bombs expand ~1000x. The
	// LimitedReader budget is checked in the error paths below so a
	// bomb reports 413, not a confusing "unexpected EOF".
	lr := &io.LimitedReader{R: gz, N: maxImportDecompressed + 1}
	tr := tar.NewReader(lr)

	// First pass: load every file into memory keyed by path. Two-pass
	// is required because the manifest can appear anywhere in the
	// archive; rewinding a tar stream isn't free and the spec data
	// is small enough that in-memory is fine.
	files := map[string][]byte{}
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			// A malformed archive (bad header, truncated stream) is a
			// client error — treating it like EOF would silently import
			// a partial project.
			if lr.N <= 0 {
				writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d MiB decompressed", maxImportDecompressed>>20))
				return
			}
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("malformed tar: %v", err))
			return
		}
		if entries++; entries > maxImportEntries {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("archive has more than %d entries", maxImportEntries))
			return
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		// hdr.Size is attacker-controlled — cap it BEFORE the
		// allocation, or a header claiming terabytes OOMs the server
		// without a single payload byte.
		if hdr.Size < 0 || hdr.Size > maxImportEntryBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("tar entry %s exceeds %d MiB", hdr.Name, maxImportEntryBytes>>20))
			return
		}
		buf := make([]byte, hdr.Size)
		if _, err := io.ReadFull(tr, buf); err != nil {
			if lr.N <= 0 {
				writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d MiB decompressed", maxImportDecompressed>>20))
				return
			}
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("tar read %s: %v", hdr.Name, err))
			return
		}
		files[hdr.Name] = buf
	}

	rawManifest, ok := files["manifest.json"]
	if !ok {
		writeErr(w, http.StatusBadRequest, "manifest.json missing — is this a kuso export tarball?")
		return
	}
	var manifest exportManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("manifest decode: %v", err))
		return
	}
	if manifest.Schema != 1 {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported export schema %d (this kuso supports schema 1)", manifest.Schema))
		return
	}
	if manifest.Project == "" {
		writeErr(w, http.StatusBadRequest, "manifest has no project name")
		return
	}

	arch, err := decodeArchive(files, manifest)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	proj := arch.project
	if err := projects.CheckReservedProjectName(proj.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	policy := r.URL.Query().Get("policy")
	if policy == "" {
		policy = "error"
	}
	desiredName := proj.Name
	switch policy {
	case "error", "rename", "overwrite":
	default:
		writeErr(w, http.StatusBadRequest, "policy must be one of: error, rename, overwrite")
		return
	}
	ns := h.Namespace
	if proj.Spec.Namespace != "" {
		ns = proj.Spec.Namespace
	}
	out := importResult{}
	// Conflict detection.
	existing, err := h.Projects.Get(ctx, desiredName)
	if err != nil && !errors.Is(err, projects.ErrNotFound) {
		h.Logger.Error("import: look up project", "project", desiredName, "err", err)
		writeErr(w, http.StatusInternalServerError, "could not check whether the project exists; nothing was changed")
		return
	}
	var left []string
	if existing == nil {
		if left, err = h.remains(ctx, desiredName, ns); err != nil {
			h.Logger.Error("import: look for leftovers", "project", desiredName, "err", err)
			writeErr(w, http.StatusInternalServerError, "could not check whether anything of an earlier project is left; nothing was changed")
			return
		}
	}
	replacing := policy == "overwrite" && (existing != nil || len(left) > 0)
	switch {
	case policy == "rename" && (existing != nil || len(left) > 0):
		desiredName = fmt.Sprintf("%s-imported-%s", proj.Name, time.Now().UTC().Format("20060102-1504"))
		if proj.Spec.Namespace != "" {
			// The archived one is the existing project's.
			proj.Spec.Namespace = projects.DefaultNamespace(desiredName)
			ns = proj.Spec.Namespace
		}
	case policy != "overwrite" && existing != nil:
		writeErr(w, http.StatusConflict, fmt.Sprintf("project %q already exists; pass ?policy=rename or ?policy=overwrite", desiredName))
		return
	case policy != "overwrite" && len(left) > 0:
		writeErr(w, http.StatusConflict, fmt.Sprintf("an earlier project %q is not entirely gone (%s); retry in a moment, or pass ?policy=overwrite to replace what is left", desiredName, strings.Join(left, ", ")))
		return
	}
	// An overwritten project's own namespace is there already; checkOverwrite
	// refuses any other.
	if ns != h.Namespace && !(replacing && existing != nil) {
		if err := h.Projects.CheckNamespace(ctx, desiredName, ns); err != nil {
			code := http.StatusInternalServerError
			switch {
			case errors.Is(err, projects.ErrInvalid):
				code = http.StatusBadRequest
			case errors.Is(err, projects.ErrConflict):
				code = http.StatusConflict
			}
			writeErr(w, code, "nothing was changed: "+err.Error())
			return
		}
		if err := h.Kube.EnsureNamespace(ctx, ns); err != nil {
			h.Logger.Error("import: prepare namespace", "namespace", ns, "err", err)
			writeErr(w, http.StatusConflict, fmt.Sprintf("could not prepare namespace %q, nothing was changed: %v", ns, err))
			return
		}
	}

	// The audit middleware skips failed requests, and one that failed after
	// the delete has changed the most.
	outcome := ""
	record := func() {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "critical", Action: "project.import", Pipeline: desiredName, Resource: "kusoproject",
			Message: fmt.Sprintf("imported project %q from an archive of %s (policy %s): %d services, %d environments, %d addons, %d secret values, %d warnings%s",
				desiredName, manifest.ExportedAt.UTC().Format("2006-01-02 15:04 MST"), policy, out.Services, out.Environments, out.Addons, out.Secrets, len(out.Warnings), outcome),
		})
	}
	if replacing {
		oldNS := ns
		if existing != nil {
			oldNS = h.Namespace
			if existing.Spec.Namespace != "" {
				oldNS = existing.Spec.Namespace
			}
		}
		if err := h.checkOverwrite(ctx, arch, oldNS, ns); err != nil {
			writeErr(w, http.StatusConflict, "nothing was changed: "+err.Error())
			return
		}
		if existing == nil {
			// The delete works from the project, and an earlier one went
			// without its children.
			stub := &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: desiredName, Labels: map[string]string{kube.LabelProject: desiredName}}}
			stub.Spec.Namespace = proj.Spec.Namespace
			if _, err := h.Kube.CreateKusoProject(ctx, h.Namespace, stub); err != nil {
				h.Logger.Error("import: adopt leftovers", "project", desiredName, "err", err)
				writeErr(w, http.StatusInternalServerError, "could not take over what is left of an earlier project; nothing was changed")
				return
			}
		}
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "critical", Action: "project.import_overwrite", Pipeline: desiredName, Resource: "kusoproject",
			Message: fmt.Sprintf("deleting project %q, keeping its addon data, to replace it with an imported archive", desiredName),
		})
		// ProjectGrant/mute rows are deliberately KEPT: overwrite
		// is an admin-only in-place restore of the SAME project —
		// the team's access and mute state belong to the project
		// identity, not the CR generation. This differs from the
		// user-facing Delete handler, which does clean up grants:
		// there the name becomes free for an UNRELATED project,
		// and stale grants would silently re-attach to it.
		warnings, err := h.replaceProject(ctx, arch, ns)
		if err != nil {
			outcome = "; failed while removing the old project: " + err.Error()
			record()
			h.Logger.Error("import: overwrite", "project", desiredName, "err", err)
			writeErr(w, http.StatusConflict, fmt.Sprintf("overwrite: %v; nothing was imported yet. Run the same import again to finish it (addon data is kept)", err))
			return
		}
		out.Warnings = append(out.Warnings, warnings...)
	}
	defer record()

	// Renaming: rewrite the project name + every dependent resource
	// name that embeds the project prefix. Conservative: only the
	// project's own .metadata.name and the standard "<project>-<x>"
	// pattern on service/env/addon names. Spec-internal references
	// (project field on env/addon specs) are also rewritten.
	renameMap := map[string]string{}
	if desiredName != proj.Name {
		renameMap[proj.Name] = desiredName
		proj.Name = desiredName
	}

	out.Project = desiredName

	// Phase 1: project.
	created, err := h.Kube.CreateKusoProject(ctx, h.Namespace, &proj)
	if err != nil {
		outcome = "; failed to create the project: " + err.Error()
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("create project: %v", err))
		return
	}

	if h.NSResolver != nil {
		h.NSResolver.Invalidate(desiredName)
	}
	owners := kube.ProjectOwnerRefsForChild(desiredName, string(created.UID), ns, h.Namespace)
	var failed []string
	notCreated := func(what string, err error) {
		failed = append(failed, what)
		out.Warnings = append(out.Warnings, fmt.Sprintf("create %s: %v", what, err))
	}

	// Phase 2: services.
	for _, s := range arch.services {
		applyProjectRename(&s.ObjectMeta, &s.Spec.Project, renameMap)
		rewriteServiceSecretRefs(&s.Spec, renameMap)
		if s.Spec.Repo != nil {
			s.Spec.Repo.PrivateSubmodules = kube.SubmodulesOf(s.Spec.Repo.URL, s.Spec.Repo.PrivateSubmodules)
		}
		s.OwnerReferences = owners
		if _, err := h.Kube.CreateKusoService(ctx, ns, &s); err != nil {
			notCreated("service "+s.Name, err)
			continue
		}
		out.Services++
	}

	// Phase 3: envs.
	var importedEnvs []kube.KusoEnvironment
	for _, e := range arch.envs {
		applyProjectRename(&e.ObjectMeta, &e.Spec.Project, renameMap)
		// Service name also embeds project prefix.
		if newSvc, ok := renameMap[e.Spec.Service]; ok {
			e.Spec.Service = newSvc
		}
		rewriteEnvSecretRefs(&e.Spec, renameMap)
		// The archive is the only place an env's files come from a file.
		e.Spec.Files = slices.DeleteFunc(e.Spec.Files, func(f kube.KusoEnvFile) bool {
			return f.Secret != "" && !slices.Contains(e.Spec.EnvFromSecrets, f.Secret)
		})
		if warn := resetImportedAccess(&e); warn != "" {
			out.Warnings = append(out.Warnings, warn)
		}
		// Re-attach the ownerRef to the freshly-imported parent service
		// so kube GC continues to cascade on delete after restore.
		if parent, gerr := h.Kube.GetKusoService(ctx, ns, e.Spec.Service); gerr == nil && parent != nil {
			e.ObjectMeta.OwnerReferences = []metav1.OwnerReference{kube.OwnerRefForService(parent)}
		}
		if _, err := h.Kube.CreateKusoEnvironment(ctx, ns, &e); err != nil {
			notCreated("env "+e.Name, err)
			continue
		}
		out.Environments++
		importedEnvs = append(importedEnvs, e)
	}

	// Phase 4: addons.
	providedConns := map[string]bool{}
	for _, archived := range arch.addons {
		a := archived.KusoAddon
		applyProjectRename(&a.ObjectMeta, &a.Spec.Project, renameMap)
		a.OwnerReferences = owners
		stripPITR(&a)
		external := a.Spec.External != nil && a.Spec.External.SecretName != ""
		if external {
			a.Spec.External.SecretName = rewriteSecretName(a.Spec.External.SecretName, renameMap)
			n, err := h.restoreExternalSource(ctx, ns, desiredName, &a, archived.source)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("external addon %s: %v", a.Name, err))
			}
			out.Secrets += n
		}
		// The port is the source addon's, and may be taken here.
		if a.Spec.PublicTCP != nil {
			a.Spec.PublicTCP = nil
			out.Warnings = append(out.Warnings, fmt.Sprintf("addon %s: its public TCP endpoint was not imported; enable it again if it is still needed", a.Name))
		}
		if _, err := h.Kube.CreateKusoAddon(ctx, ns, &a); err != nil {
			notCreated("addon "+a.Name, err)
			continue
		}
		out.Addons++
		// The CR alone gives an external or instance-shared addon no
		// credentials: addons.Add mirrors / provisions them, and this path
		// bypasses it. Run the same steps, and say so when they fail.
		if !external && a.Spec.UseInstanceAddon == "" {
			providedConns[a.Name+"-conn"] = true
			continue
		}
		short := addons.ShortName(desiredName, a.Name)
		var setupErr error
		switch {
		case h.Addons == nil:
			setupErr = errors.New("addon service not wired")
		case external:
			setupErr = h.Addons.ResyncExternal(ctx, desiredName, short, nil)
		default:
			setupErr = h.Addons.ProvisionInstanceAddon(ctx, desiredName, short, a.Spec.UseInstanceAddon)
		}
		if setupErr != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("addon %s was created without credentials (%v); services using it will not connect until it is fixed", a.Name, setupErr))
			continue
		}
		providedConns[a.Name+"-conn"] = true
	}

	// Phase 5: shared project secret.
	if h.ProjectSecrets != nil {
		for k, v := range arch.shared {
			// Rolled count is irrelevant during import — every env
			// is brand new and hasn't started consuming the shared
			// Secret yet. Force=true bypasses the shadow guard
			// because import is bulk infrastructure setup; if the
			// source bundle defined the same key in both shared and
			// service-scoped, the user's intent is to recreate that
			// exact topology, and the guard would refuse legitimate
			// writes.
			if _, err := h.ProjectSecrets.SetKey(ctx, desiredName, k, v, projectsecrets.SetOptions{Force: true}); err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("project secret %s: %v", k, err))
			} else {
				out.Secrets++
			}
		}
	}

	// Phase 6: per-env Secrets. Apply rename so env-secret names track
	// the renamed env CRs. We write the Secret directly because the
	// kuso secrets.Service expects (project, service, env) tuples and
	// not raw key=value blobs.
	restored := map[string]bool{}
	for envName, data := range arch.envSecrets {
		// Rename map can rewrite env names that embed the project
		// prefix. We apply the same logic the import does on env CRs:
		// if oldProject is a prefix of envName, swap it in.
		for old, new := range renameMap {
			if envName == old || pathHasPrefix(envName, old+"-") {
				envName = new + envName[len(old):]
				break
			}
		}
		secName := envName + "-secrets"
		if err := h.restoreSecret(ctx, ns, desiredName, secName, nil, data); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("env secret %s: %v", secName, err))
			continue
		}
		restored[secName] = true
		out.Secrets += len(data)
	}

	// Phase 7: service-scoped Secrets (<project>-<service>-secrets), keyed
	// in the archive by the source service CR name.
	for name, data := range arch.serviceSecrets {
		svcName := rewriteSecretName(name, renameMap)
		secName := kube.ServiceSecretName(desiredName, strings.TrimPrefix(svcName, desiredName+"-"))
		if err := h.restoreSecret(ctx, ns, desiredName, secName, nil, data); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("service secret %s: %v", secName, err))
			continue
		}
		restored[secName] = true
		out.Secrets += len(data)
	}

	// Anything an imported env mounts that neither the archive nor this
	// cluster provides means pods boot on app defaults. Say which, instead
	// of reporting a clean import. Managed "<project>-…-secrets" names not
	// in the archive had no values at the source, and native addon conns
	// are written by the operator shortly.
	for i := range importedEnvs {
		for _, name := range importedEnvs[i].Spec.EnvFromSecrets {
			if restored[name] || providedConns[name] || name == desiredName+"-shared" || name == "kuso-instance-shared" ||
				(pathHasPrefix(name, desiredName+"-") && pathHasSuffix(name, "-secrets")) {
				continue
			}
			sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
			if err == nil && sec.Labels[kube.LabelProject] != desiredName {
				out.Warnings = append(out.Warnings, fmt.Sprintf("env %s mounts secret %s, which was already on this cluster and isn't from the archive; check that it is meant for this project", importedEnvs[i].Name, name))
			}
			if apierrors.IsNotFound(err) {
				out.Warnings = append(out.Warnings, fmt.Sprintf("env %s mounts secret %s, which the archive does not contain and this cluster does not have", importedEnvs[i].Name, name))
			}
		}
	}

	h.Logger.Info("project imported",
		"project", desiredName,
		"services", out.Services,
		"envs", out.Environments,
		"addons", out.Addons,
		"secretKeys", out.Secrets,
		"warnings", len(out.Warnings),
	)
	if replacing && len(failed) > 0 {
		outcome = "; not created: " + strings.Join(failed, ", ")
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("project %q was replaced, but not all of it came back: %s. Run the same import again (addon data is kept)", desiredName, strings.Join(out.Warnings, "; ")))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// applyProjectRename rewrites .metadata.name and the spec's .project
// field when the source project name appears in either. Idempotent
// no-op when renameMap is empty.
func applyProjectRename(meta *metav1.ObjectMeta, specProject *string, renameMap map[string]string) {
	if len(renameMap) == 0 {
		return
	}
	if specProject != nil {
		if new, ok := renameMap[*specProject]; ok {
			*specProject = new
		}
	}
	// metadata.name is typically "<project>-<short>"; rewrite the
	// project prefix when it matches.
	for old, new := range renameMap {
		if meta.Name == old {
			meta.Name = new
			break
		}
		if pathHasPrefix(meta.Name, old+"-") {
			meta.Name = new + meta.Name[len(old):]
			break
		}
	}
	// kuso.sislelabs.com/project label too — used by the env-group
	// label selector + the shared-secret cleanup sweeper.
	if meta.Labels != nil {
		if v, ok := meta.Labels["kuso.sislelabs.com/project"]; ok {
			if new, ok := renameMap[v]; ok {
				meta.Labels["kuso.sislelabs.com/project"] = new
			}
		}
	}
}

// rewriteSecretName maps a secret name carrying an OLD project prefix to
// the renamed project (MED-5). Secret names are "<project>-<addon>-conn",
// "<project>-shared", "<project>-<service>-secrets", etc. On import with
// ?policy=rename, applyProjectRename rewrites spec.project but NOT these
// refs — so without this the imported project would read the SOURCE
// project's secrets. Returns the input unchanged when no prefix matches.
func rewriteSecretName(name string, renameMap map[string]string) string {
	for old, new := range renameMap {
		if name == old {
			return new
		}
		if pathHasPrefix(name, old+"-") {
			return new + name[len(old):]
		}
	}
	return name
}

// rewriteEnvSecretRefs rewrites every project-prefixed secret reference on
// an env spec (EnvFromSecrets list + each EnvVar's valueFrom.secretKeyRef)
// through renameMap, so an imported+renamed env points at its OWN
// project's secrets, not the source's (MED-5). No-op when renameMap empty.
func rewriteEnvSecretRefs(spec *kube.KusoEnvironmentSpec, renameMap map[string]string) {
	if len(renameMap) == 0 {
		return
	}
	for i, s := range spec.EnvFromSecrets {
		spec.EnvFromSecrets[i] = rewriteSecretName(s, renameMap)
	}
	for i, f := range spec.Files {
		if f.Secret != "" {
			spec.Files[i].Secret = rewriteSecretName(f.Secret, renameMap)
		}
	}
	for i := range spec.EnvVars {
		rewriteValueFromSecret(spec.EnvVars[i].ValueFrom, renameMap)
	}
}

// rewriteServiceSecretRefs is the service-spec counterpart. The service
// spec carries EnvVars (with valueFrom.secretKeyRef) but not an
// EnvFromSecrets list — that lives on the env spec.
func rewriteServiceSecretRefs(spec *kube.KusoServiceSpec, renameMap map[string]string) {
	if len(renameMap) == 0 {
		return
	}
	for i := range spec.EnvVars {
		rewriteValueFromSecret(spec.EnvVars[i].ValueFrom, renameMap)
	}
}

// rewriteValueFromSecret rewrites a free-form valueFrom map's
// secretKeyRef.name in place (ValueFrom is stored as map[string]any).
func rewriteValueFromSecret(vf map[string]any, renameMap map[string]string) {
	if vf == nil {
		return
	}
	skr, ok := vf["secretKeyRef"].(map[string]any)
	if !ok {
		return
	}
	if name, ok := skr["name"].(string); ok {
		skr["name"] = rewriteSecretName(name, renameMap)
	}
}

// pathHasPrefix / pathHasSuffix / pathTrimPrefix / pathTrimSuffix are
// thin wrappers around strings.* — kept local so the import code is
// self-contained and reads top-to-bottom without an import bounce.
func pathHasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }
func pathHasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}
func pathTrimPrefix(s, prefix string) string {
	if pathHasPrefix(s, prefix) {
		return s[len(prefix):]
	}
	return s
}
func pathTrimSuffix(s, suffix string) string {
	if pathHasSuffix(s, suffix) {
		return s[:len(s)-len(suffix)]
	}
	return s
}

// stripServerMeta clears fields the apiserver populates that aren't
// useful (and would actively confuse) when re-applied on a different
// cluster: ResourceVersion, UID, ManagedFields, OwnerReferences,
// CreationTimestamp. Labels + annotations are preserved because
// they're part of the spec contract.
func stripServerMeta(m *metav1.ObjectMeta) {
	m.ResourceVersion = ""
	m.UID = ""
	m.Generation = 0
	m.CreationTimestamp = metav1.Time{}
	m.DeletionTimestamp = nil
	m.DeletionGracePeriodSeconds = nil
	m.ManagedFields = nil
	m.OwnerReferences = nil
	m.Finalizers = nil
	delete(m.Annotations, kube.AnnotationBackupOwner)
	delete(m.Annotations, kube.AnnotationProjectDeleting)
	maps.DeleteFunc(m.Annotations, func(k, _ string) bool {
		return k == kube.AnnotationAddonMountsPending || strings.HasPrefix(k, kube.AnnotationEnvGroupOpPrefix)
	})
}

// importOverwriteWait bounds how long an overwrite import waits for
// the old project and its services, envs and addons to be deleted.
var importOverwriteWait = 3 * time.Minute

// nsFor resolves the execution namespace for a project, falling back
// to the home namespace when no per-project override exists. Mirrors
// what addons.Service.nsFor does — kept here so the export handler
// doesn't need to reach into another package's private methods.
func (h *ExportHandler) nsFor(ctx context.Context, project string) string {
	if h.NSResolver == nil {
		return h.Namespace
	}
	if ns := h.NSResolver.NamespaceFor(ctx, project); ns != "" {
		return ns
	}
	return h.Namespace
}

// resetImportedAccess drops an imported env's maintenance mode and points
// its own password at the Secret name of the (possibly renamed) env. The
// hash is not in the bundle, so the env answers nobody until a password is
// set or protection is removed: an imported copy must not come up public.
func resetImportedAccess(e *kube.KusoEnvironment) string {
	e.Spec.Maintenance = nil
	if !kube.IsIngressAuthSecretName(e.Spec.BasicAuthSecret) {
		return ""
	}
	e.Spec.BasicAuthSecret = kube.IngressAuthSecretName(e.Name)
	return fmt.Sprintf("env %s is password protected and its password is not in the bundle; it stays blocked until you run `kuso environment protect` or `unprotect`", e.Name)
}
