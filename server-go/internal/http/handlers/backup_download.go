package handlers

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/db"
	"kuso/server/internal/httpx"
	"kuso/server/internal/kube"
	"kuso/server/internal/s3compat"
)

// Download streams a fresh, on-demand dump of the addon's data straight
// to the caller — independent of the S3-scheduled-backup config. It works
// precisely when GET .../backups returns 503 "backup not configured",
// which is the whole point: it's the escape hatch that gets your data out
// even when nobody wired up an S3 bucket.
//
// Dispatches on the addon's spec.kind:
//
//   - postgres — in-process `pg_dump` (the kuso-server image bundles
//     postgresql-client; see Dockerfile) → gzip → attachment. Copies the
//     control-plane /api/admin/backup pattern (backup.go:Download) but
//     points at the addon's <release>-conn Secret instead of
//     kuso-postgres-conn.
//   - s3 — list the bucket and stream every object into one gzipped tar.
//
// Any other kind (redis, clickhouse, redpanda) → 400. Their dump tooling
// differs and is out of scope.
//
// Both paths STREAM: nothing is buffered whole in RAM, so a 50 GB dataset
// won't OOM the server. If the source dies mid-stream, the gzip is left
// unterminated and the X-Kuso-Backup-Status trailer says "failed"; the
// CLI checks both and refuses to keep the file.
//
// Admin-gated (secrets:read): it exfiltrates the ENTIRE dataset — every
// row of every table, including secret-bearing app tables (password
// hashes, session tokens, API keys). That's a strict superset of the
// SQL browser (callerCanRunSQL) and project Export (callerCanReadSecrets),
// both admin-only, so it takes the same admin secret-read bar. Restore's
// editor bar is the wrong analogy: Restore *writes* and returns no data;
// Download reads the whole dataset out to the caller.
func (h *BackupsHandler) Download(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")

	// A dump/mirror of a large dataset can run for minutes — override the
	// short backupCtx (15s) used by the metadata-only List/Restore paths.
	// Same ?timeout= handling as the control-plane /api/admin/backup.
	timeout := dumpTimeout(r.URL.Query().Get("timeout"))
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// Admin secret-read — Download returns the entire dataset (including
	// secret-bearing app tables) to the caller, the same blast radius as
	// the SQL browser and project Export, both admin-only. requireProjectAccess
	// first so a non-member gets a plain 403 before we resolve the addon.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: downloading a database dump (which contains secret-bearing rows) requires the admin role")
		return
	}

	// Ownership-checked resolution + the project's execution namespace
	// (where the -conn Secret lives) — see ownedAddon in backups.go.
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if errors.Is(err, addons.ErrNotFound) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("addon %s/%s not found", project, addon))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "resolve addon: "+err.Error())
		return
	}
	releaseName := cr.Name

	stamp := time.Now().UTC().Format("20060102T150405Z")
	switch cr.Spec.Kind {
	case "postgres":
		h.downloadPostgres(ctx, w, project, addon, ns, cr, stamp)
	case "s3", "minio":
		h.downloadS3(ctx, w, project, addon, ns, releaseName, stamp, cr.Spec.External != nil)
	default:
		writeErr(w,

			http.StatusBadRequest, fmt.Sprintf("direct download not supported for %s addons (postgres and s3 only)", cr.Spec.Kind))

	}
}

// downloadPostgres runs pg_dump against the addon's DB and streams the
// gzipped SQL. The image ships clients 16/17/18; pgDumpFor picks the one
// matching the server's major (see pgClientBin for why both directions
// matter).
func (h *BackupsHandler) downloadPostgres(ctx context.Context, w http.ResponseWriter, project, addon, ns string, cr *kube.KusoAddon, stamp string) {
	dsn, err := h.addonDSN(ctx, ns, cr)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "backup unavailable: "+err.Error())
		return
	}
	pgDump, err := pgDumpFor(ctx, dsn)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "backup failed: "+err.Error())
		return
	}

	cmd := exec.CommandContext(ctx, pgDump,
		"--format=plain", "--no-owner", "--no-acl", "--clean", "--if-exists",
		dsn,
	)
	h.streamGzipCommand(ctx, w, cmd, fmt.Sprintf("%s-%s-%s.sql.gz", project, addon, stamp), project, addon)
}

// backupStatusTrailer is the HTTP trailer a download ends with: "ok"
// only once the dump tool exited 0 and the gzip was finalised. Anything
// else — or no trailer and a gzip that doesn't decompress — is a failed
// download. The CLI checks both, since a proxy may strip trailers.
const (
	backupStatusTrailer = "X-Kuso-Backup-Status"
	backupStatusOK      = "ok"
	backupStatusFailed  = "failed"
)

// streamGzipCommand runs cmd and streams its stdout to w as gzip, making
// a failed dump unmistakable to the client:
//
//   - Nothing is sent until the first byte of output arrives. A tool that
//     dies before producing output (the common case: can't connect, bad
//     auth, version skew) gets a real 502 carrying its stderr.
//   - A failure after streaming began leaves the gzip unterminated (no
//     footer), so it can't decompress, and sets the status trailer to
//     "failed". Closing the gzip cleanly here is what used to ship a
//     valid-but-empty .sql.gz that looked like a successful backup.
func (h *BackupsHandler) streamGzipCommand(ctx context.Context, w http.ResponseWriter, cmd *exec.Cmd, filename, project, addon string) {
	streamGzipDump(h.Logger.With("project", project, "addon", addon), w, cmd, filename)
}

