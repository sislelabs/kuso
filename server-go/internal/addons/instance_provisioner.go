// Instance-addon provisioner — Model 2 from the v0.7.6 design.
//
// The admin registers a shared database server by storing a
// superuser DSN in the kuso-instance-shared Secret under a key
// like INSTANCE_ADDON_PG_DSN_ADMIN. Projects opt in by creating a
// regular KusoAddon with spec.useInstanceAddon = "pg" — the kuso
// server then:
//
//   1. Reads the admin DSN.
//   2. CREATE DATABASE "<project>_<addon>" (idempotent).
//   3. CREATE USER "<project>_<addon>" with a generated password.
//   4. GRANT ALL on the new DB.
//   5. Writes the per-project DSN into <addon>-conn.
//
// Why Postgres-only for v0.7.6: Redis "isolation" on a shared server
// means key-prefixing in the app, not a separate logical instance —
// no provisioning step actually applies. We can revisit if a Redis
// shop asks.

package addons

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/lib/pq"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// instanceAdminDSN reads INSTANCE_ADDON_<UPPER>_DSN_ADMIN out of
// the kuso-instance-shared Secret. The admin sets it via the
// /settings/instance-secrets page or `kuso instance-secret set`.
func (s *Service) instanceAdminDSN(ctx context.Context, instanceAddonName string) (string, error) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(s.Namespace).Get(ctx, "kuso-instance-shared", metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("%w: instance secrets not configured (set INSTANCE_ADDON_%s_DSN_ADMIN)", ErrInvalid, strings.ToUpper(instanceAddonName))
		}
		return "", fmt.Errorf("read instance secrets: %w", err)
	}
	key := fmt.Sprintf("INSTANCE_ADDON_%s_DSN_ADMIN", strings.ToUpper(instanceAddonName))
	v, ok := sec.Data[key]
	if !ok || len(v) == 0 {
		return "", fmt.Errorf("%w: instance addon %q not registered (admin must set %s)", ErrInvalid, instanceAddonName, key)
	}
	return string(v), nil
}

