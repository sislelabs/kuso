package backup

import (
	_ "embed"
	"strings"
)

// Registry maps an addon kind to its Producer.
type Registry struct {
	byKind map[string]Producer
}

// NewDefaultRegistry registers every kind kuso can back up today.
func NewDefaultRegistry() *Registry {
	r := &Registry{byKind: map[string]Producer{}}
	for _, p := range []Producer{
		postgresProducer{},
		redisProducer{"redis"},
		redisProducer{"valkey"},
		mongoProducer{},
		mysqlProducer{},
		s3Producer{},
	} {
		r.byKind[p.Kind()] = p
	}
	for _, p := range engineProducers {
		r.byKind[p.kind] = p
	}
	return r
}

// For returns the producer for an addon kind.
func (r *Registry) For(kind string) (Producer, bool) {
	p, ok := r.byKind[kind]
	return p, ok
}

// s3FetchShell defines s3_fetch, a bounded retry around the artifact
// download. A fresh restore pod in a project namespace has no network for
// ~5-20s until kube-router syncs the NetworkPolicy for its IP, and the
// restore Job runs with BackoffLimit 0, so a single refused connection
// used to be the whole restore.
const s3FetchShell = `
s3_fetch() { # src dst
  _i=0
  until aws s3 cp --endpoint-url "${S3_ENDPOINT}" "$1" "$2"; do
    _i=$((_i+1))
    if [ "${_i}" -ge 30 ]; then echo "==> could not download $1 after 60s" >&2; exit 1; fi
    echo "==> download failed, retrying (${_i})"; sleep 2
  done
  # Encrypted artifacts (openssl "Salted__" header) are decrypted in place,
  # so the manifest's plaintext sha256 check below and the restore itself
  # see the same gzip a pre-encryption dump was. Legacy dumps pass as-is,
  # except for an addon that encrypts: anyone who can write the bucket
  # could otherwise swap in a plaintext dump plus a matching manifest.
  if [ "$(head -c 8 "$2" | tr -d '\0')" = "Salted__" ]; then
    if [ -z "${BACKUP_ENCRYPTION_KEY:-}" ]; then
      echo "==> $1 is encrypted but no backup encryption key is mounted (Secret <addon>-backup-key)" >&2; exit 1
    fi
    echo "==> decrypting"
    openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY -in "$2" -out "$2.plain"
    mv "$2.plain" "$2"
  elif [ -n "${BACKUP_ENCRYPTION_KEY:-}" ]; then
    unverified "$1 is NOT encrypted, but this addon encrypts its backups (a dump from before encryption, or one replaced in the bucket)"
  fi
  # psql and mysql apply a truncated dump up to where it stops.
  if ! gunzip -t "$2"; then
    echo "==> $1 is damaged or truncated; aborting before touching the database" >&2; exit 1
  fi
}
` + verifyManifestShell

// verifyManifestShell defines verify_manifest, which checks the downloaded
// artifact against the sha256 in the manifest stored beside it. A missing
// manifest (or one without a sha256) refuses the restore: a truncated
// object would otherwise only be caught if the restore tool happened to
// choke on it. Backups taken before manifests existed have none, so the
// caller can set ALLOW_UNVERIFIED=1 (API allowUnverified, CLI
// --allow-unverified) to restore one anyway.
const verifyManifestShell = `
unverified() { # reason
  if [ "${ALLOW_UNVERIFIED:-}" = "1" ]; then
    echo "==> $1: integrity NOT verified, proceeding (allowUnverified set)"
    return 0
  fi
  echo "==> $1: refusing to restore an unverified backup. If it predates manifests and you trust it, retry with allowUnverified (kuso CLI: --allow-unverified)." >&2
  exit 1
}
# verify_mac checks the manifest's HMAC of the plaintext sha256 under the
# addon's backup key. The bare sha256 sits next to the artifact, so whoever
# can write the bucket can rewrite both; the mac they cannot forge. Manifests
# written before the mac existed have none and keep the sha256-only check.
verify_mac() { # sha256
  MAC_WANT=$(grep -o '"mac":"[^"]*"' /tmp/manifest.json | head -1 | cut -d'"' -f4 || true)
  if [ -z "${MAC_WANT}" ] || [ -z "${BACKUP_ENCRYPTION_KEY:-}" ]; then
    return 0
  fi
  MAC_GOT=$(printf 'kuso-backup-mac:%s' "$1" | openssl dgst -sha256 -hmac "${BACKUP_ENCRYPTION_KEY}" | awk '{print $NF}')
  if [ "${MAC_WANT}" != "${MAC_GOT}" ]; then
    echo "==> manifest signature MISMATCH: it was not written with this addon's backup key; aborting before touching the database" >&2
    exit 1
  fi
  echo "==> manifest signature OK"
  MAC_OK=1
}
verify_manifest() { # artifact
  echo "==> checking for manifest s3://${BUCKET}/${KEY}.manifest.json"
  if aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${KEY}.manifest.json" /tmp/manifest.json 2>/dev/null; then
    WANT=$(grep -o '"sha256":"[^"]*"' /tmp/manifest.json | head -1 | cut -d'"' -f4 || true)
    GOT=$(sha256sum "$1" | awk '{print $1}')
    if [ -z "${WANT}" ]; then
      unverified "manifest has no sha256"
    elif [ "${WANT}" != "${GOT}" ]; then
      echo "==> checksum MISMATCH: manifest=${WANT} actual=${GOT} — aborting before touching the database" >&2
      exit 1
    else
      echo "==> checksum OK (${GOT})"
      verify_mac "${GOT}"
    fi
  else
    unverified "no manifest for this backup"
  fi
}
`

// --- postgres ---------------------------------------------------------

type postgresProducer struct{}

