{{- /*
kusoaddon.backupPrune — retention prune shell shared by every backup CronJob.

Call with (dict "mode" "files") for kinds that write <ts>.<ext> objects, or
(dict "mode" "prefixes") for the s3 kind, which writes <ts>/ snapshot
prefixes. Every backup key starts with the stamp `date -u +%Y%m%dT%H%M%SZ`
produced, so age is compared on that stamp as a 14-digit integer. Nothing
parses a date string: the image's `date` is busybox, which rejected the
ISO form the old per-object parse used, so every object got obj_ts=0 and
was skipped while the Job still exited 0.

Fails safe: a failed or unparseable listing deletes nothing, names without
a leading stamp are never touched, and the newest KEEP_MIN objects of each
series survive even when they are all past retention.
*/ -}}
{{- define "kusoaddon.backupPrune" -}}
# retention-prune:begin
if [ -n "${RETENTION_DAYS:-}" ] && [ "${RETENTION_DAYS}" -gt 0 ]; then
  # `{ ... } || true`: the backup already uploaded by here, so a prune
  # problem must never fail the Job and fire a false backup-failed alert.
  # set -e does not apply inside it, hence the explicit checks.
  { KEEP_MIN=3
    CUTOFF=$(date -u -d "@$(( $(date +%s) - RETENTION_DAYS * 86400 ))" +%Y%m%d%H%M%S) || CUTOFF=""
    echo "==> pruning {{ if eq .mode "prefixes" }}snapshots{{ else }}dumps{{ end }} older than ${RETENTION_DAYS}d (cutoff=${CUTOFF}, keep newest ${KEEP_MIN})"
    case "${CUTOFF}" in
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) ;;
      *) echo "    bad cutoff; not pruning"; CUTOFF="" ;;
    esac
    if [ -z "${CUTOFF}" ]; then
      :
    elif ! LISTING=$(aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}"); then
      echo "    listing failed; not pruning"
    else
      {{- if eq .mode "prefixes" }}
      NAMES=$(printf '%s\n' "${LISTING}" | awk '$1 == "PRE" {print $2}')
      {{- else }}
      NAMES=$(printf '%s\n' "${LISTING}" | awk '$1 != "PRE" { sub(/^[^ ]+ +[^ ]+ +[0-9]+ /, ""); print }')
      {{- end }}
      # A same-name predecessor's dumps share this prefix. Unless the owner
      # marker claims them for this addon, only stamps from this addon's
      # lifetime are prune candidates (and count toward KEEP_MIN).
      if [ -n "${OWNER_SINCE:-}" ] && ! aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}.kuso-owner.json" - 2>/dev/null \
          | grep -qF "\"addonUID\":\"${OWNER_UID}\""; then
        NAMES=$(printf '%s\n' "${NAMES}" | awk -v since="${OWNER_SINCE}" \
          'match($0, /^[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z/) { s = substr($0, 1, 8) substr($0, 10, 6); if (s >= since) print }')
      fi
      # KEEP_MIN is per series (the name after the stamp: ".sql.gz",
      # ".db-<tenant>.sql.gz", their manifests), not per run: a tenant
      # whose dumps failed for the last few runs must still keep its own
      # newest copies. "<stamp>|<series>|<name>", newest first per series;
      # anything past the KEEP_MIN newest of its series and older than
      # CUTOFF goes.
      {{- if .dbSeries }}
      # A ".db-<name>" series whose database is gone (a dropped preview or
      # env clone, seeded from production data) gets no new dumps, so
      # KEEP_MIN would hold its last copies forever. Once the run listed
      # the live databases (DBLIST_OK=1, ALL_DBS), such a series keeps
      # nothing past retention. An unknown listing changes nothing.
      {{- end }}
      printf '%s\n' "${NAMES}" \
        | sed -n 's/^\([0-9]\{8\}\)T\([0-9]\{6\}\)Z\(.*\)$/\1\2|\3|&/p' \
        | sort -t '|' -k2,2 -k1,1r \
        | awk -F '|' -v keep="${KEEP_MIN}" -v cutoff="${CUTOFF}" {{- if .dbSeries }} -v listed="${DBLIST_OK:-0}" -v live="$(db_key "${ALL_DBS:-}" | tr '\n' '/')"{{ end }} \
            {{- if .dbSeries }}
            'BEGIN { nl = split(live, l, "/"); for (i = 1; i <= nl; i++) if (l[i] != "") alive[l[i]] = 1 }
             { if ($2 != prev) { n = 0; prev = $2; k = keep
                 if (listed == "1" && $2 ~ /^\.db-.+\.sql\.gz(\.manifest\.json)?$/) {
                   db = $2; sub(/^\.db-/, "", db); sub(/\.sql\.gz(\.manifest\.json)?$/, "", db)
                   if (!(db in alive)) k = 0
                 } }
               n++; if (n > k && ($1 + 0) < (cutoff + 0)) print $3 }' \
            {{- else }}
            '{ if ($2 != prev) { n = 0; prev = $2 } n++; if (n > keep && ($1 + 0) < (cutoff + 0)) print $3 }' \
            {{- end }}
        | while IFS= read -r name; do
          {{- if eq .mode "prefixes" }}
          echo "    rm -r s3://${BUCKET}/${PREFIX}${name}"
          aws s3 rm --endpoint-url "${S3_ENDPOINT}" --recursive "s3://${BUCKET}/${PREFIX}${name}" || true
          {{- else }}
          echo "    rm s3://${BUCKET}/${PREFIX}${name}"
          aws s3 rm --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}${name}" || true
          {{- end }}
      done
    fi ; } || true