// instanceHasPooler reports whether the instance Postgres at the given
// per-project DSN's host runs a kuso-managed PgBouncer — true iff the
// instance addon's "<host>-conn" Secret carries a non-empty POOLER_HOST
// (the managed cluster PG with pooler.enabled populates it; external
// instance addons have no such Secret, so we route direct for them).
// The instance addon lives in the home namespace, never the project's.
func (s *Service) instanceHasPooler(ctx context.Context, perProjectDSN string) bool {
	u, err := url.Parse(perProjectDSN)
	if err != nil || u.Hostname() == "" {
		return false
	}
	// The managed instance's admin DSN carries the qualified host
	// ("kuso-instance-pg.kuso.svc"); its Secret is keyed by the Service name.
	// Only names in the home namespace qualify, so an external host's first
	// label can't pick up some unrelated addon's conn Secret.
	name, rest, dotted := strings.Cut(u.Hostname(), ".")
	if dotted && rest != s.Namespace && rest != s.Namespace+".svc" && rest != s.Namespace+".svc.cluster.local" {
		return false
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(s.Namespace).Get(ctx, name+"-conn", metav1.GetOptions{})
	if err != nil {
		return false
	}
	return len(sec.Data["POOLER_HOST"]) > 0
}

// provisionInstanceAddonDB creates the per-project database + user
// on the shared server pointed to by adminDSN, then returns the
// per-project DSN that should be stored in <addon>-conn. dbName /
// userName are the shared form "<project>_<addon>" — both bounded
// by 63 chars (Postgres limit). createdDB reports whether this call
// created the database; a rollback may only drop it when true, because
// a pre-existing one is a kept DB with data. keepPassword, when set, is
// re-asserted on the role instead of minting a new one.
//
// connLimit > 0 pins the role's CONNECTION LIMIT; 0 leaves an admin-tuned
// limit alone and only fills in the derived default where none is set.
func (s *Service) provisionInstanceAddonDB(ctx context.Context, adminDSN, project, addonShort, keepPassword string, connLimit int) (perProjectDSN, password string, createdDB bool, err error) {
	dbName := pgIdentifier(project, addonShort)
	userName := dbName

	pw := keepPassword
	if pw == "" {
		if pw, err = randPassword(); err != nil {
			return "", "", false, fmt.Errorf("gen password: %w", err)
		}
	}

	db, err := sql.Open("postgres", withConnectTimeout(adminDSN))
	if err != nil {
		return "", "", false, fmt.Errorf("open admin: %w", err)
	}
	defer db.Close()

	// CREATE DATABASE doesn't run inside a tx; check pg_database, then
	// create only if missing. datname/rolname are string columns so we
	// can parameterize the lookup; the CREATE statements still need
	// quoted identifiers because Postgres doesn't allow params there.
	// Surfacing the query error (vs the previous _ = ... discard) is
	// what makes the race-on-concurrent-provision safe: a real network
	// or permissions error now stops us before we attempt CREATE
	// against a database whose existence we couldn't verify.
	var exists int
	var dbOwner sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT 1, shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = $1`, dbName).Scan(&exists, &dbOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", false, fmt.Errorf("check pg_database: %w", err)
	}
	var userExists int
	var roleOwner sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT 1, shobj_description(oid, 'pg_authid') FROM pg_roles WHERE rolname = $1`, userName).Scan(&userExists, &roleOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", false, fmt.Errorf("check pg_roles: %w", err)
	}
	// The identifier isn't injective across projects ("acme"/"api-db" and
	// "acme-api"/"db" both give acme_api_db), so an existing DB or role is
	// only ours to adopt if its ownership marker says so. Everything below
	// rotates the role password and re-owns schema public — doing that to
	// another project's DB hands it their data and locks them out.
	if exists == 1 || userExists == 1 {
		if err := s.checkInstanceDBOwner(ctx, dbName, project, addonShort, dbOwner.String, roleOwner.String); err != nil {
			return "", "", false, err
		}
	}
	owner := instanceDBOwnerTag(project, addonShort)
	if exists != 1 {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE %s`, pq.QuoteIdentifier(dbName))); err != nil {
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Code == "42501" {
				return "", "", false, fmt.Errorf("%w: the shared server's admin user may not create databases; on a server just provisioned with HA, try again in a minute, else an instance admin has to grant it CREATEDB and CREATEROLE", ErrInvalid)
			}
			return "", "", false, fmt.Errorf("create db %s: %w", dbName, err)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`COMMENT ON DATABASE %s IS %s`, pq.QuoteIdentifier(dbName), pq.QuoteLiteral(owner))); err != nil {
		return "", "", false, fmt.Errorf("mark db owner: %w", err)
	}

	// User: create-or-rotate. We always issue ALTER ROLE … PASSWORD
	// so a fresh provision and a re-provision both end with a known
	// password we can return to the caller.
	if userExists != 1 {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN PASSWORD %s`, pq.QuoteIdentifier(userName), pq.QuoteLiteral(pw))); err != nil {
			return "", "", false, fmt.Errorf("create role: %w", err)
		}
	} else {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`ALTER ROLE %s WITH LOGIN PASSWORD %s`, pq.QuoteIdentifier(userName), pq.QuoteLiteral(pw))); err != nil {
			return "", "", false, fmt.Errorf("rotate role password: %w", err)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`COMMENT ON ROLE %s IS %s`, pq.QuoteIdentifier(userName), pq.QuoteLiteral(owner))); err != nil {
		return "", "", false, fmt.Errorf("mark role owner: %w", err)
	}
	if err := applyInstanceRoleConnLimit(ctx, db, userName, connLimit); err != nil {
		return "", "", false, err
	}
	if _, warns := applyInstanceRoleSettings(ctx, db, userName, userExists != 1); len(warns) > 0 {
		slog.Default().Warn("instance-addon: tenant resource limits not fully applied", "role", userName, "detail", strings.Join(warns, "; "))
	}

	// Cross-project isolation on the SHARED instance-pg server (M8).
	// Postgres grants CONNECT on every database to the built-in PUBLIC
	// role by default, so without this REVOKE any per-project role could
	// connect to (and, given a login, read) OTHER projects' databases on
	// the same server. Lock the new DB down to its owning role: strip
	// PUBLIC's CONNECT, then grant this project's role back in. GRANT ALL
	// PRIVILEGES ON DATABASE only covers database-level privileges
	// (CONNECT/CREATE/TEMP) — it does NOT confer access to other DBs, and
	// the role is created without SUPERUSER/CREATEDB/CREATEROLE, so it
	// cannot escalate across databases.
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`REVOKE CONNECT ON DATABASE %s FROM PUBLIC`, pq.QuoteIdentifier(dbName))); err != nil {
		return "", "", false, fmt.Errorf("revoke public connect: %w", err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`GRANT ALL PRIVILEGES ON DATABASE %s TO %s`, pq.QuoteIdentifier(dbName), pq.QuoteIdentifier(userName))); err != nil {
		return "", "", false, fmt.Errorf("grant: %w", err)
	}

	// PG15+ locks down the `public` schema: GRANT ALL ON DATABASE does NOT
	// confer CREATE/USAGE on `public`, so a non-owner role gets
	// "permission denied for schema public" the first time the app runs a
	// migration (Prisma/Drizzle/etc. create their migration table there).
	// The grant is schema-scoped, so it MUST run connected to the new DB,
	// not the admin DB. Make the per-project role own `public` (simplest
	// durable fix — the role then has full DDL there) and grant explicitly.
	// Connect as admin to the NEW database (swap the path on adminDSN).
	{
		au, perr := url.Parse(adminDSN)
		if perr != nil {
			return "", "", false, fmt.Errorf("%w: malformed admin DSN", ErrInvalid)
		}
		au.Path = "/" + dbName
		dbConn, derr := sql.Open("postgres", withConnectTimeout(au.String()))
		if derr != nil {
			return "", "", false, fmt.Errorf("open new db for schema grant: %w", derr)
		}
		defer dbConn.Close()
		for _, stmt := range []string{
			fmt.Sprintf(`GRANT ALL ON SCHEMA public TO %s`, pq.QuoteIdentifier(userName)),
			fmt.Sprintf(`ALTER SCHEMA public OWNER TO %s`, pq.QuoteIdentifier(userName)),
		} {
			if _, err := dbConn.ExecContext(ctx, stmt); err != nil {
				return "", "", false, fmt.Errorf("grant schema public: %w", err)
			}
		}
	}

	// Build per-project DSN by swapping the database + auth on the
	// admin DSN. Keeps host / port / sslmode etc. intact.
	u, err := url.Parse(adminDSN)
	if err != nil {
		// STATIC message only — url.Parse's error embeds the input it
		// choked on, and adminDSN is the superuser DSN (password and
		// all). Wrapping it here (or logging it) would leak that
		// credential into an editor-reachable 400 body. Return a bare,
		// DSN-free error instead.
		return "", "", false, fmt.Errorf("%w: malformed admin DSN", ErrInvalid)
	}
	u.User = url.UserPassword(userName, pw)
	u.Path = "/" + dbName
	return u.String(), pw, exists != 1, nil
}