func (postgresProducer) Kind() string        { return "postgres" }
func (postgresProducer) PayloadKind() string { return "pg_dump" }
func (postgresProducer) ArtifactExt() string { return "sql.gz" }
func (postgresProducer) RestoreScript() string {
	return `
set -eo pipefail
` + s3FetchShell + `echo "==> downloading s3://${BUCKET}/${KEY}"
s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.sql.gz
verify_manifest /tmp/dump.sql.gz
echo "==> piping into psql"
# ON_ERROR_STOP=1 aborts psql at the first SQL error instead of pressing on
# and printing a success exit code over a partial apply; one_transaction
# wraps the whole dump in one BEGIN/COMMIT so it is all-or-nothing (a mid-dump
# failure rolls back rather than leaving the DB half-restored). Together they
# turn the previous silent-partial behaviour into a loud, atomic failure.
#
# NOTE: this restores CORRECTLY onto an EMPTY target, or onto a populated
# target when the dump was taken with --clean --if-exists (which DROPs objects
# before recreating them — that flag lives in the backup CronJob, not here).
# Restoring a non-clean dump onto a NON-empty DB will now FAIL LOUDLY on the
# first "already exists" error and roll the whole transaction back, rather than
# silently no-op'ing or duplicating rows. That is the intended, safe behaviour:
# no partial writes, and the operator learns the target must be empty (or the
# dump must be --clean).
# The backup image ships a pg_dump newer than the oldest server an addon
# may run (postgresql18-client, so pg_dump can dump newer managed
# providers). A newer pg_dump writes session GUCs into the preamble that
# an older server rejects — e.g. postgres 18 emits transaction_timeout,
# which postgres 16 fails on with "unrecognized configuration parameter".
# Under ON_ERROR_STOP=1 that aborts the entire restore three lines in,
# so a perfectly good dump is unrestorable onto a supported server.
#
# These preamble lines are session settings, not data: dropping one costs
# nothing (the dump still sets the ones the server knows), while keeping
# it costs the whole restore. Strip only the known-forward-compatible
# GUCs, by exact match, from the preamble. Anything else still reaches psql
# and still aborts loudly under ON_ERROR_STOP.
# The download proved egress works, not that the DB's ingress policy has
# admitted this pod yet. Wait for the server before psql, bounded to 60s.
#
# External addons carry a provider DSN rather than POSTGRES_* (the scheduled
# backup dumps them via DATABASE_URL too), so the handler passes it as
# RESTORE_DIRECT_URL / RESTORE_DATABASE_URL with EXTERNAL_RESTORE=1.
RESTORE_DSN="${RESTORE_DIRECT_URL:-${RESTORE_DATABASE_URL:-}}"
if [ -n "${EXTERNAL_RESTORE:-}" ] && [ -z "${RESTORE_DSN}" ]; then
  echo "==> external addon conn secret has neither DIRECT_URL nor DATABASE_URL" >&2; exit 1
fi
pg_target_ready() {
  if [ -n "${RESTORE_DSN}" ]; then pg_isready -d "${RESTORE_DSN}" -q
  else pg_isready -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -q; fi
}
` + StripPreambleGUCsShell + pgOwnershipFilterShell + stripRoleGrantsShell + pgReplaceShell + stripExtsShell + OneTransactionShell + `
# By PGDATABASE: an argument with a "=" in it is read as connection settings.
pg_apply() {
  if [ -n "${RESTORE_DSN}" ]; then psql -v ON_ERROR_STOP=1 "${RESTORE_DSN}"
  else PGDATABASE="${POSTGRES_DB}" PGPASSWORD="${POSTGRES_PASSWORD}" psql -v ON_ERROR_STOP=1 -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}"; fi
}
_i=0
until pg_target_ready; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> postgres ${POSTGRES_HOST:-(external)} unreachable after 60s" >&2; exit 1; fi
  echo "==> waiting for postgres ${POSTGRES_HOST:-(external)} (${_i})"; sleep 2
done
# A per-database dump onto a server without that database, such as a
# rebuilt or a new addon.
if [ -n "${RESTORE_ADMIN_DB:-}" ]; then
  if ! printf '%s\n' "SELECT format('CREATE DATABASE %I', :'db') WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = :'db') \gexec" \
      | PGPASSWORD="${POSTGRES_PASSWORD}" PGOPTIONS="-c search_path=pg_catalog" psql -X -q -v ON_ERROR_STOP=1 -v db="${POSTGRES_DB}" -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -d "${RESTORE_ADMIN_DB}"; then
    echo "==> database ${POSTGRES_DB} does not exist here and could not be created; create it first, then run the restore again" >&2
    exit 1
  fi
fi
# Extensions the conn role does not own stay as they are: an app role can
# neither drop nor create pgvector or PostGIS, and the dump does both.
pg_query() {
  if [ -n "${RESTORE_DSN}" ]; then psql -X -qAt "${RESTORE_DSN}" -c "$1"
  else PGDATABASE="${POSTGRES_DB}" PGPASSWORD="${POSTGRES_PASSWORD}" PGOPTIONS="-c search_path=pg_catalog" psql -X -qAt -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -c "$1"; fi
}
` + adminExtsShell + `
EXTS=" $(pg_query ` + shellQuote(keptExtsSQL) + ` | tr '\n' ' ')"
if [ "${EXTS}" != " " ]; then echo "==> keeping the extensions this database already has:${EXTS}"; fi
# kuso's own login roles are made on first use, so a rebuilt server may lack
# them; making one also grants it what the dump would have.
NO_ROLES=$(pg_query ` + shellQuote(missingKusoRolesSQL) + `)
# lock_timeout is stripped too: the dump resets it to 0, which would undo
# the PGOPTIONS lock_timeout the restore handler sets so a restore queued
# behind an app's lock fails and rolls back instead of waiting for hours.
# kuso's own statements run before the dump sets its search_path.
restore_sql() {
  echo 'SET LOCAL search_path = pg_catalog;'
  pg_replace_sql || return 1
  if [ "${EXTS}" != " " ]; then echo ` + shellQuote(keptExtRowsSQL) + `; fi
  echo 'SET LOCAL search_path TO DEFAULT;'
  gunzip -c /tmp/dump.sql.gz \
    | strip_preamble_gucs \
    | pg_ownership_filter | strip_role_grants | strip_exts
}
if ! one_transaction restore_sql | pg_apply 2>/tmp/psql.err; then
  cat /tmp/psql.err >&2
  if grep -qE "other objects depend on it|already exists" /tmp/psql.err; then
    echo "==> the database has objects newer than this backup, so nothing was restored. Retry with replace (CLI --replace) to drop everything in the database first, in the same transaction, or restore into an empty addon with --into." >&2
  elif grep -q "permission denied to create extension" /tmp/psql.err; then
    echo "==> only a superuser may create that extension, so nothing was restored. Create it in ${POSTGRES_DB:-this database} as one (how: docs/BACKUP_RESTORE.md, 'Extensions and objects of another role'), then run the restore again." >&2
  elif grep -q 'must be able to SET ROLE' /tmp/psql.err; then
    echo "==> the backup holds objects of a role ${POSTGRES_USER:-the restoring role} may not act as, so nothing was restored. Restore it into an empty addon with --into. For later backups, give those objects to ${POSTGRES_USER:-it} (how: docs/BACKUP_RESTORE.md, 'Extensions and objects of another role')." >&2
  elif grep -q "must be owner of" /tmp/psql.err; then
    echo "==> ${POSTGRES_USER:-the restoring role} does not own that object, so nothing was restored. Give it to ${POSTGRES_USER:-it} (how: docs/BACKUP_RESTORE.md, 'Extensions and objects of another role') and run the restore again, or restore into an empty addon with --into." >&2
  fi
  exit 1
fi
cat /tmp/psql.err >&2
echo "==> done"
`
}