fi
# retention-prune:end
{{- end -}}

{{- /*
kusoaddon.backupDBKeyFn — db_key prints a database's name (or a list, one a
line) as it goes into a backup key. A "/" would put the dump a path level
deeper, where the prune and the restore don't see it as this database's; the
rest breaks the manifest or the prune's own fields. dbKeyUnescape in
handlers/backups.go reads it back.
*/ -}}
{{- define "kusoaddon.backupDBKeyFn" -}}
db_key() { printf '%s\n' "$1" | sed 's/%/%25/g; s#/#%2F#g; s/|/%7C/g; s/"/%22/g; s/\\/%5C/g'; }
{{- end -}}

{{- /*
kusoaddon.backupRetentionDays — RETENTION_DAYS for the prune step.
0 means "keep forever" (the prune skips), so it must survive: `default 14`
treats 0 as empty and silently re-enabled the 14-day prune. Only a missing
or null key falls back to 14.
*/ -}}
{{- define "kusoaddon.backupRetentionDays" -}}
{{- $b := .Values.backup | default dict -}}
{{- if and (hasKey $b "retentionDays") (not (kindIs "invalid" $b.retentionDays)) -}}
{{- $b.retentionDays | int -}}
{{- else -}}
14
{{- end -}}
{{- end -}}