// instanceDBOwnerPrefix marks a DB / role comment as a kuso ownership
// stamp. The comment lives on the Postgres object itself, so it survives
// the addon CR and conn Secret being deleted — which is exactly the
// "delete keeps the DB, re-add reattaches" case that needs it.
const instanceDBOwnerPrefix = "kuso-addon:"

func instanceDBOwnerTag(project, addonShort string) string {
	return instanceDBOwnerPrefix + project + "/" + addonShort
}

// addonLabel records the name an addon was added with (CreateAddonRequest.Name).
const addonLabel = "kuso.sislelabs.com/addon"

// instanceAddonName returns the name an instance addon's database identifier
// and ownership stamp were derived from. Add derives them from the request
// name as given, which may be pre-qualified ("tickero-db" -> tickero_tickero_db)
// while every later path saw only the CR name, whose ShortName ("db") derives
// a different database. The add-time name is on the addon label.
func instanceAddonName(a *kube.KusoAddon, project string) string {
	if n := a.Labels[addonLabel]; n != "" && CRName(project, n) == a.Name {
		return n
	}
	return ShortName(project, a.Name)
}

// resolveInstanceAddonName is instanceAddonName cross-checked against the
// database the addon's conn Secret actually points at. When the Secret
// names a database neither derivation produces, it refuses rather than
// resync or drop a database the app isn't using.
func (s *Service) resolveInstanceAddonName(ctx context.Context, ns string, a *kube.KusoAddon, project string) (string, error) {
	name := instanceAddonName(a, project)
	inUse := string(s.connSecretData(ctx, ns, connSecretName(a.Name))["POSTGRES_DB"])
	if inUse == "" || inUse == pgIdentifier(project, name) {
		return name, nil
	}
	if short := ShortName(project, a.Name); inUse == pgIdentifier(project, short) {
		return short, nil
	}
	return "", fmt.Errorf("%w: conn secret of addon %s points at database %q, which kuso did not provision for it; refusing to touch the instance database", ErrConflict, a.Name, inUse)
}