// adminExtsShell creates the dump's extensions that only a superuser may, as
// POSTGRES_ADMIN_USER, when the conn role is none: a dump of an older addon,
// whose role was one, otherwise can't be restored into a new one. An
// extension's script runs as the superuser and may resolve names in public,
// so this is for a dump signed with the backup key going into a database
// where the app has put no function or operator there.
const adminExtsShell = `
if [ "${MAC_OK:-}" = 1 ] && [ -n "${POSTGRES_ADMIN_USER:-}" ] && [ "$(pg_query "` + adminExtsOKSQL + `")" = t ]; then
  gunzip -c /tmp/dump.sql.gz | awk -v out=/tmp/dump.exts '
    BEGIN { printf "" > out }` + pgCopyAwk + `
    /^-- Name: .*; Type: / { ext = /; Type: EXTENSION;/ }
    ext && /^CREATE EXTENSION IF NOT EXISTS [^ ]+ WITH SCHEMA public;$/ {
      gsub(/"/, "", $6); if ($6 ~ /^[A-Za-z0-9_-]+$/) print $6 > out }' > /dev/null
  while read -r _ext; do
    _sql=$(pg_query "SELECT format('CREATE EXTENSION %I SCHEMA public', v.name) FROM pg_available_extensions a JOIN pg_available_extension_versions v ON v.name = a.name AND v.version = a.default_version
      WHERE a.name = '${_ext}' AND a.installed_version IS NULL AND v.superuser AND NOT v.trusted" </dev/null)
    if [ -z "${_sql}" ]; then continue; fi
    echo "==> ${_sql} (as ${POSTGRES_ADMIN_USER})"
    PGDATABASE="${POSTGRES_DB}" PGPASSWORD="${POSTGRES_ADMIN_PASSWORD}" PGOPTIONS="-c search_path=pg_catalog" psql -X -q -v ON_ERROR_STOP=1 \
      -h "${POSTGRES_HOST}" -U "${POSTGRES_ADMIN_USER}" -c "${_sql}" </dev/null
  done < /tmp/dump.exts
fi
`

// adminExtsOKSQL: the role is no superuser, and public holds no function or
// operator that isn't an extension's.
const adminExtsOKSQL = `SELECT NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = current_user AND rolsuper)
    AND NOT EXISTS (SELECT 1 FROM (SELECT 'pg_proc'::regclass AS cls, oid FROM pg_proc WHERE pronamespace = 'public'::regnamespace
      UNION ALL SELECT 'pg_operator'::regclass, oid FROM pg_operator WHERE oprnamespace = 'public'::regnamespace) o
      WHERE NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = o.cls AND d.objid = o.oid AND d.deptype = 'e'))`

// OneTransactionShell defines one_transaction, which prints the SQL a command
// writes between BEGIN and COMMIT. psql --single-transaction commits at the
// end of its input whatever ended it, so a filter killed halfway stored half
// a dump. Needs pipefail.
const OneTransactionShell = `
one_transaction() { # command
  echo 'BEGIN;' && "$@" && echo 'COMMIT;'
}
`

// pgCopyAwk opens every awk filter of a plain dump: it passes COPY data
// through untouched. Data starts only at a COPY under a "Data for Name"
// header (any COPY in a dump without comments), so a function body with a
// line reading "COPY x FROM stdin;" does not leave the rest of the dump
// taken for data. A dump that ends inside a table fails: psql would take the
// COMMIT after it for a row.
const pgCopyAwk = `
    END { if (copy) { print "==> the dump ends in the middle of a table" > "/dev/stderr"; exit 1 } }
    copy { if ($0 == "\\.") copy = 0; print; next }
    /^-- (Data for )?Name: / { named = 1; data = ($0 ~ /; Type: TABLE DATA;/) }
    (data || !named) && /^COPY .* FROM stdin;$/ { data = 0; body = copy = 1; print; next }`

