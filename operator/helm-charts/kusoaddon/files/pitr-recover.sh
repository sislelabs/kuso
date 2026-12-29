# shellcheck shell=bash
# Second restore init container (the addon's postgres image): replay to
# TARGET on a private socket, then make the copy this addon's own. Safe to
# re-run: an interrupted replay continues, the SQL is idempotent, and
# done.json is written last.
set -uo pipefail
DATA="${DATA:-/var/lib/postgresql/data}"
PGDATA="${PGDATA:-${DATA}/pgdata}"
RST="${DATA}/.kuso-restore"
SOCK="${SOCK:-/tmp/kuso-restore}"
TERMLOG="${TERMLOG:-/dev/termination-log}"
FINISHED="${FINISHED:-/scripts/finished}"
export LC_ALL=C PGDATA

say() { echo "$*" >&2; printf '%s' "$*" | cut -c1-2000 > "${TERMLOG}" 2>/dev/null || true; }
die() { say "restore failed: $*"; pg_ctl -D "${PGDATA}" -m fast -w -t 120 stop >/dev/null 2>&1; exit 1; }

if [ -f "${RST}/done.json" ]; then cat "${RST}/done.json" > "${TERMLOG}" 2>/dev/null; exit 0; fi
if [ -f "${FINISHED}" ] && [ ! -e "${RST}/in-progress" ]; then exit 0; fi
[ -f "${RST}/fetched" ] || die "nothing was fetched to recover"
read -r END SEGSIZE < "${RST}/fetched"
case "$(postgres --version)" in *" ${PG_MAJOR}."*) ;; *) die "$(postgres --version) is not Postgres ${PG_MAJOR}" ;; esac

mkdir -p "${SOCK}" && chmod 700 "${SOCK}"
printf 'local all all trust\n' > "${SOCK}/hba.conf"
LOG="${RST}/recovery.log"
TARGETED=1
if [ -f "${RST}/replay-to-end" ]; then TARGETED=0; fi
if [ ! -f "${RST}/started" ]; then
  # Data of an HA addon: its settings point into the pods of CloudNativePG,
  # which writes them itself. Take the image's own, as a fresh addon has.
  if [ -f "${PGDATA}/custom.conf" ]; then
    sample=$(find /usr/share/postgresql /usr/local/share/postgresql -name postgresql.conf.sample 2>/dev/null | head -1)
    [ -n "${sample}" ] || die "this image has no sample configuration"
    cp "${sample}" "${PGDATA}/postgresql.conf" || die "cannot write the configuration"
    printf '%s\n' 'local all all trust' 'host all all 127.0.0.1/32 trust' 'host all all ::1/128 trust' 'local replication all trust' \
      'host replication all 127.0.0.1/32 trust' 'host replication all ::1/128 trust' 'host all all all scram-sha-256' > "${PGDATA}/pg_hba.conf" || die "cannot write pg_hba.conf"
    # The operator keeps postgresql.auto.conf read-only (0400), and the server
    # has to write to it again: a new file, not the old one emptied.
    rm -f "${PGDATA}/postgresql.auto.conf" "${PGDATA}/override.conf"
    { : > "${PGDATA}/postgresql.auto.conf"; } && { : > "${PGDATA}/pg_ident.conf"; } && { : > "${RST}/from-ha"; } || die "cannot write the configuration"
    # Last: while it is there, an interrupted start does all of this again.
    rm -f "${PGDATA}/custom.conf"
  fi
  : > "${PGDATA}/recovery.signal"
  rm -f "${PGDATA}/standby.signal" "${PGDATA}/postmaster.pid"
  : > "${RST}/started"; sync
fi
rm -f "${PGDATA}/postmaster.pid"

# Command-line settings outrank everything the source left in its files.
# hot_standby=off: with it on, a replay that meets a raised max_connections (or
# max_worker_processes, ...) pauses until somebody restarts the server.
set -- -c listen_addresses= -c unix_socket_directories="${SOCK}" -c hba_file="${SOCK}/hba.conf" \
  -c ssl=off -c archive_mode=off -c hot_standby=off -c primary_conninfo= -c primary_slot_name= \
  -c synchronous_standby_names= -c max_logical_replication_workers=0 -c default_transaction_read_only=off \
  -c logging_collector=off -c log_destination=stderr -c log_min_messages=info -c lc_messages=C -c log_timezone=UTC \
  -c "restore_command=if [ -f ${RST}/wal/%f.gz ]; then gunzip -c ${RST}/wal/%f.gz > \"%p\"; else cp ${RST}/wal/%f \"%p\"; fi" \
  -c "archive_cleanup_command=pg_archivecleanup -x .gz ${RST}/wal %r" -c recovery_target_timeline=current