func usesInstance(u *unstructured.Unstructured) bool {
	spec, _ := u.Object["spec"].(map[string]any)
	v, _ := spec["useInstanceAddon"].(string)
	return v != ""
}

// checkInstanceDBOwner decides whether an existing DB / role named ident
// may be adopted by (project, addonShort). A kuso stamp on either object
// is authoritative. Objects provisioned before stamps existed carry none;
// for those, refuse only if another live instance addon CR (any project)
// maps to the same identifier, so a legacy DB's own re-add still works.
func (s *Service) checkInstanceDBOwner(ctx context.Context, ident, project, addonShort string, stamps ...string) error {
	want := instanceDBOwnerTag(project, addonShort)
	stamped := false
	for _, c := range stamps {
		if !strings.HasPrefix(c, instanceDBOwnerPrefix) {
			continue
		}
		if c != want {
			return fmt.Errorf("%w: instance database %s already belongs to %s", ErrConflict, ident, strings.TrimPrefix(c, instanceDBOwnerPrefix))
		}
		stamped = true
	}
	if stamped {
		return nil
	}
	all, err := s.Kube.ListKusoAddonsFiltered(ctx, "", usesInstance)
	if err != nil {
		return fmt.Errorf("list addons for instance db ownership: %w", err)
	}
	for i := range all {
		a := &all[i]
		if a.Spec.UseInstanceAddon == "" {
			continue
		}
		p := a.Spec.Project
		if p == "" {
			p = a.Labels[kube.LabelProject]
		}
		if p == project && a.Name == CRName(project, addonShort) {
			continue
		}
		short := instanceAddonName(a, p)
		if pgIdentifier(p, short) == ident {
			return fmt.Errorf("%w: instance database %s already belongs to %s/%s", ErrConflict, ident, p, short)
		}
	}
	return nil
}