// streamGzipDump is streamGzipCommand without the addon framing; the
// control-plane backup (BackupHandler.Download) shares it.
func streamGzipDump(logger *slog.Logger, w http.ResponseWriter, cmd *exec.Cmd, filename string) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "dump pipe: "+err.Error())
		return
	}
	var stderr boundedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		writeErr(w, http.StatusInternalServerError, "dump start: "+err.Error())
		return
	}
	out := bufio.NewReaderSize(stdout, 64<<10)
	if _, perr := out.Peek(1); perr != nil {
		werr := cmd.Wait()
		msg := strings.TrimSpace(stderr.String())
		if werr == nil && msg == "" {
			msg = "dump produced no output"
		} else if msg == "" {
			msg = werr.Error()
		}
		logger.Error("backup: dump failed before output", "err", werr, "stderr", msg)
		writeErr(w, http.StatusBadGateway, "backup failed: "+msg)
		return
	}

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Trailer", backupStatusTrailer)
	gz := gzip.NewWriter(w)
	if _, err := io.Copy(gz, out); err != nil {
		logger.Error("backup: copy", "err", err)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		w.Header().Set(backupStatusTrailer, backupStatusFailed)
		return
	}
	if err := cmd.Wait(); err != nil {
		logger.Error("backup: dump exited non-zero mid-stream", "err", err, "stderr", stderr.String())
		w.Header().Set(backupStatusTrailer, backupStatusFailed)
		return
	}
	if err := gz.Close(); err != nil {
		logger.Error("backup: gzip close", "err", err)
		w.Header().Set(backupStatusTrailer, backupStatusFailed)
		return
	}
	w.Header().Set(backupStatusTrailer, backupStatusOK)
}