if [ "${TARGETED}" = 1 ]; then
  set -- "$@" -c "recovery_target_time=${TARGET%Z}+00" -c recovery_target_inclusive=on -c recovery_target_action=promote
fi
postgres "$@" >> "${LOG}" 2>&1 &
PG=$!
trap 'kill -INT ${PG} 2>/dev/null; wait ${PG}; exit 1' TERM INT
# PGOPTIONS: a frozen source's database is read-only, whatever the command line
# says, and a function the app made in public must not run as the superuser.
# The name goes in PGDATABASE: -d reads one with a "=" as connection settings.
q() { PGOPTIONS="-c search_path=pg_catalog -c default_transaction_read_only=off" PGDATABASE="${DBN:-postgres}" psql -h "${SOCK}" -U "${SUPERUSER}" -X -v ON_ERROR_STOP=1 -tAq "$@"; }

while :; do
  if ! kill -0 "${PG}" 2>/dev/null; then
    wait "${PG}"
    if [ "${TARGETED}" = 1 ] && grep -q "recovery ended before configured recovery target was reached" "${LOG}"; then
      # No commit after TARGET is archived yet. The fetch proved the WAL
      # covers TARGET, so everything in it is wanted: start over from the
      # base without a target (the next two init containers).
      : > "${RST}/replay-to-end"; sync
      say "no transaction after the target; replaying the archive to its end"
      exit 0
    fi
    die "recovery stopped: $(grep -E 'FATAL|PANIC' "${LOG}" | tail -1)"
  fi
  # It takes no connections until it is promoted, and logs each one refused.
  if pg_controldata "${PGDATA}" 2>/dev/null | grep -q 'cluster state: *in production' &&
    [ "$(q -c 'SELECT pg_is_in_recovery()' 2>/dev/null)" = "f" ]; then break; fi
  sleep 1
done