// poolerDSN rewrites a direct per-project DSN to route through the cluster-DB
// PgBouncer: host gets the "-pooler" suffix (matching the chart's pooler
// Service name), port → 6432, sslmode → disable (the pooler serves plaintext
// on :6432; in-cluster traffic is CNI-authenticated). User / password / dbname
// are preserved verbatim. This is what a cluster-DB project's DATABASE_URL
// points at by default so app connections are pooled.
func poolerDSN(directDSN string) (string, error) {
	u, err := url.Parse(directDSN)
	if err != nil {
		return "", fmt.Errorf("parse direct DSN: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("direct DSN has no host")
	}
	u.Host = poolerHostFor(host) + ":6432"
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// poolerHostFor suffixes the Service name, not the whole host:
// "kuso-instance-pg.kuso.svc" → "kuso-instance-pg-pooler.kuso.svc".
func poolerHostFor(host string) string {
	if name, rest, ok := strings.Cut(host, "."); ok {
		return name + "-pooler." + rest
	}
	return host + "-pooler"
}

// writeInstanceAddonConnSecret writes (or updates) the addon's
// <name>-conn secret with DATABASE_URL + the broken-out fields.
// Same shape as the kusoaddon postgres chart's conn secret so
// services envFrom: it transparently.
//
// poolerExists: true when the backing instance addon runs a kuso-managed
// PgBouncer (the managed cluster PG with pooler.enabled). When true,
// DATABASE_URL is routed through the pooler (<host>-pooler:6432, sslmode=
// disable) and POOLER_* keys are populated; POSTGRES_HOST stays direct as a
// fallback. When false (e.g. an external instance addon with no kuso pooler),
// DATABASE_URL stays direct and POOLER_* are empty.
// instanceAddonConnData builds the byte map for the <name>-conn secret from a
// direct per-project DSN. Pure (no kube I/O) so the key contract is unit
// testable. When poolerExists, DATABASE_URL is rewritten through the PgBouncer
// pooler (-pooler:6432) and the POOLER_* keys are populated; DIRECT_URL always
// stays the un-pooled input DSN — see the DIRECT_URL note below.
//
// hostNS is the instance server's namespace: a bare Service host (e.g.
// "kuso-instance-pg") is qualified with it so pods in a project's own
// execution namespace can resolve it. The pooler host is derived from the
// bare name first, since "-pooler" is a suffix on the Service name.
func instanceAddonConnData(dsn, password string, poolerExists bool, hostNS string) (map[string][]byte, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse per-project DSN: %w", err)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	user := u.User.Username()
	dbName := strings.TrimPrefix(u.Path, "/")

	// Route DATABASE_URL through the pooler by default when one exists.
	// The pooler DSN is derived from the bare host before qualification.
	poolerHost, poolerPort, poolerURL := "", "", ""
	if poolerExists {
		pURL, perr := poolerDSN(dsn)
		if perr != nil {
			return nil, fmt.Errorf("derive pooler DSN: %w", perr)
		}
		poolerURL = QualifyInClusterHost(pURL, hostNS)
		poolerHost = QualifyInClusterHost(poolerHostFor(host), hostNS)
		poolerPort = "6432"
	}
	dsn = QualifyInClusterHost(dsn, hostNS)
	host = QualifyInClusterHost(host, hostNS)
	databaseURL := dsn
	if poolerExists {
		databaseURL = poolerURL
	}
	// DIRECT_URL is always the un-pooled, session-safe DSN (the raw per-project
	// `dsn` input — host:5432 direct, never the -pooler:6432 rewrite). Apps that
	// run Prisma migrations MUST point Prisma's `directUrl` at this: PgBouncer
	// runs in transaction-pooling mode, where session-scoped pg_advisory_lock
	// (Prisma's migration lock 72707369) leaks onto a backend across the txn
	// boundary, so `migrate deploy` over DATABASE_URL (the pooler) hangs 10s and
	// CrashLoopBackOffs. DIRECT_URL keeps migrations on a sticky session.
	return map[string][]byte{
		"DATABASE_URL":      []byte(databaseURL),
		"DIRECT_URL":        []byte(dsn),
		"POSTGRES_HOST":     []byte(host),
		"POSTGRES_PORT":     []byte(port),
		"POSTGRES_USER":     []byte(user),
		"POSTGRES_PASSWORD": []byte(password),
		"POSTGRES_DB":       []byte(dbName),
		"POOLER_HOST":       []byte(poolerHost),
		"POOLER_PORT":       []byte(poolerPort),
		"POOLER_URL":        []byte(poolerURL),
	}, nil
}

func (s *Service) writeInstanceAddonConnSecret(ctx context.Context, ns, addonFQN, dsn, password string, poolerExists bool) error {
	data, err := instanceAddonConnData(dsn, password, poolerExists, s.Namespace)
	if err != nil {
		return err
	}
	ctx = kube.WithServerValues(ctx)
	connName := connSecretName(addonFQN)
	dst := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      connName,
			Namespace: ns,
			Labels: map[string]string{
				"kuso.sislelabs.com/addon-conn": "true",
				instanceSharedLabel:             "true",
			},
		},
		Data: data,
	}
	if existing, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connName, metav1.GetOptions{}); err == nil {
		existing.Data = data
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		for k, v := range dst.Labels {
			existing.Labels[k] = v
		}
		if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update conn secret: %w", err)
		}
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight conn secret: %w", err)
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, dst, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create conn secret: %w", err)
	}
	return nil
}