// boundedBuffer keeps the first 8 KiB of a command's stderr — enough for
// pg_dump's error line without letting a chatty tool grow server memory.
type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := 8<<10 - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// downloadS3 lists the addon's bucket and streams every object into a
// single gzipped tar. The addon's storage endpoint is in-cluster
// (http://<release>-storage:9000); addonS3Client qualifies it with the
// addon's namespace so kuso-server can reach it.
func (h *BackupsHandler) downloadS3(ctx context.Context, w http.ResponseWriter, project, addon, ns, releaseName, stamp string, external bool) {
	cli, bucket, err := h.addonS3Client(ctx, ns, releaseName, external)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "backup unavailable: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s-%s-%s.tar.gz"`, project, addon, stamp))
	w.Header().Set("Trailer", backupStatusTrailer)

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)

	paginator := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			// Mid-stream: can't change the status code. Leave the gzip
			// unterminated so it can't pass for a complete archive (see
			// streamGzipCommand) and flag the trailer.
			h.Logger.Error("addon backup: s3 list", "project", project, "addon", addon, "err", err)
			w.Header().Set(backupStatusTrailer, backupStatusFailed)
			return
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			if err := h.streamS3Object(ctx, cli, tw, bucket, key, aws.ToInt64(obj.Size), obj.LastModified); err != nil {
				h.Logger.Error("addon backup: s3 object",
					"project", project, "addon", addon, "key", key, "err", err)
				w.Header().Set(backupStatusTrailer, backupStatusFailed)
				return
			}
		}
	}
	if err := tw.Close(); err != nil {
		h.Logger.Error("addon backup: tar close", "project", project, "addon", addon, "err", err)
		w.Header().Set(backupStatusTrailer, backupStatusFailed)
		return
	}
	if err := gz.Close(); err != nil {
		h.Logger.Error("addon backup: gzip close", "project", project, "addon", addon, "err", err)
		w.Header().Set(backupStatusTrailer, backupStatusFailed)
		return
	}
	w.Header().Set(backupStatusTrailer, backupStatusOK)
}

// streamS3Object copies one object body into the tar writer. Body is
// closed before return so a large bucket doesn't leak connections.
func (h *BackupsHandler) streamS3Object(ctx context.Context, cli *s3.Client, tw *tar.Writer, bucket, key string, size int64, mod *time.Time) error {
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	defer out.Body.Close()

	hdr := &tar.Header{
		Name: key,
		Mode: 0o644,
		Size: size,
	}
	if mod != nil {
		hdr.ModTime = *mod
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("tar header %s: %w", key, err)
	}
	if _, err := io.Copy(tw, out.Body); err != nil {
		return fmt.Errorf("copy %s: %w", key, err)
	}
	return nil
}

// addonDSN resolves a libpq DSN string for pg_dump from the addon's
// <release>-conn Secret. Sibling of pgConn (backups.go), which returns a
// *sql.DB; pg_dump wants the DSN as a CLI arg instead.
func (h *BackupsHandler) addonDSN(ctx context.Context, ns string, cr *kube.KusoAddon) (string, error) {
	releaseName := cr.Name
	connSecret := addons.ConnSecretName(releaseName)
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", fmt.Errorf("addon has no -conn secret")
	}
	if err != nil {
		return "", err
	}
	// An external provider is reached over the internet: dump through the
	// DSN it gave us (it may carry nothing else) and never in plaintext
	// unless that DSN explicitly asks for it.
	if isExternalAddon(cr) {
		raw := string(sec.Data["DIRECT_URL"])
		if raw == "" {
			raw = string(sec.Data["DATABASE_URL"])
		}
		if raw == "" {
			return "", fmt.Errorf("external addon -conn secret has neither DIRECT_URL nor DATABASE_URL")
		}
		u, perr := url.Parse(raw)
		if perr != nil {
			// Static message: the parse error would echo the DSN, password included.
			return "", fmt.Errorf("external addon DSN does not parse")
		}
		q := u.Query()
		if q.Get("sslmode") == "" {
			q.Set("sslmode", "require")
		}
		if q.Get("connect_timeout") == "" {
			q.Set("connect_timeout", "5")
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	host := releaseName + "-postgresql"
	port := "5432"
	user := "kuso"
	dbName := "kuso"
	if v := sec.Data["POSTGRES_HOST"]; len(v) > 0 {
		host = string(v)
	}
	// Short in-cluster name → resolvable from kuso-server's namespace.
	host = addons.QualifyInClusterHost(host, ns)
	if v := sec.Data["POSTGRES_PORT"]; len(v) > 0 {
		port = string(v)
	}
	if v := sec.Data["POSTGRES_USER"]; len(v) > 0 {
		user = string(v)
	}
	if v := sec.Data["POSTGRES_DB"]; len(v) > 0 {
		dbName = string(v)
	}
	pass := string(sec.Data["POSTGRES_PASSWORD"])
	if pass == "" {
		return "", fmt.Errorf("addon -conn secret missing POSTGRES_PASSWORD")
	}
	// The conn role of an appRole addon is no superuser, and pg_dump fails as
	// it on a table it owns with FORCE ROW LEVEL SECURITY.
	if cr.Spec.AppRole {
		admin, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, releaseName+"-admin", metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("read the addon's admin secret: %w", err)
		}
		if u, p := string(admin.Data["ADMIN_USER"]), string(admin.Data["ADMIN_PASSWORD"]); u != "" && p != "" {
			user, pass = u, p
		}
	}
	// URL form so pg_dump takes it as a single connection-string arg.
	// sslmode=disable + connect_timeout match pgConn's in-cluster dial.
	// Built with net/url: a password containing @ / ? # : broke the
	// hand-formatted DSN.
	u := url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword(user, pass),
		Host:     net.JoinHostPort(host, port),
		Path:     "/" + dbName,
		RawQuery: "sslmode=" + browserSSLMode(cr) + "&connect_timeout=5",
	}
	return u.String(), nil
}

// maxDumpTimeout bounds ?timeout= on the dump endpoints.
const maxDumpTimeout = 6 * time.Hour

// dumpTimeout parses ?timeout=, defaulting to 5 minutes. A value above
// the cap is clamped rather than ignored: ?timeout=2h used to fall back
// to the 5-minute default and cut every large dump off.
func dumpTimeout(v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 5 * time.Minute
	}
	return min(d, maxDumpTimeout)
}

// addonS3Client builds an S3 client from the addon's own <release>-conn
// Secret (S3_ENDPOINT/BUCKET/ACCESS_KEY_ID/SECRET_ACCESS_KEY). Distinct
// from s3Client (backups.go), which reads the cluster-wide kuso-backup-s3
// Secret — this one targets the addon's storage itself.
func (h *BackupsHandler) addonS3Client(ctx context.Context, ns, releaseName string, external bool) (*s3.Client, string, error) {
	connSecret := addons.ConnSecretName(releaseName)
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, "", fmt.Errorf("addon has no -conn secret")
	}
	if err != nil {
		return nil, "", err
	}
	bucket := string(sec.Data["S3_BUCKET"])
	endpoint := addons.QualifyInClusterHost(string(sec.Data["S3_ENDPOINT"]), ns)
	region := string(sec.Data["S3_REGION"])
	akid := string(sec.Data["S3_ACCESS_KEY_ID"])
	skey := string(sec.Data["S3_SECRET_ACCESS_KEY"])
	if bucket == "" || akid == "" || skey == "" {
		return nil, "", fmt.Errorf("addon -conn secret missing S3 credentials")
	}
	if region == "" {
		region = "us-east-1"
	}
	opts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(akid, skey, "")),
	}
	// An external addon's S3_ENDPOINT is user input: without the
	// SSRF-safe client it sent signed requests to any in-cluster host.
	// Managed addons are in-cluster by definition and keep the default.
	if external {
		opts = append(opts, awsconfig.WithHTTPClient(httpx.SSRFSafeClient(0)))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, "", err
	}
	cli := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true // MinIO + most S3-compatible stores need this
		}
	}, s3compat.Checksums)
	return cli, bucket, nil
}
