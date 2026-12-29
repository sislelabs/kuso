package backup

import "strings"

// PGCopyShell is the shared part of every Job that pipes one Postgres into
// another (preview seeds, addon upgrades). Env: SRC_* and DST_*
// {HOST,PORT,USER,PASSWORD,DB}, and {SRC,DST}_ADMIN_USER/_PASSWORD when
// that side's conn role is no superuser. It leaves PG_DUMP, PSQL,
// SRC_MAJOR, DST_MAJOR and a strip_exts filter behind.
var PGCopyShell = `
# The admin sessions must not run a function or operator the app made in
# public. pg_dump, and the dump it writes, set their own search_path.
export PGOPTIONS="-c search_path=pg_catalog"
# A conn role that is no superuser can own a table with FORCE ROW LEVEL
# SECURITY, which pg_dump cannot read as that role: read the source as its
# admin. The destination is still written as its conn role.
if [ -n "${SRC_ADMIN_USER:-}" ]; then SRC_USER="${SRC_ADMIN_USER}"; SRC_PASSWORD="${SRC_ADMIN_PASSWORD}"; fi
# Wait for both servers to accept connections: a brand-new StatefulSet pod
# can be "ready" a beat before Postgres listens on TCP, and a fresh Job
# pod's network is not admitted at once. Up to ~3 min each.
wait_pg() { # host port user
  i=0
  until pg_isready -h "$1" -p "$2" -U "$3" -q; do
    i=$((i+1))
    if [ "$i" -ge 90 ]; then echo "==> $1:$2 never became ready" >&2; exit 1; fi
    echo "==> waiting for $1:$2 ($i)…"; sleep 2
  done
}
echo "==> waiting for source ${SRC_HOST}:${SRC_PORT:-5432} and destination ${DST_HOST}:${DST_PORT:-5432}"
PGPASSWORD="${SRC_PASSWORD}" wait_pg "${SRC_HOST}" "${SRC_PORT:-5432}" "${SRC_USER}"
PGPASSWORD="${DST_PASSWORD}" wait_pg "${DST_HOST}" "${DST_PORT:-5432}" "${DST_USER}"
# Match the client to the servers, as the kusoaddon backup CronJob does.
# The image ships 16/17/18 under /usr/libexec/postgresql<major>/; the
# default pg_dump is 18, which writes SET transaction_timeout — unknown
# before PG17 — so an 18 dump restored into a PG16 server aborts under
# ON_ERROR_STOP before creating anything. pg_dump must also be >= the
# source, so use the newer of the two majors.
pgbin() { # major tool
  if [ -n "$1" ] && [ -x "/usr/libexec/postgresql$1/$2" ]; then echo "/usr/libexec/postgresql$1/$2"; return; fi
  for v in 18 17 16; do
    if [ -x "/usr/libexec/postgresql$v/$2" ]; then echo "/usr/libexec/postgresql$v/$2"; return; fi
  done
  echo "$2"
}
pgmajor() { # host user password db
  n=$(PGPASSWORD="$3" $(pgbin "" psql) -h "$1" -U "$2" -d "$4" -tAc "SHOW server_version_num" 2>/dev/null | tr -dc '0-9')
  [ -n "$n" ] && echo $((n / 10000))
}
SRC_MAJOR=$(pgmajor "${SRC_HOST}" "${SRC_USER}" "${SRC_PASSWORD}" "${SRC_DB}")
DST_MAJOR=$(pgmajor "${DST_HOST}" "${DST_USER}" "${DST_PASSWORD}" "${DST_DB}")
MAJOR="${DST_MAJOR}"
if [ -n "${SRC_MAJOR}" ] && { [ -z "${MAJOR}" ] || [ "${SRC_MAJOR}" -gt "${MAJOR}" ]; }; then MAJOR="${SRC_MAJOR}"; fi
PG_DUMP=$(pgbin "${MAJOR}" pg_dump)
PSQL=$(pgbin "${MAJOR}" psql)
echo "==> dumping ${SRC_HOST}/${SRC_DB} (pg${SRC_MAJOR:-?}) → ${DST_HOST}/${DST_DB} (pg${DST_MAJOR:-?}) with ${PG_DUMP}"
# A destination whose conn role is no superuser (it has an admin Secret)
# cannot create or drop untrusted extensions, and the dump does both. Make
# every extension of the source's public schema up front, untrusted ones as
# the admin, and drop their statements from the dump. The dump itself is
# never replayed as admin: its functions and triggers are someone's code.
EXTS=" "
if [ -n "${DST_ADMIN_USER:-}" ]; then
  PGPASSWORD="${SRC_PASSWORD}" "${PSQL}" -h "${SRC_HOST}" -U "${SRC_USER}" -d "${SRC_DB}" -qAt -F ' ' -c "
    SELECT e.extname, coalesce(v.trusted, false) FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
    LEFT JOIN pg_available_extension_versions v ON v.name = e.extname AND v.version = e.extversion
    WHERE n.nspname = 'public' AND e.extname ~ '^[a-z0-9_-]+$' ORDER BY e.oid" > /tmp/exts
  while read -r ext trusted; do
    if [ "$trusted" = t ]; then
      PGPASSWORD="${DST_PASSWORD}" "${PSQL}" -v ON_ERROR_STOP=1 -q -h "${DST_HOST}" -U "${DST_USER}" -d "${DST_DB}" \
        -c "CREATE EXTENSION IF NOT EXISTS \"$ext\" SCHEMA public" </dev/null
    else
      PGPASSWORD="${DST_ADMIN_PASSWORD}" "${PSQL}" -v ON_ERROR_STOP=1 -q -h "${DST_HOST}" -U "${DST_ADMIN_USER}" -d "${DST_DB}" \
        -c "CREATE EXTENSION IF NOT EXISTS \"$ext\" SCHEMA public" </dev/null
    fi
    EXTS="${EXTS}${ext} "
  done < /tmp/exts
else
  # Without an admin (an HA addon) kuso-server has made the untrusted ones.
  # The role can't touch those it does not own; one that is a superuser owns all.
  # pg_stat_statements is not carried into an HA addon: CloudNativePG drops it
  # there, and a later restore of a backup that has it would fail.
  EXTS=" $(PGPASSWORD="${DST_PASSWORD}" "${PSQL}" -X -h "${DST_HOST}" -U "${DST_USER}" -d "${DST_DB}" -qAt \
    -c "SELECT 'pg_stat_statements' FROM pg_roles WHERE rolname = current_user AND NOT rolsuper" -c ` + shellQuote(keptExtsSQL) + ` | tr '\n' ' ')"
fi
` + stripExtsShell