// StripPreambleGUCsShell defines strip_preamble_gucs, a filter that drops the
// session settings a newer pg_dump writes ahead of the first object and an
// older server may not know (lock_timeout it knows, but the dump's 0 would
// undo the caller's). Past the first object every line is data or a
// definition, and a row may well read "SET lock_timeout = 0;". The large
// objects' own BEGIN and COMMIT go too: that COMMIT ended the restore's single
// transaction halfway, so a later error left the database half restored.
const StripPreambleGUCsShell = `
strip_preamble_gucs() {
  awk '` + pgCopyAwk + `
    /^-- (Data for )?Name: .*; Type: / { body = 1; blobs = ($0 ~ /; Type: BLOBS;/) }
    blobs && /^(BEGIN|COMMIT);$/ { next }
    body { print; next }
    /^-- (Data for )?Name: / { body = 1 }
    /^SET (transaction_timeout|idle_session_timeout|lock_timeout) = [^ ]*;$/ { next }
    { print }'
}
`

// pgOwnershipFilterShell defines pg_ownership_filter. Dumps keep their
// OWNER TO and GRANT/REVOKE lines, and a restore applies them as the
// destination's conn user, which may not SET ROLE to the source's owner
// (every instance tenant has its own role). For a restore into a different
// addon (RESTORE_STRIP_OWNERSHIP=1) those lines are dropped, as
// pg_dump --no-owner --no-acl would have: the objects end up owned by the
// destination user. COPY data and lines outside ACL entries pass untouched,
// so a row or function body that happens to read "GRANT ..." survives.
const pgOwnershipFilterShell = `
pg_ownership_filter() {
  # A drill runs on the live server: no roles or role settings from the dump.
  if [ "${RESTORE_NO_GLOBALS:-}" = "1" ]; then
    awk '` + pgCopyAwk + `
      /^DO \$kuso_globals\$ .*; -- kuso-globals$/ { next }
      { print }'
    return
  fi
  if [ "${RESTORE_STRIP_OWNERSHIP:-}" != "1" ]; then cat; return; fi
  echo "==> restoring into another addon: dropping the source's ownership and grants" >&2
  awk '` + pgCopyAwk + `
    /^DO \$kuso_globals\$ .*; -- kuso-globals$/ { next }
    /^-- (Data for )?Name: .*; Type: / { t = $0; sub(/.*; Type: /, "", t); sub(/;.*/, "", t); print; next }
    /^ALTER [A-Z ]+ .* OWNER TO [^ ]+;$/ { next }
    (t == "ACL" || t == "DEFAULT ACL") && /^(GRANT|REVOKE|ALTER DEFAULT PRIVILEGES) / { next }
    { print }'
}
`

const missingKusoRolesSQL = `SELECT string_agg(r, '|') FROM unnest(ARRAY['kuso_browser', 'kuso_reader', 'kuso_pitr']) AS r WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r)`

// stripRoleGrantsShell defines strip_role_grants, which drops a dump's
// grants to the roles in NO_ROLES ("a|b"): one GRANT to a role the server
// lacks fails the whole restore.
const stripRoleGrantsShell = `
strip_role_grants() {
  if [ -z "${NO_ROLES}" ]; then cat; return; fi
  awk -v grantee=" (TO|FROM) (${NO_ROLES})( WITH GRANT OPTION)?;$" '` + pgCopyAwk + `
    /^-- (Data for )?Name: .*; Type: / { acl = /; Type: (DEFAULT )?ACL;/ }
    acl && /^(GRANT|REVOKE|ALTER DEFAULT PRIVILEGES) / && $0 ~ grantee { next }
    { print }'
}
`

// pgReplaceShell defines pg_replace_sql: with RESTORE_REPLACE=1 it prints SQL
// that empties the database ahead of the dump, inside the restore's one
// transaction. A --clean dump only drops what it contains, so anything a
// later migration built on top of it makes the restore fail or stays behind.
// Extensions and what they own stay: the conn role usually can't re-create
// them. An object the conn role doesn't own fails the whole restore.
const pgReplaceShell = `
pg_replace_sql() {
  if [ "${RESTORE_REPLACE:-}" != "1" ]; then return 0; fi
  echo "==> replacing: everything in the database is dropped first, in the restore's transaction" >&2
  cat <<'KUSOSQL'
SET client_min_messages = warning;
DO $kuso$
DECLARE r record;
BEGIN
  FOR r IN SELECT n.oid, n.nspname FROM pg_namespace n
    WHERE n.nspname NOT IN ('public', 'information_schema') AND n.nspname !~ '^pg_'
      AND NOT EXISTS (SELECT 1 FROM pg_extension e WHERE e.extnamespace = n.oid)
      AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_namespace'::regclass AND d.objid = n.oid AND d.deptype = 'e')
  LOOP
    EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', r.nspname);
  END LOOP;
END
$kuso$;
` + pgDropObjectsSQL + pgDropOtherObjectsSQL + `KUSOSQL
}
`

// pgDropOtherObjectsSQL drops what can outlive every relation, routine and
// type: publications, collations, text search objects, foreign servers, large
// objects and the like. Those of another role (a provider's own) stay. Oids
// below 16384 are Postgres's.
const pgDropOtherObjectsSQL = `DO $kuso$
DECLARE r record; o record;
BEGIN
  FOR r IN SELECT * FROM (
              SELECT tableoid AS cat, oid, pubowner AS owner FROM pg_publication
    UNION ALL SELECT tableoid, oid, evtowner FROM pg_event_trigger
    UNION ALL SELECT tableoid, oid, srvowner FROM pg_foreign_server
    UNION ALL SELECT tableoid, oid, fdwowner FROM pg_foreign_data_wrapper
    UNION ALL SELECT tableoid, oid, cfgowner FROM pg_ts_config
    UNION ALL SELECT tableoid, oid, dictowner FROM pg_ts_dict
    UNION ALL SELECT tableoid, oid, 10 FROM pg_ts_template
    UNION ALL SELECT tableoid, oid, 10 FROM pg_ts_parser
    UNION ALL SELECT tableoid, oid, opcowner FROM pg_opclass
    UNION ALL SELECT tableoid, oid, opfowner FROM pg_opfamily
    UNION ALL SELECT tableoid, oid, oprowner FROM pg_operator
    UNION ALL SELECT tableoid, oid, 10 FROM pg_am
    UNION ALL SELECT tableoid, oid, 10 FROM pg_cast
    UNION ALL SELECT tableoid, oid, conowner FROM pg_conversion
    UNION ALL SELECT tableoid, oid, collowner FROM pg_collation
    UNION ALL SELECT tableoid, oid, lanowner FROM pg_language) x
    WHERE x.oid >= 16384 AND pg_has_role(current_user, x.owner, 'MEMBER')
      AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = x.cat AND d.objid = x.oid AND d.deptype = 'e')
  LOOP
    SELECT * INTO o FROM pg_identify_object(r.cat, r.oid, 0);
    IF o.identity IS NOT NULL THEN
      EXECUTE format('DROP %s IF EXISTS %s CASCADE', replace(o.type, '-', ' '), o.identity);
    END IF;
  END LOOP;
  PERFORM lo_unlink(oid) FROM pg_largeobject_metadata WHERE pg_has_role(current_user, lomowner, 'MEMBER');
END
$kuso$;
`