{{- /*
kusoaddon.pgGlobalsFn — pg_globals DB prints the statements pg_dump leaves
out: roles and their grants and settings, the database's settings, and role
grants on the database. A dump that GRANTs to a role fails as a whole on a
server without it, such as a rebuilt addon. One statement per line; restores
into another addon drop the "-- kuso-globals" ones (pgOwnershipFilterShell).
A statement the restoring role may not run only warns. Roles need a superuser
conn role, the only kind that can make them. Not for the instance server,
whose tenant roles kuso-server makes.
default_transaction_read_only is an upgrade's freeze, not the app's setting,
and a preload library the new server lacks would fail every login.
*/ -}}
{{- define "kusoaddon.pgGlobalsFn" -}}
pg_globals() { # database
  [ "${PROJECT}" != "kuso-instance" ] || return 0
  PGDATABASE="$1" PGPASSWORD="${POSTGRES_PASSWORD}" "${PSQL}" -X -v ON_ERROR_STOP=1 -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -tAq <<'KUSOSQL'
SELECT CASE WHEN rolsuper THEN 'pg_authid' ELSE 'pg_roles' END AS authid FROM pg_roles WHERE rolname = current_user \gset
WITH su AS (SELECT 1 FROM pg_roles WHERE rolname = current_user AND rolsuper),
app AS (
  SELECT * FROM pg_roles
  WHERE rolname !~ '^pg_' AND rolname NOT IN ('postgres', 'kuso', 'kuso_browser', 'kuso_reader', 'kuso_pitr', current_user) AND oid <> 10 AND EXISTS (SELECT 1 FROM su)),
settings AS (
  SELECT s.setdatabase, s.setrole, split_part(c, '=', 1) AS name, substr(c, strpos(c, '=') + 1) AS val
  FROM pg_db_role_setting s, unnest(s.setconfig) AS c
  WHERE s.setdatabase IN (0, (SELECT oid FROM pg_database WHERE datname = current_database())) AND split_part(c, '=', 1) <> 'default_transaction_read_only' AND c !~ '^[a-z_]*preload_libraries='),
quoted AS (
  SELECT setdatabase, setrole, format('SET %I TO %s', name,
    CASE WHEN val = '' THEN '''''' WHEN name IN ('search_path', 'temp_tablespaces') THEN val ELSE quote_literal(val) END) AS setting
  FROM settings),
stmts(ord, tag, guard, stmt) AS (
  SELECT 1, 'globals', format('NOT EXISTS (SELECT FROM pg_roles WHERE rolname = %L)', rolname), quote_literal(format('CREATE ROLE %I WITH %s %s %s %s %s %s %s CONNECTION LIMIT %s%s%s', rolname,
    CASE WHEN rolsuper THEN 'SUPERUSER' ELSE 'NOSUPERUSER' END, CASE WHEN rolinherit THEN 'INHERIT' ELSE 'NOINHERIT' END,
    CASE WHEN rolcreaterole THEN 'CREATEROLE' ELSE 'NOCREATEROLE' END, CASE WHEN rolcreatedb THEN 'CREATEDB' ELSE 'NOCREATEDB' END,
    CASE WHEN rolcanlogin THEN 'LOGIN' ELSE 'NOLOGIN' END, CASE WHEN rolreplication THEN 'REPLICATION' ELSE 'NOREPLICATION' END,
    CASE WHEN rolbypassrls THEN 'BYPASSRLS' ELSE 'NOBYPASSRLS' END, rolconnlimit,
    coalesce(' PASSWORD ' || quote_literal((SELECT rolpassword FROM :authid a WHERE a.oid = app.oid)), ''),
    coalesce(' VALID UNTIL ' || quote_literal(rolvaliduntil), ''))) FROM app
  UNION ALL SELECT 2, 'globals', 'true', quote_literal(format('GRANT %I TO %I%s', r.rolname, m.rolname, CASE WHEN am.admin_option THEN ' WITH ADMIN OPTION' ELSE '' END))
    FROM pg_auth_members am JOIN pg_roles r ON r.oid = am.roleid JOIN app m ON m.oid = am.member WHERE r.oid <> 10
  UNION ALL SELECT 3, 'globals', 'true', format('%L', format('ALTER ROLE %I %s', r.rolname, setting)) FROM quoted q JOIN pg_roles r ON r.oid = q.setrole
    WHERE q.setdatabase = 0 AND r.rolname NOT IN ('postgres', 'kuso_browser', 'kuso_reader', 'kuso_pitr') AND (r.rolname = current_user OR EXISTS (SELECT 1 FROM su))
  UNION ALL SELECT 4, 'globals', 'true', format('''ALTER ROLE %s IN DATABASE '' || quote_ident(current_database()::text) || %L', replace(quote_ident(r.rolname), '''', ''''''), ' ' || setting)
    FROM quoted q JOIN pg_roles r ON r.oid = q.setrole WHERE q.setdatabase <> 0 AND r.rolname NOT IN ('postgres', 'kuso_browser', 'kuso_reader', 'kuso_pitr') AND (r.rolname = current_user OR EXISTS (SELECT 1 FROM su))
  UNION ALL SELECT 5, 'dbsettings', 'true', format('''ALTER DATABASE '' || quote_ident(current_database()::text) || %L', ' ' || setting) FROM quoted WHERE setrole = 0 AND setdatabase <> 0
  UNION ALL SELECT 6, 'globals', 'true', format('''GRANT %s ON DATABASE '' || quote_ident(current_database()::text) || %L', x.privilege_type, format(' TO %I', app.rolname))
    FROM pg_database d, aclexplode(d.datacl) x JOIN app ON app.oid = x.grantee WHERE d.datname = current_database())
SELECT format('DO $kuso_globals$ BEGIN IF %s THEN EXECUTE %s; END IF; EXCEPTION WHEN OTHERS THEN RAISE WARNING ''%%'', SQLERRM; END $kuso_globals$; -- kuso-%s', guard, stmt, tag)
FROM stmts WHERE guard || stmt NOT LIKE '%$kuso\_globals$%' AND strpos(guard || stmt, chr(10)) = 0 ORDER BY ord, stmt;
KUSOSQL
}
{{- end -}}