// pgIdentifier builds a Postgres-safe DB / role name. Bounded to 63
// chars (Postgres NAMEDATALEN-1).
//
// On truncation we hash-disambiguate. Two addons in a long-named
// project that share a 63-char prefix would otherwise collapse to
// the same DB+role and the second addon's <addon>-conn would point
// at the first addon's data. Suffix is the first 8 hex chars of
// sha256(project_addon) so collision risk drops to ~1 in 2^32 even
// after truncation.
func pgIdentifier(project, addon string) string {
	id := strings.ReplaceAll(project+"_"+addon, "-", "_")
	if len(id) <= 63 {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	hashSuffix := hex.EncodeToString(sum[:])[:8]
	// 63 = prefix + "_" + 8-char hash. Reserve 9 chars for the suffix.
	return id[:63-9] + "_" + hashSuffix
}

// dropInstanceAddonDB drops the per-project database + role on the
// shared server. DESTRUCTIVE — only called for ephemeral env/preview-clone
// addons (see shouldDropInstanceDB) or an Add rollback, never for a real
// project addon (those retain data on delete, like native-addon PVCs).
// Terminates open connections first so DROP DATABASE doesn't fail with
// "database is being accessed by other users". Best-effort per
// statement; returns the first hard error.
func (s *Service) dropInstanceAddonDB(ctx context.Context, adminDSN, project, addonShort string) error {
	dbName := pgIdentifier(project, addonShort)
	userName := dbName

	db, err := sql.Open("postgres", withConnectTimeout(adminDSN))
	if err != nil {
		return fmt.Errorf("open admin: %w", err)
	}
	defer db.Close()

	// The identifier isn't injective across projects, so the DB under this
	// name may be another addon's. Drop only what the ownership stamp (or,
	// for pre-stamp DBs, the absence of a competing live addon) says is ours.
	var dbOwner, roleOwner sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = $1`, dbName).Scan(&dbOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check pg_database: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT shobj_description(oid, 'pg_authid') FROM pg_roles WHERE rolname = $1`, userName).Scan(&roleOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check pg_roles: %w", err)
	}
	if err := s.checkInstanceDBOwner(ctx, dbName, project, addonShort, dbOwner.String, roleOwner.String); err != nil {
		return fmt.Errorf("refusing to drop: %w", err)
	}

	// Boot any open connections so DROP DATABASE can proceed.
	_, _ = db.ExecContext(ctx,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
		dbName)
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, pq.QuoteIdentifier(dbName))); err != nil {
		return fmt.Errorf("drop db %s: %w", dbName, err)
	}
	// Role drop is best-effort — it can fail if the role still owns
	// objects in OTHER databases (shouldn't for a per-PR clone role, but
	// don't let it block the DB drop's success).
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, pq.QuoteIdentifier(userName))); err != nil {
		// Not fatal: the DB (the space-consuming part) is already gone.
		return nil
	}
	return nil
}