// pgDropObjectsSQL drops every relation, routine and type that no extension
// owns, in every schema but Postgres's own.
const pgDropObjectsSQL = `DO $kuso$
DECLARE r record;
BEGIN
  FOR r IN SELECT c.oid, n.nspname, c.relname,
      CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'S' THEN 'SEQUENCE' WHEN 'f' THEN 'FOREIGN TABLE' ELSE 'TABLE' END AS what
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_' AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
      AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
  LOOP
    IF EXISTS (SELECT 1 FROM pg_class WHERE oid = r.oid) THEN
      EXECUTE format('DROP %s %I.%I CASCADE', r.what, r.nspname, r.relname);
    END IF;
  END LOOP;
  FOR r IN SELECT p.oid, n.nspname, p.proname, pg_get_function_identity_arguments(p.oid) AS args
    FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
    WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
      AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype IN ('e', 'i'))
  LOOP
    IF EXISTS (SELECT 1 FROM pg_proc WHERE oid = r.oid) THEN
      EXECUTE format('DROP ROUTINE %I.%I(%s) CASCADE', r.nspname, r.proname, r.args);
    END IF;
  END LOOP;
  FOR r IN SELECT t.oid, n.nspname, t.typname, t.typtype
    FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace LEFT JOIN pg_class c ON c.oid = t.typrelid
    WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
      AND (t.typtype IN ('e', 'd', 'r') OR (t.typtype = 'c' AND c.relkind = 'c'))
      AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
  LOOP
    IF EXISTS (SELECT 1 FROM pg_type WHERE oid = r.oid) THEN
      EXECUTE format('DROP %s %I.%I CASCADE', CASE r.typtype WHEN 'd' THEN 'DOMAIN' ELSE 'TYPE' END, r.nspname, r.typname);
    END IF;
  END LOOP;
END
$kuso$;
`

const pgUserSchemas = "n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'"

// ControlPlaneApplyShell defines what a restore of kuso's own database adds
// to psql. A dump drops only what it contains, so a table a later release
// added, with a foreign key to one the dump does contain, makes it fail:
// pg_wipe_public prints SQL that empties the public schema first. Other
// schemas are not kuso's. Extensions the connected role may not drop stay
// (kept_exts sets EXTS), and cp_dump_filter leaves the dump's statements for
// them and for the public schema itself out.
var ControlPlaneApplyShell = StripPreambleGUCsShell + stripExtsShell + OneTransactionShell + `
pg_wipe_public() {
  cat <<'KUSOSQL'
SET client_min_messages = warning;
SET statement_timeout = 0;
SET search_path = pg_catalog;
` + strings.ReplaceAll(pgDropObjectsSQL, pgUserSchemas, "n.nspname = 'public'") + `RESET client_min_messages;
RESET search_path;
KUSOSQL
}
kept_exts() { # dsn
  psql -X -qAt "$1" -c ` + shellQuote(keptExtsSQL) + ` | tr '\n' ' '
}
cp_dump_filter() {
  strip_preamble_gucs | strip_exts | awk '` + pgCopyAwk + `
    /^(DROP SCHEMA IF EXISTS|CREATE SCHEMA) "?public"?;$/ { next }
    { print }'
}
`

// --- redis / valkey ----------------------------------------------------

type redisProducer struct{ kind string }

func (p redisProducer) Kind() string      { return p.kind }
func (redisProducer) PayloadKind() string { return "redis_rdb" }
func (redisProducer) ArtifactExt() string { return "rdb.gz" }

// RestoreScript only fetches and verifies the RDB into RedisWorkDir. The
// dataset is loaded by RedisLoadScript in the destination's own image.
func (redisProducer) RestoreScript() string {
	return `
set -eo pipefail
` + s3FetchShell + `echo "==> downloading s3://${BUCKET}/${KEY}"
s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.rdb.gz
verify_manifest /tmp/dump.rdb.gz
gunzip -c /tmp/dump.rdb.gz > ` + RedisWorkDir + `/dump.rdb
chmod 0644 ` + RedisWorkDir + `/dump.rdb
echo "==> fetched"
`
}

// RedisWorkDir is the volume the fetch and load containers share.
const RedisWorkDir = "/work"