// stripExtsShell defines strip_exts, which drops a dump's DROP/CREATE/COMMENT
// statements for the extensions named in EXTS (space separated, with a space
// at both ends).
const stripExtsShell = `
strip_exts() {
  awk -v exts="${EXTS}" '
    function known(n) { gsub(/[";]/, "", n); return index(exts, " " n " ") > 0 }` + pgCopyAwk + `
    /^DROP EXTENSION IF EXISTS [^ ]+;$/ && known($5) { next }
    /^CREATE EXTENSION IF NOT EXISTS / && known($6) { next }
    /^COMMENT ON EXTENSION .*;$/ && known($4) { next }
    { print }'
}
`

// keptExtsSQL lists the extensions the connected role may not drop.
// extRowsSQL empties the extensions' configuration tables of exactly the rows
// pg_dump includes (PostGIS's custom spatial_ref_sys entries), and
// keptExtRowsSQL does so for the kept ones only: a --clean dump drops the rest.
const keptExtsSQL = `SELECT extname FROM pg_extension WHERE NOT pg_has_role(current_user, extowner, 'MEMBER') AND extname ~ '^[A-Za-z0-9_-]+$' AND extname <> 'plpgsql' ORDER BY 1`

var keptExtRowsSQL = strings.Replace(extRowsSQL, "WHERE ", "WHERE NOT pg_has_role(current_user, e.extowner, 'MEMBER') AND ", 1)

const extRowsSQL = `DO $kuso$
DECLARE r record;
BEGIN
  FOR r IN SELECT c.tab, c.cond FROM pg_extension e, unnest(e.extconfig, e.extcondition) AS c(tab, cond)
    WHERE has_table_privilege(c.tab, 'DELETE')
  LOOP
    EXECUTE format('DELETE FROM %s %s', r.tab::regclass, coalesce(r.cond, ''));
  END LOOP;
END
$kuso$;`