// instanceDBExists reports whether the shared server already has a database
// named ident.
func instanceDBExists(ctx context.Context, adminDSN, ident string) (bool, error) {
	db, err := sql.Open("postgres", withConnectTimeout(adminDSN))
	if err != nil {
		return false, fmt.Errorf("open admin: %w", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, ident).Scan(&n); err != nil {
		return false, fmt.Errorf("check pg_database: %w", err)
	}
	return n > 0, nil
}

// randPassword returns 24 random hex chars (96 bits of entropy).
func randPassword() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// instanceSharedLabel marks the conn Secret of an instance-shared addon.
const instanceSharedLabel = "kuso.sislelabs.com/instance-shared"

type instanceConn struct {
	ns, fqn, project, name, instance string
	connLimit                        int
}

// provisionInstanceConn provisions an instance addon's database and role and
// writes its conn Secret, one caller at a time across replicas: two that both
// found no Secret would each mint a password, and the role could keep one
// while the Secret keeps the other. An existing Secret's password is
// re-asserted, so an Add that loses the create race, or a re-add over a
// retained Secret, never rotates the role under running pods. changed reports
// whether an existing or new Secret's content moved.
func (s *Service) provisionInstanceConn(ctx context.Context, c instanceConn) (createdDB, changed bool, err error) {
	adminDSN, err := s.instanceAdminDSN(ctx, c.instance)
	if err != nil {
		return false, false, err
	}
	ctx, cancel := detachedChange(ctx, dbChangeBudget)
	defer cancel()
	ch, err := s.beginCredentialChange(ctx, c.ns, c.fqn, credentialKindInstance, nil, dbChangeBudget, func() (map[string][]byte, error) {
		return nil, nil
	})
	if err != nil {
		return false, false, err
	}
	defer func() {
		// A queued or interrupted one is tried again until it works; one that
		// can't is the caller's to report.
		if err != nil && ch.resumed && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalid) {
			ch.release(ctx)
			return
		}
		ch.finish(ctx)
	}()
	var before map[string][]byte
	sec, err := s.Kube.Clientset.CoreV1().Secrets(c.ns).Get(ctx, connSecretName(c.fqn), metav1.GetOptions{})
	switch {
	case err == nil:
		before = sec.Data
	case !apierrors.IsNotFound(err):
		return false, false, fmt.Errorf("read conn secret: %w", err)
	}
	dsn, pw, createdDB, err := s.provisionInstanceAddonDB(ctx, adminDSN, c.project, c.name, string(before["POSTGRES_PASSWORD"]), c.connLimit)
	if err != nil {
		return false, false, err
	}
	// Keep an existing tenant's pooled/direct mode: flipping it rewrites
	// DATABASE_URL and restarts every consumer. Only a missing Secret
	// picks the mode afresh.
	pooled := s.instanceHasPooler(ctx, dsn)
	if before != nil {
		pooled = len(before["POOLER_HOST"]) > 0
	}
	if err := s.writeInstanceAddonConnSecret(ctx, c.ns, c.fqn, dsn, pw, pooled); err != nil {
		return createdDB, false, fmt.Errorf("write conn secret: %w", err)
	}
	return createdDB, !connDataEqual(before, s.connSecretData(ctx, c.ns, connSecretName(c.fqn))), nil
}

// ResyncInstanceAddon re-runs the provisioner for an instance-shared
// addon. Useful if the per-project DSN secret was deleted. The role keeps
// the password from the existing conn Secret: rotating it here broke every
// running pod's next connect, since envFrom only resolves at container
// start. When the Secret's content does change, consuming envs restart.
func (s *Service) ResyncInstanceAddon(ctx context.Context, project, name string) error {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	addon, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return fmt.Errorf("get addon: %w", err)
	}
	// Self-guard ownership: a pre-qualified name can resolve to a sibling
	// project's CR when project names overlap. Guarded inside the Service
	// method so the guarantee doesn't depend on the handler precheck.
	if !addonOwnedByProject(addon, project) {
		return fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	if addon.Spec.UseInstanceAddon == "" {
		return fmt.Errorf("%w: addon %s/%s does not use an instance addon", ErrInvalid, project, name)
	}
	short, err := s.resolveInstanceAddonName(ctx, ns, addon, project)
	if err != nil {
		return err
	}
	_, changed, err := s.provisionInstanceConn(ctx, instanceConn{
		ns: ns, fqn: fqn, project: project, name: short,
		instance: addon.Spec.UseInstanceAddon, connLimit: instanceConnLimitOverride(addon),
	})
	if err != nil {
		return fmt.Errorf("provision: %w", err)
	}
	if changed {
		s.restartConnConsumers(ctx, ns, connSecretName(fqn))
	}
	return nil
}