// RedisLoadScript runs in the destination addon's own image, so the RDB is
// read by the engine and version it will live in. A private server loads the
// RDB and rewrites it as plain commands; only then is the destination
// emptied and the commands replayed into it. Dropping an RDB into the
// destination's volume would do nothing: it runs with an append-only file,
// which is all it reads at start. Not atomic: a replay that dies halfway
// leaves part of the keys, and running the restore again fixes it.
const RedisLoadScript = `
set -eu
SERVER=$(command -v valkey-server || command -v redis-server)
CLI=$(command -v valkey-cli || command -v redis-cli)
export REDISCLI_AUTH="${REDIS_PASSWORD}"
cd ` + RedisWorkDir + `
here() { env -u REDISCLI_AUTH "${CLI}" -p 6399 "$@"; }
there() { "${CLI}" -h "${HOST}" -p 6379 --no-auth-warning "$@"; }
info() { "$1" INFO "$2" | tr -d '\r' | sed -n "s/^$3://p"; }
keys() { "$1" INFO keyspace | tr -d '\r' | sed -n 's/^db[0-9]*:keys=\([0-9]*\).*/\1/p' | awk '{ n += $1 } END { print n + 0 }'; }

# Without the file the private server starts empty and the destination would
# be emptied to match it.
if [ ! -s dump.rdb ]; then echo "==> the backup file is missing; the database was NOT touched" >&2; exit 1; fi
rm -rf appendonlydir appendonly.aof
private_server() {
  "${SERVER}" --port 6399 --bind 127.0.0.1 --dir ` + RedisWorkDir + ` --dbfilename dump.rdb --save "" --appendonly no --aof-use-rdb-preamble no --daemonize no > server.log 2>&1 &
  PID=$!
  until [ "$(here ping 2>/dev/null)" = "PONG" ]; do
    if ! kill -0 ${PID} 2>/dev/null; then return 1; fi
    sleep 1
  done
}
echo "==> loading the backup into a private server"
if ! private_server; then echo "==> this backup can't be loaded by $("${SERVER}" --version); the database was NOT touched" >&2; tail -5 server.log >&2; exit 1; fi
WANT=$(keys here)
# Vector sets have no command form: the rewrite below fails on one. Set them
# aside; they go over key by key after the replay.
: > vsets
if [ -n "$(here COMMAND INFO vadd | head -n 1)" ]; then
  for db in $(here INFO keyspace | tr -d '\r' | sed -n 's/^db\([0-9]*\):.*/\1/p'); do
    cur=0
    while :; do
      here -n "${db}" SCAN "${cur}" TYPE vectorset COUNT 10000 > scan
      cur=$(head -n 1 scan)
      sed -e 1d -e '/^$/d' -e "s/^/${db} /" scan >> vsets
      if [ "${cur}" = "0" ]; then break; fi
    done
  done
  while read -r db key; do here -n "${db}" UNLINK "${key}" >/dev/null; done < vsets
fi
here CONFIG SET appendonly yes >/dev/null
while [ "$(info here persistence aof_rewrite_in_progress)" != "0" ] || [ "$(info here persistence aof_rewrite_scheduled)" != "0" ]; do
  if [ "$(info here persistence aof_last_bgrewrite_status)" = "err" ]; then break; fi
  sleep 1
done
if [ "$(info here persistence aof_last_bgrewrite_status)" != "ok" ]; then echo "==> could not convert the backup; the database was NOT touched" >&2; tail -5 server.log >&2; exit 1; fi
AOF=$(ls appendonlydir/*.base.aof 2>/dev/null || ls appendonly.aof)

HOST="${REDIS_HOST}"
i=0
until [ "$(there ping 2>/dev/null)" = "PONG" ]; do
  i=$((i+1))
  if [ ${i} -ge 30 ]; then echo "==> ${HOST}:6379 unreachable after 60s; the database was NOT touched" >&2; exit 1; fi
  sleep 2
done
if [ -n "${REDIS_SENTINEL_HOST:-}" ]; then
  HOST=$("${CLI}" -h "${REDIS_SENTINEL_HOST}" -p 26379 --no-auth-warning SENTINEL get-master-addr-by-name "${REDIS_MASTER_NAME}" | head -n 1)
fi
if [ -z "${HOST}" ] || [ "$(there ROLE | head -n 1)" != "master" ]; then echo "==> ${HOST:-sentinel} is not the primary; the database was NOT touched" >&2; exit 1; fi

echo "==> replacing the data on ${HOST} with ${WANT} keys"
there FLUSHALL >/dev/null
there FUNCTION FLUSH >/dev/null 2>&1 || true
if [ -s "${AOF}" ]; then
  if ! there --pipe --pipe-timeout 600 < "${AOF}" > pipe.log 2>&1; then
    tail -20 pipe.log >&2
    echo "==> the restore stopped partway, so the database holds only part of the backup; run the restore again" >&2
    exit 1
  fi
  tail -1 pipe.log
fi
if [ -s vsets ]; then
  here SHUTDOWN NOSAVE >/dev/null 2>&1 || true
  wait ${PID} 2>/dev/null || true
  if ! private_server; then echo "==> the restore stopped partway, so the database holds only part of the backup; run the restore again" >&2; tail -5 server.log >&2; exit 1; fi
  while read -r db key; do
    if [ "$(here -n "${db}" MIGRATE "${HOST}" 6379 "${key}" "${db}" 60000 COPY REPLACE AUTH "${REDIS_PASSWORD}" </dev/null)" != "OK" ]; then
      echo "==> could not copy the vector set ${key}; the database holds only part of the backup; run the restore again" >&2; exit 1
    fi
  done < vsets
fi
echo "==> restored: ${WANT} keys in the backup, $(keys there) in the database (keys expire, and apps may be writing)"
# The replay only appended to the destination's append-only file. Compact it
# and make sure it is on disk before calling this done.
if [ "$(info there persistence aof_enabled)" = "1" ]; then
  there BGREWRITEAOF >/dev/null
  sleep 1
  while [ "$(info there persistence aof_rewrite_in_progress)" != "0" ] || [ "$(info there persistence aof_rewrite_scheduled)" != "0" ]; do sleep 1; done
  if [ "$(info there persistence aof_last_bgrewrite_status)" != "ok" ] || [ "$(info there persistence aof_last_write_status)" != "ok" ]; then
    echo "==> the data is restored in memory but the server can't write its append-only file; check its volume before restarting it" >&2
    exit 1
  fi
fi
here SHUTDOWN NOSAVE >/dev/null 2>&1 || true
echo "==> done"
`

// --- mongodb ----------------------------------------------------------

//go:embed scripts/mongo-users.py
var mongoUsersPy string

type mongoProducer struct{}