// hasUserRelationsSQL is the test backup-cronjob.yaml applies to the postgres
// database.
const hasUserRelationsSQL = `SELECT count(*) > 0 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p','v','m','S','f') AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_' AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`

// UpgradeScript copies a whole database into a fresh addon and compares the
// two. UPGRADE_FROZEN=1 means the source is read-only, so any difference is
// a failure; without it the source is live and drift is only reported.
func UpgradeScript() string {
	return `
set -eo pipefail
fail() { echo "UPGRADE_ERROR: $*"; exit 2; }
` + PGCopyShell + pgReplaceShell + StripPreambleGUCsShell + OneTransactionShell + `
src() { PGPASSWORD="${SRC_PASSWORD}" "${PSQL}" -X -v ON_ERROR_STOP=1 -qAt -h "${SRC_HOST}" -U "${SRC_USER}" -d "${SRC_DB}" "$@"; }
# Read-only checks run as the admin when there is one, so row-level security
# hides no rows from the comparison.
dst() { PGPASSWORD="${DST_ADMIN_PASSWORD:-${DST_PASSWORD}}" "${PSQL}" -X -v ON_ERROR_STOP=1 -qAt -h "${DST_HOST}" -U "${DST_ADMIN_USER:-${DST_USER}}" -d "${DST_DB}" "$@"; }
if [ -z "${SRC_MAJOR}" ] || [ -z "${DST_MAJOR}" ]; then fail "could not read the server versions"; fi
OTHERS=$(src -c "SELECT string_agg(datname::text, ', ' ORDER BY datname) FROM pg_database WHERE NOT datistemplate AND datname NOT IN ('postgres', current_database()) AND datname::text !~ '^kuso_drill_[0-9]{10}$'")
if [ -n "${OTHERS}" ]; then fail "the addon holds more databases (${OTHERS}) and an upgrade copies only ${SRC_DB}; move those with addon-backup first"; fi
# The maintenance database counts once somebody keeps data in it, as it does
# for a backup.
if [ "${SRC_DB}" != postgres ] && [ "$(PGPASSWORD="${SRC_PASSWORD}" "${PSQL}" -X -qAt -h "${SRC_HOST}" -U "${SRC_USER}" -d postgres \
    -c ` + shellQuote(hasUserRelationsSQL) + ` 2>/dev/null || true)" = t ]; then
  fail "the addon also holds tables in the database postgres and an upgrade copies only ${SRC_DB}; move those with addon-backup first"
fi
if [ "${UPGRADE_VOLUME_BYTES:-0}" -gt 0 ]; then
  FITS=$(src -c "SELECT pg_database_size(current_database()) <= 0.8 * ${UPGRADE_VOLUME_BYTES}")
  if [ "${FITS}" != "t" ]; then fail "the data would fill more than 80% of the new addon's disk; pass a bigger --storage-size"; fi
fi
RESTORE_REPLACE=1
copy_sql() {
  pg_replace_sql || return 1
  echo ` + shellQuote(extRowsSQL) + `
  # Extensions outside public are the dump's to create; drop an earlier copy's.
  # A copied subscription keeps the name of the source's slot: let go of it
  # first, or dropping the copy would drop the slot on the publisher.
  cat <<'KUSOSQL'
DO $kuso$
DECLARE r record;
BEGIN
  FOR r IN SELECT s.subname FROM pg_subscription s JOIN pg_database d ON d.oid = s.subdbid
    WHERE d.datname = current_database() AND pg_has_role(current_user, s.subowner, 'MEMBER')
  LOOP
    EXECUTE format('ALTER SUBSCRIPTION %I DISABLE', r.subname);
    EXECUTE format('ALTER SUBSCRIPTION %I SET (slot_name = NONE)', r.subname);
    EXECUTE format('DROP SUBSCRIPTION %I', r.subname);
  END LOOP;
  FOR r IN SELECT e.extname, n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
    WHERE n.nspname NOT IN ('public', 'pg_catalog') AND pg_has_role(current_user, e.extowner, 'MEMBER') AND pg_has_role(current_user, n.nspowner, 'MEMBER')
  LOOP
    EXECUTE format('DROP EXTENSION IF EXISTS %I CASCADE', r.extname);
    EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', r.nspname);
  END LOOP;
END
$kuso$;
KUSOSQL
  PGPASSWORD="${SRC_PASSWORD}" "${PG_DUMP}" --no-owner --no-acl -h "${SRC_HOST}" -U "${SRC_USER}" "${SRC_DB}" | strip_preamble_gucs | strip_exts
}
one_transaction copy_sql | PGPASSWORD="${DST_PASSWORD}" "${PSQL}" -X -q -v ON_ERROR_STOP=1 -h "${DST_HOST}" -U "${DST_USER}" -d "${DST_DB}" >/dev/null
# An index expression may call a function in public. A subshell: in some
# shells an assignment before a function call outlives the call.
(PGOPTIONS=""; dst -c "ANALYZE") 2>/dev/null || echo "==> ANALYZE skipped"
echo "==> comparing"
# One line per table (exact row count), sequence and object kind. Objects
# that belong to an extension are left out: their versions may differ.
# NOT NULL constraints are skipped: only 18 keeps them in pg_constraint.
cat > /tmp/objects.sql <<'KUSOSQL'
SET search_path = pg_catalog;
SELECT format('SELECT %L || count(*) FROM ONLY %I.%I', 'table ' || n.nspname || '.' || c.relname || ' ', n.nspname, c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'r' AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
ORDER BY n.nspname, c.relname \gexec
SELECT 'sequence ' || schemaname || '.' || sequencename || ' ' || coalesce(last_value::text, '-') FROM pg_sequences ORDER BY schemaname, sequencename;
SELECT 'relkind ' || c.relkind::text || ' ' || count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
GROUP BY c.relkind ORDER BY 1;
SELECT 'constraint ' || contype::text || ' ' || count(*) FROM pg_constraint k JOIN pg_namespace n ON n.oid = k.connamespace
WHERE contype <> 'n' AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = k.conrelid AND d.deptype = 'e')
GROUP BY contype ORDER BY 1;
SELECT 'trigger ' || count(*) FROM pg_trigger WHERE NOT tgisinternal;
SELECT 'function ' || count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype IN ('e', 'i'));
SELECT 'largeobject ' || count(*) FROM pg_largeobject_metadata;
KUSOSQL
src -f /tmp/objects.sql > /tmp/src.txt
dst -f /tmp/objects.sql > /tmp/dst.txt
TABLES=$(grep -c '^table ' /tmp/src.txt || true)
# Summed by the shell: busybox awk prints %d through a 32-bit int.
# Digits only: a table's name may hold a newline and end a line itself, and
# shell arithmetic evaluates what it is given.
ROWS=0
for n in $(awk '$1 == "table" && $NF ~ /^(0|[1-9][0-9]*)$/ { print $NF }' /tmp/dst.txt); do ROWS=$((ROWS + n)); done
sort /tmp/src.txt > /tmp/src.sorted
sort /tmp/dst.txt > /tmp/dst.sorted
comm -23 /tmp/src.sorted /tmp/dst.sorted | sed 's/^/source has: /' > /tmp/diff.txt
comm -13 /tmp/src.sorted /tmp/dst.sorted | sed 's/^/copy has: /' >> /tmp/diff.txt
if [ -s /tmp/diff.txt ]; then
  echo "==> differences:"; head -40 /tmp/diff.txt
  if [ "${UPGRADE_FROZEN:-}" = 1 ]; then fail "the copy does not match the source ($(head -1 /tmp/diff.txt | cut -c1-200))"; fi
  echo "UPGRADE_DRIFT: $(grep -c '^source' /tmp/diff.txt || true)"
fi
echo "UPGRADE_RESULT tables=${TABLES} rows=${ROWS}"
`
}

// shellQuote single-quotes s for sh.
func shellQuote(s string) string {
	out := "'"
	for _, r := range s {
		if r == '\'' {
			out += `'\''`
		} else {
			out += string(r)
		}
	}
	return out + "'"
}