# What was actually reached. last_xact_replay survives promotion but not a
# restart, so the first answer is kept.
if [ ! -f "${RST}/recovered" ]; then
  at=$(q -c "SELECT coalesce(to_char(pg_last_xact_replay_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"'), '')") || die "cannot read the recovered time"
  printf '%s' "${at}" > "${RST}/recovered.tmp" && mv "${RST}/recovered.tmp" "${RST}/recovered" && sync
fi
AT=$(cat "${RST}/recovered")
if [ -n "${AT}" ] && [[ "${AT}" > "${TARGET}" ]]; then die "recovered to ${AT}, past the target ${TARGET}"; fi
if [ "${TARGETED}" = 1 ]; then
  grep -qE "recovery stopping (before|after) (commit|abort)" "${LOG}" || die "recovery did not stop at the target"
else
  # An invalid record looks like the end of WAL: make sure the replay got
  # into the last archived segment.
  sw=$(q -c "SELECT substr(pg_walfile_name(pg_current_wal_lsn()), 1, 8)") || die "cannot read the timeline"
  hist=$(grep . "${PGDATA}/pg_wal/${sw}.history" | tail -1 | cut -f2)
  [ -n "${hist}" ] || die "cannot read where the replay ended"
  pos=$(( (16#${hist%%/*} << 32) + 16#${hist##*/} ))
  per=$(( 0x100000000 / SEGSIZE )); seg=$(( (pos - 1) / SEGSIZE ))
  got=$(printf '%08X%08X' $(( seg / per )) $(( seg % per )))
  if [[ "${got}" < "${END:8:16}" ]]; then die "replay ended at ${hist}, before the last archived segment ${END}"; fi
fi

[ "$(q -v db="${POSTGRES_DB}" <<< "SELECT 1 FROM pg_database WHERE datname = :'db'")" = "1" ] || die "the restored data has no database ${POSTGRES_DB}"
q -v pw="${CONN_PASSWORD}" <<< "ALTER ROLE kuso WITH LOGIN PASSWORD :'pw'" || die "cannot set the new password"
if [ -n "${ADMIN_PASSWORD:-}" ]; then q -v pw="${ADMIN_PASSWORD}" <<< "ALTER ROLE postgres WITH LOGIN PASSWORD :'pw'" || die "cannot set the new admin password"; fi
# The freeze of a source being upgraded is not the copy's.
q -v db="${POSTGRES_DB}" <<< 'ALTER DATABASE :"db" RESET default_transaction_read_only' || die "cannot make the copy writable"
q -v pw="${CONN_PASSWORD}" >/dev/null <<'SQL' || die "cannot reset the inherited roles and settings"
SELECT 'ALTER ROLE kuso_browser PASSWORD ' || quote_literal(:'pw') WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_browser') \gexec
SELECT 'ALTER ROLE kuso_reader PASSWORD ' || quote_literal(:'pw') WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_reader') \gexec
SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots;
SELECT 'ALTER SYSTEM RESET max_slot_wal_keep_size' FROM pg_roles WHERE rolname = 'kuso_pitr' AND pg_size_bytes(current_setting('max_slot_wal_keep_size')) = pg_size_bytes(substring(shobj_description(oid, 'pg_authid') FROM '^kuso max_slot_wal_keep_size=([0-9]+MB)$')) \gexec
SELECT 'ALTER ROLE kuso_pitr NOLOGIN NOREPLICATION PASSWORD NULL' WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
SELECT 'DROP OWNED BY kuso_pitr' WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
SELECT 'DROP ROLE kuso_pitr' WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
ALTER SYSTEM RESET archive_mode;
ALTER SYSTEM RESET archive_command;
ALTER SYSTEM RESET archive_library;
ALTER SYSTEM RESET restore_command;
ALTER SYSTEM RESET primary_conninfo;
ALTER SYSTEM RESET primary_slot_name;
ALTER SYSTEM RESET synchronous_standby_names;
SQL
if [ -f "${RST}/from-ha" ]; then
  # Logins the operator used; nothing here knows them.
  q <<< "SELECT format('ALTER ROLE %I NOLOGIN', rolname) FROM pg_roles WHERE rolname IN ('streaming_replica', 'cnpg_pooler_pgbouncer', 'cnpg_metrics_exporter') \gexec" >/dev/null || die "cannot lock the operator's roles"
fi
# An enabled subscription would consume the source's upstream slot.
dbs=$(q -c "SELECT datname FROM pg_database WHERE datallowconn") || die "cannot list the databases"
while IFS= read -r db; do
  DBN="${db}" q >/dev/null <<'SQL' || die "cannot disable the subscriptions in a database"
SELECT format('ALTER SUBSCRIPTION %I DISABLE', s.subname) FROM pg_subscription s JOIN pg_database d ON d.oid = s.subdbid WHERE d.datname = current_database() AND s.subenabled \gexec
SQL
done <<< "${dbs}"
# Replaced by rename: a crash must not leave an empty pg_hba.conf.
cp -p "${PGDATA}/pg_hba.conf" "${PGDATA}/pg_hba.conf.kuso" && grep -v '# kuso-pitr$' "${PGDATA}/pg_hba.conf" > "${PGDATA}/pg_hba.conf.kuso" && sync && mv -f "${PGDATA}/pg_hba.conf.kuso" "${PGDATA}/pg_hba.conf" || die "cannot clean pg_hba.conf"
q -c CHECKPOINT >/dev/null || die "checkpoint failed"
kill -INT "${PG}"; wait "${PG}" || die "the recovered server did not stop cleanly"

rm -rf "${RST}/wal" "${PGDATA}/recovery.signal"
printf '{"restored":"%s","target":"%s","recoveredTo":"%s","replayedToEnd":%s}' "${RESTORE_ID}" "${TARGET}" "${AT}" "$([ "${TARGETED}" = 1 ] && echo false || echo true)" > "${RST}/done.tmp"
sync; mv "${RST}/done.tmp" "${RST}/done.json"; sync
rm -f "${RST}/error"
cat "${RST}/done.json" > "${TERMLOG}" 2>/dev/null
cat "${RST}/done.json" >&2