func (mongoProducer) Kind() string        { return "mongodb" }
func (mongoProducer) PayloadKind() string { return "mongodump" }
func (mongoProducer) ArtifactExt() string { return "archive.gz" }
func (mongoProducer) RestoreScript() string {
	return `
set -eo pipefail
` + s3FetchShell + `echo "==> downloading s3://${BUCKET}/${KEY}"
s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.archive.gz
verify_manifest /tmp/dump.archive.gz
# The download proved egress works, not that the DB's ingress policy has
# admitted this pod yet. Wait for the server before restoring, bounded to 60s.
# The image has mongodb-tools but no mongosh, so probe the first host in the URI.
MONGO_HOSTPORT=$(echo "${MONGO_URL}" | sed -E 's#^[^/]*//([^@]*@)?([^/?]+).*#\2#' | cut -d, -f1)
MONGO_H=${MONGO_HOSTPORT%%:*}
MONGO_P=${MONGO_HOSTPORT#*:}; [ "${MONGO_P}" = "${MONGO_H}" ] && MONGO_P=27017
_i=0
until nc -z -w2 "${MONGO_H}" "${MONGO_P}" 2>/dev/null; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> mongodb ${MONGO_H}:${MONGO_P} unreachable after 60s" >&2; exit 1; fi
  echo "==> waiting for mongodb ${MONGO_H}:${MONGO_P} (${_i})"; sleep 2
done
# A database in the URI makes mongorestore skip every collection of any other
# one and still exit 0, so connect without one.
MONGO_DB=$(echo "${MONGO_URL}" | sed -nE 's#^[^/]*//[^/]+/([^?]+).*#\1#p')
MONGO_SERVER=$(echo "${MONGO_URL}" | sed -E 's#^([^/]*//[^/]+)/[^?]*#\1/#')
if [ -n "${MONGO_DB}" ]; then
  case "${MONGO_SERVER}" in
    *[?\&]authSource=*) ;;
    *\?*) MONGO_SERVER="${MONGO_SERVER}&authSource=${MONGO_DB}" ;;
    *) MONGO_SERVER="${MONGO_SERVER}?authSource=${MONGO_DB}" ;;
  esac
fi
# The archive holds every database of its server (older ones hold one). The
# source's own database goes into the destination's, under whatever name; the
# others keep theirs.
if ! mongorestore --uri "${MONGO_SERVER}" --archive=/tmp/dump.archive.gz --gzip --dryRun -vv > /tmp/contents.log 2>&1; then
  tail -5 /tmp/contents.log >&2
  echo "==> this dump can't be read; the database was NOT touched" >&2; exit 1
fi
DBS=$(sed -n 's/.*archive prelude \([^.]*\)\..*/\1/p' /tmp/contents.log | sort -u | grep -vxE 'admin|config|local' || true)
SRC_DB=""; USERS_KEY=""
if [ -f /tmp/manifest.json ]; then
  SRC_DB=$(grep -o '"database":"[^"]*"' /tmp/manifest.json | head -1 | cut -d'"' -f4 || true)
  USERS_KEY=$(grep -o '"users":"[^"]*"' /tmp/manifest.json | head -1 | cut -d'"' -f4 || true)
fi
if [ -z "${SRC_DB}" ]; then
  if [ "$(printf '%s\n' "${DBS}" | grep -c .)" = 1 ]; then SRC_DB="${DBS}"; else SRC_DB="${MONGO_DB}"; fi
fi
set -- --archive=/tmp/dump.archive.gz --gzip --drop --uri "${MONGO_SERVER}" --nsExclude 'admin.system.*' --nsExclude 'config.*'
if [ -n "${MONGO_DB}" ] && [ -n "${SRC_DB}" ] && [ "${SRC_DB}" != "${MONGO_DB}" ]; then
  if printf '%s\n' "${DBS}" | grep -qxF "${MONGO_DB}"; then
    echo "==> the dump's database ${SRC_DB} would go into ${MONGO_DB}, but the dump holds a ${MONGO_DB} of its own; restore into an addon whose database has another name. Nothing was touched" >&2; exit 1
  fi
  set -- "$@" --nsFrom "${SRC_DB}."'$coll$' --nsTo "${MONGO_DB}."'$coll$'
fi
if [ -n "${USERS_KEY}" ] && [ "${RESTORE_STRIP_OWNERSHIP:-}" = 1 ]; then
  echo "==> restoring into another addon: the source's users and roles stay behind"
  USERS_KEY=""
fi
if [ -n "${USERS_KEY}" ]; then
  ( KEY="${KEY%.archive.gz}.users.archive.gz"
    s3_fetch "s3://${BUCKET}/${KEY}" /tmp/users.archive.gz
    verify_manifest /tmp/users.archive.gz )
fi
UNPACK_USERS=` + shellQuote(mongoUsersPy) + `
echo "==> restoring via mongorestore: $(printf '%s ' ${DBS})"
mongorestore "$@"
# Merged without --drop: users and roles made since the dump stay, and kuso's
# own user is in neither. MongoDB 7 and older refuse both without the dump's
# auth version; mongorestore reads that and restores no version.
if [ -n "${USERS_KEY}" ]; then
  mongorestore --uri "${MONGO_SERVER}" --archive=/tmp/dump.archive.gz --gzip --nsInclude 'admin.system.roles' --nsInclude 'admin.system.version'
  gunzip -c /tmp/users.archive.gz | python3 -c "${UNPACK_USERS}" /tmp/users
  mongorestore --uri "${MONGO_SERVER}" --dir=/tmp/users
fi
echo "==> done"
`
}

// --- mysql ------------------------------------------------------------

//go:embed scripts/mysql-generated.awk
var mysqlGeneratedAwk string

type mysqlProducer struct{}

func (mysqlProducer) Kind() string        { return "mysql" }
func (mysqlProducer) PayloadKind() string { return "mysqldump" }
func (mysqlProducer) ArtifactExt() string { return "sql.gz" }
func (mysqlProducer) RestoreScript() string {
	return `
set -eo pipefail
` + s3FetchShell + `echo "==> downloading s3://${BUCKET}/${KEY}"
s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.sql.gz
verify_manifest /tmp/dump.sql.gz
# Same bounded wait as postgres/mongo: the download proved egress, not that
# the DB's ingress policy has admitted this pod yet.
_i=0
until nc -z -w2 "${MYSQL_HOST}" "${MYSQL_PORT:-3306}" 2>/dev/null; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> mysql ${MYSQL_HOST}:${MYSQL_PORT:-3306} unreachable after 60s" >&2; exit 1; fi
  echo "==> waiting for mysql ${MYSQL_HOST} (${_i})"; sleep 2
done
echo "==> piping into mysql"
# The mysql CLI stops at the first SQL error by default when reading a script
# from stdin (it only presses on with --force, which we deliberately DON'T
# pass), so a broken/incompatible dump fails the pipe loudly rather than
# leaving a silent partial. Unlike postgres, mysql has no --single-transaction
# equivalent for a RESTORE that covers DDL (CREATE/DROP TABLE auto-commit in
# InnoDB), so a mid-dump failure can leave the schema partially applied — it
# cannot be made atomic here. For a clean idempotent restore the dump must
# have been taken with DROP-TABLE statements (mysqldump's default --add-drop-
# table) OR the target must be empty. Correctness focus for the atomic path is
# postgres above; mysql is fail-loud but not all-or-nothing.
# --skip-ssl-verify-server-cert: still TLS-encrypted, but the server's
# identity is NOT verified. MySQL self-signs its cert and kuso issues no CA
# to check it against; the connection stays in-cluster to the addon's
# Service. A per-addon CA would let this verify.
cat > /tmp/generated.awk <<'KUSOAWK'
` + mysqlGeneratedAwk + `KUSOAWK
# The app user can create neither a view, routine, trigger or event whose
# DEFINER is root, nor (with binary logging on) a trigger at all, so the
# dump stopped there and everything after it stayed unrestored. Restore as
# the admin, which also lifts max_allowed_packet to its 1G maximum for rows
# the 64M default refuses. Only a dump signed with the addon's backup key is
# replayed as root: anyone who can write the bucket could forge another.
# Restoring into another addon, the definers become its app user; without
# the admin, whoever restores.
RESTORE_USER="${MYSQL_USER}"; RESTORE_PASSWORD="${MYSQL_PASSWORD}"; DEFINER_TO=""
admin() { MYSQL_PWD="${MYSQL_ADMIN_PASSWORD}" mysql --skip-ssl-verify-server-cert -N -B -h "${MYSQL_HOST}" -u "${MYSQL_ADMIN_USER}" "$@"; }
if [ "${MAC_OK:-}" != 1 ]; then
  echo "==> restoring as ${MYSQL_USER}: the backup is not signed with this addon's key, so every definer becomes ${MYSQL_USER}"
  DEFINER_TO=CURRENT_USER
elif [ -n "${MYSQL_ADMIN_USER:-}" ] && admin -e "SELECT 1" >/dev/null 2>&1; then
  RESTORE_USER="${MYSQL_ADMIN_USER}"; RESTORE_PASSWORD="${MYSQL_ADMIN_PASSWORD}"
  if [ "$(admin -e "SELECT @@GLOBAL.max_allowed_packet")" -lt 1073741824 ]; then
    admin -e "SET GLOBAL max_allowed_packet = 1073741824"
  fi
  if [ "${RESTORE_STRIP_OWNERSHIP:-}" = "1" ]; then DEFINER_TO="` + "\\`${MYSQL_USER}\\`@\\`%\\`" + `"; fi
else
  echo "==> restoring as ${MYSQL_USER}: the admin can't sign in, so every definer becomes ${MYSQL_USER}"
  DEFINER_TO=CURRENT_USER
fi
# A per-database dump onto a server without that database, as for postgres.
# The app user is granted a database made here, as on its own (GRANT reads _
# and % in a database name as wildcards).
if [ "${RESTORE_CREATE_DB:-}" = 1 ]; then
  if [ -n "${MYSQL_ADMIN_USER:-}" ] && admin -e "SHOW DATABASES" > /tmp/dbs 2>/dev/null; then
    if ! grep -qxF -e "${MYSQL_DB}" /tmp/dbs; then
      echo "==> creating database ${MYSQL_DB}"
      admin -e "CREATE DATABASE ` + "\\`${MYSQL_DB}\\`" + `"
      GRANT_DB=$(printf '%s' "${MYSQL_DB}" | sed 's/[_%]/\\&/g')
      admin -e "GRANT ALL ON ` + "\\`${GRANT_DB}\\`.* TO \\`${MYSQL_USER}\\`@\\`%\\`" + `"
    fi
  elif ! MYSQL_PWD="${MYSQL_PASSWORD}" mysql --skip-ssl-verify-server-cert -N -B -h "${MYSQL_HOST}" -u "${MYSQL_USER}" --database="${MYSQL_DB}" -e "SELECT 1" >/dev/null 2>&1; then
    echo "==> database ${MYSQL_DB} does not exist here (or ${MYSQL_USER} may not use it) and the admin can't sign in to create it; create it first, then run the restore again" >&2
    exit 1
  fi
fi
definers() {
  if [ -z "${DEFINER_TO}" ]; then cat; return; fi
  LC_ALL=C awk -v to="${DEFINER_TO}" '/^INSERT INTO / { print; next } { gsub(/DEFINER=` + "`[^`]*`@`[^`]*`" + `/, "DEFINER=" to); print }'
}
gunzip -c /tmp/dump.sql.gz | LC_ALL=C awk -f /tmp/generated.awk | definers \
  | MYSQL_PWD="${RESTORE_PASSWORD}" mysql --skip-ssl-verify-server-cert --max-allowed-packet=1G -h "${MYSQL_HOST}" -u "${RESTORE_USER}" --database="${MYSQL_DB}"
echo "==> done"
`
}
