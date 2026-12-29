# shellcheck shell=bash
# WAL archiver for one Postgres addon (Deployment <addon>-wal). Streams WAL
# with pg_receivewal into a spool volume, uploads each finished segment and
# takes daily base backups. Never restarts or reconfigures the database
# beyond the kuso_pitr role, its pg_hba line and max_slot_wal_keep_size.
set -uo pipefail
. "${LIB:-/scripts/pitr-lib.sh}"

SLOT=kuso_pitr
ROLE=kuso_pitr
SPOOL="${SPOOL:-/spool}"
WORK="${WORK:-/tmp/pitr}"
WAL_DIR="${SPOOL}/wal"
MARKS="${SPOOL}/marks"
SEALED="${SPOOL}/sealed"
PITR_PREFIX="${PROJECT}/${ADDON}/pitr"
MARK_EVERY="${MARK_EVERY:-60}"
BASE_EVERY="${BASE_EVERY:-86400}"
BASE_RETRY="${BASE_RETRY:-900}"
TICK="${TICK:-5}"
SPOOL_MAX_SEGS="${SPOOL_MAX_SEGS:-96}"
# Commits are stamped just before their WAL is inserted, so a commit can
# carry a time slightly older than an LSN read after it. Marks claim less.
MARK_MARGIN="${MARK_MARGIN:-2 seconds}"
TIMEFMT="YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\""

mkdir -p "${WORK}" "${WAL_DIR}" "${MARKS}" "${SEALED}"
export HOME="${WORK}" LC_ALL=C PGCONNECT_TIMEOUT=10 PGAPPNAME=kuso-pitr

PGBIN=""
if [ -x "/usr/libexec/postgresql${PG_MAJOR}/pg_receivewal" ]; then PGBIN="/usr/libexec/postgresql${PG_MAJOR}"; fi

STATE=starting; DETAIL="starting"
GEN=""; SYSID=""; TLI=""; SEGSIZE=""; LAST_SEG=""; LAST_MARK=""
IDLE_SNAP=""; IDLE_SEG=""; IDLE_POS=0
STORE=""; MOVED=0
BASE_PID=""; BASE_OK_AT=0; BASE_TRY_AT=0; BASE_ERR=""; HAVE_BASE=0
RECV_PID=""; RECV_FAILS=0; RECV_AT=0; GAP_NOTE=""; MARK_AT=0; PUB_AT=0; AUDIT_AT=0; SETUP_AT=0; SETUP_OK=0

beat() { date +%s > "${WORK}/heartbeat"; }

pw() { cat "${PITR_SECRET_DIR}/password"; }
conn() { echo "host=${POSTGRES_HOST} port=5432 user=$1 dbname=postgres sslmode=${PGSSLMODE_WANT:-disable}"; }
# sq: superuser SQL, only for setup. rq: everything else, as kuso_pitr.
# search_path: a function or operator the app made in public must not run here.
sq() { PGPASSWORD="$(cat "${ADMIN_PASSWORD_FILE}")" PGOPTIONS="-c search_path=pg_catalog -c statement_timeout=30000 -c lock_timeout=10000" timeout 60 "${PGBIN}/psql" "$(conn "${ADMIN_USER}")" -X -v ON_ERROR_STOP=1 -tAq "$@"; }
rq() { PGPASSWORD="$(pw)" PGOPTIONS="-c search_path=pg_catalog -c statement_timeout=30000" timeout 60 "${PGBIN}/psql" "$(conn "${ROLE}")" -X -v ON_ERROR_STOP=1 -tAq "$@" 2>"${WORK}/rq.err"; }

set_state() {
  if [ "${STATE}|${DETAIL}" != "$1|$2" ]; then log "state: $1: $2"; PUB_AT=0; fi
  STATE="$1"; DETAIL="$2"
}

esc() { printf '%s' "$1" | tr -d '"\\' | tr '\n\t' '  ' | cut -c1-300; }

publish() {
  local now; now=$(date +%s)
  if [ $(( now - PUB_AT )) -lt 60 ]; then return; fi
  s3_put_json "{\"version\":1,\"state\":\"${STATE}\",\"detail\":\"$(esc "${DETAIL}")\",\"gen\":\"${GEN}\",\"at\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"lastArchivedAt\":\"${LAST_MARK}\",\"lastSegment\":\"${LAST_SEG}\",\"gap\":\"$(esc "${GAP_NOTE}")\",\"baseError\":\"$(esc "${BASE_ERR}")\"}" "${PITR_PREFIX}/status.json" 2>/dev/null && PUB_AT=${now}
}

# --- database setup ----------------------------------------------------

hba_line() { # TLS flips between host and hostssl
  if [ "${PGSSLMODE_WANT:-disable}" = "require" ]; then echo "hostssl replication ${ROLE} all scram-sha-256 # kuso-pitr"
  else echo "host replication ${ROLE} all scram-sha-256 # kuso-pitr"; fi
}

setup_db() {
  local ver wl hba have want cur
  ver=$(sq -c "SHOW server_version_num") || { SETUP_ERR="cannot log in to the database as ${ADMIN_USER}"; return 1; }
  if [ $(( ver / 10000 )) != "${PG_MAJOR}" ]; then SETUP_ERR="server is Postgres $(( ver / 10000 )), the addon says ${PG_MAJOR}"; return 1; fi
  wl=$(sq -c "SELECT current_setting('wal_level') || ' ' || current_setting('max_wal_senders') || ' ' || current_setting('max_replication_slots') || ' ' || current_setting('full_page_writes')") || { SETUP_ERR="cannot read WAL settings"; return 1; }
  set -- ${wl}
  case "$1" in replica|logical) ;; *) SETUP_ERR="wal_level is $1; point-in-time recovery needs replica"; return 1 ;; esac
  if [ "$2" -lt 2 ] || [ "$3" -lt 1 ]; then SETUP_ERR="max_wal_senders=$2 / max_replication_slots=$3 are too low (need 2 / 1)"; return 1; fi
  if [ "$4" != "on" ]; then SETUP_ERR="full_page_writes is off"; return 1; fi

  sq -v pw="$(pw)" >/dev/null <<'SQL' || { SETUP_ERR="cannot create the kuso_pitr role"; return 1; }
SELECT 'CREATE ROLE kuso_pitr' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kuso_pitr') \gexec
ALTER ROLE kuso_pitr WITH LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS PASSWORD :'pw';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_switch_wal() TO kuso_pitr;
SQL
  # Superuser COPY TO PROGRAM is the only remote way to edit pg_hba.conf,
  # and the stock file has no remote replication rule.
  want=$(hba_line)
  have=$(sq -c "SELECT count(*) FROM pg_hba_file_rules WHERE '${ROLE}' = ANY(user_name) AND 'replication' = ANY(database) AND type = '${want%% *}' AND auth_method = 'scram-sha-256' AND error IS NULL") || { SETUP_ERR="cannot read pg_hba rules"; return 1; }
  if [ "${have}" = "0" ] && [ -n "${SETTINGS_BY_OPERATOR:-}" ]; then SETUP_WAIT="waiting for the CloudNativePG operator to allow the replication role"; return 1; fi
  if [ "${have}" = "0" ]; then
    hba=$(sq -c "SHOW hba_file") || { SETUP_ERR="cannot read hba_file"; return 1; }
    case "${hba}" in *[!A-Za-z0-9/._-]*) SETUP_ERR="unexpected hba_file path"; return 1 ;; esac
    sq -c "COPY (SELECT '${want}') TO PROGRAM 'f=${hba}; l=\$(cat); cp -p \"\$f\" \"\$f.kuso\" && grep -v \"# kuso-pitr\$\" \"\$f\" > \"\$f.kuso\" && printf \"%s\\n\" \"\$l\" >> \"\$f.kuso\" && sync && mv -f \"\$f.kuso\" \"\$f\"'" >/dev/null || { SETUP_ERR="cannot add the pg_hba rule for ${ROLE}"; return 1; }
  fi
  cur=$(sq -c "SHOW max_slot_wal_keep_size") || { SETUP_ERR="cannot read max_slot_wal_keep_size"; return 1; }
  # The cap applies to every slot, the user's own included, so a value
  # already set stays. The role's comment records the one kuso wrote; only
  # that one is ever reset.
  if [ "${cur}" = "-1" ] && [ -n "${SETTINGS_BY_OPERATOR:-}" ]; then SETUP_WAIT="waiting for the CloudNativePG operator to cap the WAL kept for the slot"; return 1; fi
  if [ "${cur}" = "-1" ]; then
    sq -c "COMMENT ON ROLE ${ROLE} IS 'kuso max_slot_wal_keep_size=${SLOT_KEEP_MB}MB'" >/dev/null || { SETUP_ERR="cannot bound the WAL kept for the slot"; return 1; }
    sq -c "ALTER SYSTEM SET max_slot_wal_keep_size = '${SLOT_KEEP_MB}MB'" >/dev/null || { SETUP_ERR="cannot bound the WAL kept for the slot"; return 1; }
  fi
  sq -c "SELECT pg_reload_conf()" >/dev/null || { SETUP_ERR="cannot reload the configuration"; return 1; }
  return 0
}

ident() { # sets CUR_SYSID CUR_TLI
  local out
  out=$(PGPASSWORD="$(pw)" timeout 30 "${PGBIN}/psql" "$(conn "${ROLE}") replication=true" -X -tAq -c "IDENTIFY_SYSTEM" 2>"${WORK}/rq.err") || return 1
  CUR_SYSID=$(printf '%s' "${out}" | cut -d'|' -f1); CUR_TLI=$(printf '%s' "${out}" | cut -d'|' -f2)
  [[ "${CUR_SYSID}" =~ ^[0-9]+$ ]] && [[ "${CUR_TLI}" =~ ^[0-9]+$ ]]
}

# --- generations -------------------------------------------------------

stop_receiver() {
  if [ -n "${RECV_PID}" ]; then kill -INT "${RECV_PID}" 2>/dev/null; wait "${RECV_PID}" 2>/dev/null; RECV_PID=""; fi
}

kill_base() {
  if [ -n "${BASE_PID}" ]; then pkill -P "${BASE_PID}" 2>/dev/null; kill "${BASE_PID}" 2>/dev/null; wait "${BASE_PID}" 2>/dev/null; BASE_PID=""; fi
}

# new_generation REASON: start an independent chain. Everything the old one
# archived stays restorable up to its own watermark.
new_generation() {
  local reason="$1" gen old="${GEN}"
  stop_receiver; kill_base
  GEN=""; PENDING_T=""; PENDING_C=""; READY_T=""; READY_C=""
  SEGSIZE=$(rq -c "SELECT setting FROM pg_settings WHERE name = 'wal_segment_size'") || return 1
  rm -rf "${WAL_DIR:?}"/* "${MARKS:?}"/* "${SEALED:?}"/*
  rq -c "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = '${SLOT}' AND NOT active" >/dev/null || return 1
  rq -c "SELECT pg_create_physical_replication_slot('${SLOT}', true) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '${SLOT}')" >/dev/null || return 1
  sleep 1
  gen="$(date -u +%Y%m%dT%H%M%SZ)-${CUR_SYSID}"
  s3_put_json "{\"version\":1,\"gen\":\"${gen}\",\"sysid\":\"${CUR_SYSID}\",\"timeline\":${CUR_TLI},\"segSize\":${SEGSIZE},\"pgMajor\":${PG_MAJOR},\"addonUID\":\"${OWNER_UID:-}\",\"startedAt\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"reason\":\"$(esc "${reason}")\"}" "${PITR_PREFIX}/${gen}/gen.json" || return 1
  s3_put_json "{\"version\":1,\"gen\":\"${gen}\",\"sysid\":\"${CUR_SYSID}\",\"timeline\":${CUR_TLI},\"addonUID\":\"${OWNER_UID:-}\"}" "${PITR_PREFIX}/current.json" || return 1
  GEN="${gen}"; SYSID="${CUR_SYSID}"; TLI="${CUR_TLI}"
  LAST_SEG=""; LAST_MARK=""; HAVE_BASE=0; BASE_OK_AT=0; BASE_TRY_AT=0; BASE_ERR=""; MARK_AT=0; IDLE_SNAP=""
  if [ -n "${old}" ] || [ "${reason}" != "enabled" ]; then GAP_NOTE="$(date -u +%Y-%m-%dT%H:%M:%SZ) ${reason}"; fi
  log "new archive generation ${gen}: ${reason}"
}

# contiguous_end FIRST < sorted segment names: last one reachable from
# FIRST without a hole, "" when FIRST is missing. HOLE = first missing one.
contiguous_end() {
  local want="$1" end="" name
  HOLE=""
  while read -r name; do
    if [[ "${name}" < "${want}" ]]; then continue; fi
    if [ "${name}" != "${want}" ]; then HOLE="${want}"; break; fi
    end="${name}"; next_seg "${name}" "${SEGSIZE}"; want="${NEXT}"
  done
  if [ -z "${end}" ] && [ -z "${HOLE}" ]; then HOLE="${want}"; fi
  CHAIN_END="${end}"
}

remote_segs() { # GEN -> sorted segment names; fails when the listing fails
  local keys
  keys=$(s3_keys "${PITR_PREFIX}/$1/wal/") || return 1
  printf '%s\n' "${keys}" | sed -n 's|.*/wal/\([0-9A-F]\{24\}\)$|\1|p' | sort
}

remote_bases() { # GEN -> sorted stamps of complete base backups
  local keys
  keys=$(s3_keys "${PITR_PREFIX}/$1/base/") || return 1
  printf '%s\n' "${keys}" | sed -n 's|.*/base/\([0-9]\{8\}T[0-9]\{6\}Z\)\.json$|\1|p' | sort
}

# check_store: 0 the generation's own bucket (or none open yet), 1 the
# settings are changing under us. A different bucket has none of this
# archive, so the generation is closed and the next step opens one there.
check_store() {
  local now="${S3_ENDPOINT}|${BUCKET}"
  load_s3 || return 1
  # The mounted files are read one by one; a half-updated pair is not a move.
  if [ "${S3_ENDPOINT}|${BUCKET}" != "${now}" ]; then return 1; fi
  if [ "${now}" = "${STORE}" ]; then return 0; fi
  if [ -n "${GEN}" ]; then
    log "backup storage changed; starting a new archive there"
    stop_receiver; kill_base
    GEN=""; PENDING_T=""; PENDING_C=""; READY_T=""; READY_C=""
    LAST_SEG=""; LAST_MARK=""; HAVE_BASE=0; BASE_OK_AT=0; BASE_TRY_AT=0; BASE_ERR=""; MARK_AT=0; IDLE_SNAP=""
    MOVED=1
  fi
  STORE="${now}"
}

# resume_generation: pick up the generation in current.json if it is this
# addon's, this database system's, and its archived chain has no hole.
resume_generation() {
  local st gen segs bases first newest want marked
  s3_get "${PITR_PREFIX}/current.json" "${WORK}/current.json"; st=$?
  if [ ${st} = 1 ]; then return 1; fi
  if [ ${st} = 2 ]; then
    if [ "${MOVED}" = 1 ]; then new_generation "the backup bucket changed" || return 1; MOVED=0; return 0; fi
    new_generation "enabled"; return
  fi
  MOVED=0
  gen=$(jstr "${WORK}/current.json" gen)
  if [ "$(jstr "${WORK}/current.json" addonUID)" != "${OWNER_UID:-}" ]; then new_generation "enabled"; return; fi
  if [ "$(jstr "${WORK}/current.json" sysid)" != "${CUR_SYSID}" ]; then new_generation "the database was re-created (system identifier changed)"; return; fi
  if [ "$(jnum "${WORK}/current.json" timeline)" != "${CUR_TLI}" ]; then new_generation "the database is on a new timeline"; return; fi
  segs=$(remote_segs "${gen}") || return 1
  bases=$(remote_bases "${gen}") || return 1
  first=$(printf '%s\n' "${segs}" | head -1); newest=$(printf '%s\n' "${bases}" | tail -1)
  GEN="${gen}"; SYSID="${CUR_SYSID}"; TLI="${CUR_TLI}"; LAST_SEG=""
  if [ -n "${first}" ]; then
    contiguous_end "${first}" <<< "${segs}"
    LAST_SEG="${CHAIN_END}"
    if [ -n "${HOLE}" ] && [ ! -f "${WAL_DIR}/${HOLE}" ]; then
      still_missing "${gen}" "${HOLE}" || { GEN=""; return 1; }
      mark_broken "${gen}" "${HOLE}" || return 1; new_generation "archived segment ${HOLE} is missing"; return
    fi
  elif [ -n "${newest}" ]; then
    want=$(base_start "${gen}" "${newest}") || { GEN=""; return 1; }
    still_missing "${gen}" "${want}" || { GEN=""; return 1; }
    mark_broken "${gen}" "${want}" || return 1
    new_generation "the archived WAL is gone"; return
  fi
  if [ -n "${newest}" ]; then
    HAVE_BASE=1
    BASE_OK_AT=$(date -u -d "$(stamp_iso "${newest}")" +%s 2>/dev/null) || BASE_OK_AT=0
  fi
  s3_get "${PITR_PREFIX}/${gen}/watermark.json" "${WORK}/wm.json"; st=$?
  if [ ${st} = 1 ]; then GEN=""; return 1; fi
  if [ ${st} = 0 ]; then
    LAST_MARK=$(jstr "${WORK}/wm.json" time)
    # The end of the chain is no hole in the listing, but the mark says it was
    # there. Broken, and not merely "lost before it was archived": what the
    # window's end promises can't be restored.
    marked=$(jstr "${WORK}/wm.json" wal)
    if is_seg "${marked}" && [ -n "${LAST_SEG}" ] && [[ "${marked}" > "${LAST_SEG}" ]]; then
      next_seg "${LAST_SEG}" "${SEGSIZE}"; want="${NEXT}"
      if [ ! -f "${WAL_DIR}/${want}" ]; then
        still_missing "${gen}" "${want}" || { GEN=""; return 1; }
        mark_broken "${gen}" "${want}" || return 1
        new_generation "archived segment ${want} is missing"; return
      fi
    fi
  fi
  log "resuming archive generation ${gen} (last segment ${LAST_SEG:-none})"
}

stamp_iso() { echo "${1:0:4}-${1:4:2}-${1:6:2} ${1:9:2}:${1:11:2}:${1:13:2}"; }

# still_missing: 0 yes, 1 it is there after all, 2 unknown. Asked before any
# archived data is declared gone.
still_missing() {
  local k
  sleep 5
  k=$(s3_keys "${PITR_PREFIX}/$1/wal/$2") || return 2
  [ -z "${k}" ]
}

mark_broken() { # GEN SEGMENT
  if [ -z "$2" ]; then return 1; fi
  log "generation $1 is missing archived segment $2"
  s3_put_json "{\"version\":1,\"missing\":\"$2\",\"at\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}" "${PITR_PREFIX}/$1/broken.json"
}

# --- streaming and upload ----------------------------------------------

ensure_receiver() {
  local row n
  if [ -n "${RECV_PID}" ] && kill -0 "${RECV_PID}" 2>/dev/null; then
    # A full spool must not fill the node's disk; the slot holds the rest
    # on the database volume, bounded by max_slot_wal_keep_size.
    n=$(ls -1 "${WAL_DIR}" | wc -l)
    if [ $(( $(date +%s) - RECV_AT )) -gt 30 ]; then RECV_FAILS=0; fi
    if [ "${n}" -gt "${SPOOL_MAX_SEGS}" ]; then log "spool is full; pausing the stream until uploads catch up"; stop_receiver; fi
    return 0
  fi
  if [ -n "${RECV_PID}" ]; then
    wait "${RECV_PID}"; RECV_PID=""; RECV_FAILS=$(( RECV_FAILS + 1 ))
    tail -3 "${WORK}/recv.log" >&2
    if grep -qE "has already been removed|can no longer (be )?(get|access)|has been invalidated|invalidated" "${WORK}/recv.log"; then
      upload_pending; case $? in 1) return 1 ;; 2) return 0 ;; esac
      new_generation "the database no longer has the next WAL segment"
      return
    fi
  fi
  if [ "$(ls -1 "${WAL_DIR}" | wc -l)" -gt "${SPOOL_MAX_SEGS}" ]; then return 0; fi
  row=$(rq -c "SELECT coalesce(wal_status, 'none') FROM pg_replication_slots WHERE slot_name = '${SLOT}'") || return 1
  case "${row}" in
    "")
      rq -c "SELECT pg_create_physical_replication_slot('${SLOT}', true)" >/dev/null || return 1 ;;
    lost)
      upload_pending; case $? in 1) return 1 ;; 2) return 0 ;; esac
      new_generation "the replication slot was invalidated (max_slot_wal_keep_size exceeded while archiving was down)"
      return ;;
  esac
  # A kill while pg_receivewal was padding a new file leaves a .partial it
  # refuses forever. Nothing was received into it, so the slot still holds
  # that segment whole.
  for row in "${WAL_DIR}"/*.partial; do
    [ -f "${row}" ] || continue
    n=$(wc -c < "${row}" | tr -d ' ')
    if [ "${n}" != 0 ] && [ "${n}" != "${SEGSIZE}" ]; then log "dropping half-created $(basename "${row}")"; rm -f "${row}"; fi
  done
  PGPASSWORD="$(pw)" "${PGBIN}/pg_receivewal" -d "$(conn "${ROLE}")" -D "${WAL_DIR}" --slot="${SLOT}" --synchronous --no-loop --status-interval=10 >"${WORK}/recv.log" 2>&1 &
  RECV_PID=$!; RECV_AT=$(date +%s)
}

seal_segment() { # SRC NAME DEST
  local mark="-" sha m
  gzip -1 -c "$1" > "${WORK}/seg.gz" || return 1
  sha=$(sha_of "${WORK}/seg.gz")
  if [ -f "${MARKS}/$2" ]; then mark=$(cat "${MARKS}/$2"); fi
  m=$(mac "kuso-pitr-wal:${GEN}:$2:${sha}:${mark}") || return 1
  { printf 'KUSOWAL1 %s %s %s\n' "${sha}" "${m}" "${mark}" && openssl enc "${ENC_ARGS[@]}" -salt -pass "file:${KEY_FILE}" -in "${WORK}/seg.gz"; } > "$3" || return 1
  rm -f "${WORK}/seg.gz"
}

# same_as_archived NAME: 0 identical, 2 different, 1 unknown. A re-streamed
# segment (crash between upload and delete) must match what is stored.
same_as_archived() {
  s3_get "${PITR_PREFIX}/${GEN}/wal/$1" "${WORK}/old.obj" || return 1
  open_object "${WORK}/old.obj" "$1" "${GEN}" "${WORK}/old.seg" || return 1
  cmp -s "${WORK}/old.seg" "${WAL_DIR}/$1"; local st=$?
  rm -f "${WORK}/old.obj" "${WORK}/old.seg"
  case ${st} in 0) return 0 ;; 1) return 2 ;; *) return 1 ;; esac
}

# upload_pending: seal, upload, verify and only then delete. A segment that
# does not follow the last archived one is a gap, never uploaded over.
upload_pending() {
  local names n want batch=() last
  while :; do
    names=$(ls -1 "${WAL_DIR}" | grep -E '^[0-9A-F]{24}$' | sort | head -16)
    for n in $(ls -1 "${WAL_DIR}" | grep -E '^[0-9A-F]{8}\.history$'); do
      mkdir -p "${WORK}/hist"; rm -f "${WORK}"/hist/*
      seal_segment "${WAL_DIR}/${n}" "${n}" "${WORK}/hist/${n}" && s3_put_dir "${WORK}/hist" "${PITR_PREFIX}/${GEN}/wal" || return 1
      rm -f "${WAL_DIR:?}/${n}"
    done
    if [ -z "${names}" ]; then return 0; fi
    rm -rf "${SEALED:?}"/*; batch=(); last="${LAST_SEG}"
    for n in ${names}; do
      if [ -n "${last}" ]; then
        if [[ ! "${n}" > "${last}" ]]; then
          same_as_archived "${n}"; case $? in
            0) rm -f "${WAL_DIR:?}/${n}" "${MARKS:?}/${n}"; continue ;;
            2) new_generation "segment ${n} differs from the archived one: the database was rolled back" || return 1; return 2 ;;
            *) return 1 ;;
          esac
        fi
        next_seg "${last}" "${SEGSIZE}"; want="${NEXT}"
        if [ "${n}" != "${want}" ]; then
          if [ ${#batch[@]} -gt 0 ]; then break; fi
          new_generation "WAL segment ${want} was lost before it was archived" || return 1
          return 2
        fi
      fi
      if [ "$(wc -c < "${WAL_DIR}/${n}" | tr -d ' ')" != "${SEGSIZE}" ]; then log "segment ${n} has the wrong size"; return 1; fi
      seal_segment "${WAL_DIR}/${n}" "${n}" "${SEALED}/${n}" || return 1
      batch+=("${n}"); last="${n}"
    done
    if [ ${#batch[@]} = 0 ]; then continue; fi
    s3_put_dir "${SEALED}" "${PITR_PREFIX}/${GEN}/wal" || { UPLOAD_ERR="uploading WAL to the backup bucket failed"; return 1; }
    UPLOAD_ERR=""
    LAST_SEG="${last}"
    for n in "${batch[@]}"; do
      if [ -f "${MARKS}/${n}" ]; then READY_C="${n}"; READY_T=$(cat "${MARKS}/${n}"); fi
      rm -f "${WAL_DIR:?}/${n}" "${MARKS:?}/${n}" "${SEALED:?}/${n}"
    done
    beat
    publish_mark || return 1
  done
}

# take_mark: "every commit up to T is in segments <= C". T is read before
# the LSN, so it can only understate.
#
# The open segment is closed only when a transaction that wrote anything
# may have run since the last close. Closing one is itself WAL the server
# follows up on (a standby snapshot, a checkpoint), so closing it every
# minute regardless kept an idle database at a new 16 MB segment a minute,
# all of which a restore has to stage. Idle means the snapshot read just
# before the last close is unchanged and had nothing in flight: then no
# transaction with an xid has finished since, and every commit is in the
# segment that close ended.
take_mark() {
  local out t lsn snap c
  out=$(rq -c "SELECT to_char((clock_timestamp() - interval '${MARK_MARGIN}') AT TIME ZONE 'UTC', '${TIMEFMT}')" -c "SELECT pg_current_wal_insert_lsn()" -c "SELECT pg_current_snapshot()") || return 1
  t=$(printf '%s\n' "${out}" | sed -n 1p); lsn=$(printf '%s\n' "${out}" | sed -n 2p); snap=$(printf '%s\n' "${out}" | sed -n 3p)
  if [ -n "${LAST_MARK}" ] && [[ "${t}" < "${LAST_MARK}" ]]; then
    if [[ "$(date -u -d "$(echo "${t}" | cut -c1-19 | tr T ' ')" +%s)" -lt $(( $(date -u -d "$(echo "${LAST_MARK}" | cut -c1-19 | tr T ' ')" +%s) - 5 )) ]]; then
      new_generation "the database clock moved backwards"
    fi
    return 0
  fi
  if [ -n "${IDLE_SNAP}" ] && [ "${snap}" = "${IDLE_SNAP}" ] && [ "$(lsn_pos "${lsn}")" -ge "${IDLE_POS}" ]; then
    c="${IDLE_SEG}"
    # Closed since by something else (a base backup's end, a VACUUM that
    # filled one): the claim holds for those too, and a base is only
    # restorable once the watermark reaches its end.
    if [[ "${LAST_SEG}" > "${c}" ]]; then c="${LAST_SEG}"; fi
  else
    c=$(seg_of_lsn "${TLI}" "${lsn}" "${SEGSIZE}")
    if [ -n "${LAST_SEG}" ] && [[ "${c}" < "${LAST_SEG}" ]]; then new_generation "the database is behind the archived WAL: it was rolled back"; return; fi
    close_segment || return 1
  fi
  PENDING_T="${t}"; PENDING_C="${c}"
  if [[ "${c}" > "${LAST_SEG}" ]]; then printf '%s' "${t}" > "${MARKS}/${c}"; fi
  MARK_AT=$(date +%s)
}

# close_segment: switch to a new WAL segment, and note what an idle database
# looks like from here.
close_segment() {
  local out snap
  IDLE_SNAP=""
  out=$(rq -c "SELECT pg_current_snapshot()" -c "SELECT pg_walfile_name(pg_switch_wal() - 1)" -c "SELECT pg_current_wal_insert_lsn()") || return 1
  snap=$(printf '%s\n' "${out}" | sed -n 1p)
  IDLE_SEG=$(printf '%s\n' "${out}" | sed -n 2p)
  IDLE_POS=$(lsn_pos "$(printf '%s\n' "${out}" | sed -n 3p)")
  is_seg "${IDLE_SEG}" || return 1
  # xmin:xmax: with no transaction in flight.
  if [[ "${snap}" =~ ^([0-9]+):([0-9]+):$ ]] && [ "${BASH_REMATCH[1]}" = "${BASH_REMATCH[2]}" ]; then IDLE_SNAP="${snap}"; fi
}

# publish_mark: move the watermark once everything up to it is uploaded.
publish_mark() {
  # A mark at or before the last uploaded segment is complete as well: an
  # idle database closes no new segment, but its watermark still moves.
  if [ -n "${PENDING_C:-}" ] && [ -n "${LAST_SEG}" ] && [[ ! "${PENDING_C}" > "${LAST_SEG}" ]]; then READY_T="${PENDING_T}"; READY_C="${PENDING_C}"; PENDING_C=""; PENDING_T=""; fi
  if [ -z "${READY_C:-}" ]; then return 0; fi
  s3_put_json "{\"version\":1,\"time\":\"${READY_T}\",\"wal\":\"${READY_C}\",\"sysid\":\"${SYSID}\",\"timeline\":${TLI},\"mac\":\"$(mac "kuso-pitr-mark:${GEN}:${READY_T}:${READY_C}")\"}" "${PITR_PREFIX}/${GEN}/watermark.json" || return 1
  LAST_MARK="${READY_T}"; READY_C=""; READY_T=""
}

# --- base backups ------------------------------------------------------

base_start() { # GEN STAMP -> startWAL
  s3_get "${PITR_PREFIX}/$1/base/$2.json" "${WORK}/bs.json" || return 1
  jstr "${WORK}/bs.json" startWAL
}

# base_backup runs in the background: WAL keeps flowing while it copies.
# Streamed straight to the bucket, so no scratch space is needed.
base_backup() {
  local stamp dir key t0 t1 sha bytes remote slsn elsn swal ewal m ck="$1"
  stamp=$(date -u +%Y%m%dT%H%M%SZ); dir="${WORK}/base"; key="${PITR_PREFIX}/${GEN}/base/${stamp}"
  rm -rf "${dir}"; mkdir -p "${dir}"; mkfifo "${dir}/f1" "${dir}/f2" "${dir}/f3"
  t0=$(rq -c "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', '${TIMEFMT}')") || return 1
  (sha256sum < "${dir}/f1" | cut -d' ' -f1 > "${dir}/sha") & local p1=$!
  (wc -c < "${dir}/f2" | tr -d ' ' > "${dir}/bytes") & local p2=$!
  # The manifest is the stream's last member and names the WAL range.
  (tar -x -O -f - backup_manifest > "${dir}/manifest" 2>/dev/null; cat > /dev/null) < "${dir}/f3" & local p3=$!
  PGPASSWORD="$(pw)" "${PGBIN}/pg_basebackup" -d "$(conn "${ROLE}")" -D - -Ft -X none -c "${ck}" --manifest-checksums=SHA256 -l "kuso-pitr ${stamp}" 2>"${dir}/err" \
    | tee "${dir}/f3" | gzip -1 | tee "${dir}/f1" \
    | openssl enc "${ENC_ARGS[@]}" -salt -pass "file:${KEY_FILE}" | tee "${dir}/f2" \
    | S3_TIMEOUT=86400 rc rcat --s3-no-check-bucket --s3-chunk-size 32M --s3-upload-concurrency 2 "bk:${BUCKET}/${key}.tar.gz.enc" 2>"${dir}/rclone.err"
  local st=("${PIPESTATUS[@]}")
  wait "${p1}" "${p2}" "${p3}"
  if [ "${st[*]}" != "0 0 0 0 0 0 0" ]; then echo "base backup failed (exit ${st[*]}): $(grep -iE 'error|fatal' "${dir}/err" "${dir}/rclone.err" | tail -1)" > "${dir}/fail"; return 1; fi
  slsn=$(grep -o '"Start-LSN": "[0-9A-F/]*"' "${dir}/manifest" | tail -1 | cut -d'"' -f4)
  elsn=$(grep -o '"End-LSN": "[0-9A-F/]*"' "${dir}/manifest" | tail -1 | cut -d'"' -f4)
  if [ -z "${slsn}" ] || [ -z "${elsn}" ]; then echo "base backup reported no WAL range" > "${dir}/fail"; return 1; fi
  t1=$(rq -c "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', '${TIMEFMT}')") || { echo "the database went away" > "${dir}/fail"; return 1; }
  swal=$(seg_containing "${TLI}" "${slsn}" "${SEGSIZE}"); ewal=$(seg_of_lsn "${TLI}" "${elsn}" "${SEGSIZE}")
  sha=$(cat "${dir}/sha"); bytes=$(cat "${dir}/bytes")
  remote=$(rc lsf --format s "bk:${BUCKET}/${PITR_PREFIX}/${GEN}/base/" --include "/${stamp}.tar.gz.enc") || return 1
  if [ -z "${bytes}" ] || [ "${remote}" != "${bytes}" ]; then echo "base backup upload is ${remote:-missing} bytes, sent ${bytes}" > "${dir}/fail"; return 1; fi
  m=$(mac "kuso-pitr-base:${GEN}:${stamp}:${sha}:${swal}:${ewal}:${t1}:${SYSID}") || return 1
  WORK="${dir}" s3_put_json "{\"version\":1,\"gen\":\"${GEN}\",\"stamp\":\"${stamp}\",\"sysid\":\"${SYSID}\",\"pgMajor\":${PG_MAJOR},\"timeline\":${TLI},\"segSize\":${SEGSIZE},\"startLSN\":\"${slsn}\",\"startWAL\":\"${swal}\",\"stopLSN\":\"${elsn}\",\"stopWAL\":\"${ewal}\",\"startTime\":\"${t0}\",\"stopTime\":\"${t1}\",\"bytes\":${bytes},\"sha256\":\"${sha}\",\"mac\":\"${m}\"}" "${key}.json" || { echo "base backup metadata upload failed" > "${dir}/fail"; return 1; }
  return 0
}

step_base() {
  local now st; now=$(date +%s)
  if [ -n "${BASE_PID}" ]; then
    if kill -0 "${BASE_PID}" 2>/dev/null; then return; fi
    wait "${BASE_PID}"; st=$?; BASE_PID=""
    if [ ${st} = 0 ]; then
      BASE_OK_AT=$(date +%s); HAVE_BASE=1; BASE_ERR=""; PUB_AT=0; log "base backup stored"
      prune || log "prune skipped"
    else
      BASE_ERR=$(cat "${WORK}/base/fail" 2>/dev/null || echo "base backup failed"); log "${BASE_ERR}"
    fi
    return
  fi
  if [ $(( now - BASE_OK_AT )) -lt "${BASE_EVERY}" ] || [ $(( now - BASE_TRY_AT )) -lt "${BASE_RETRY}" ]; then return; fi
  # The stream must be running first, so the WAL a base needs is captured.
  if ! { [ -n "${RECV_PID}" ] && kill -0 "${RECV_PID}" 2>/dev/null; }; then return; fi
  if [ "$(rq -c "SELECT active FROM pg_replication_slots WHERE slot_name = '${SLOT}'")" != "t" ]; then return; fi
  BASE_TRY_AT=${now}
  local ck=spread; if [ "${HAVE_BASE}" = 0 ]; then ck=fast; fi
  log "taking a base backup"
  base_backup "${ck}" &
  BASE_PID=$!
}

# --- retention and audit -----------------------------------------------

rm_keys() { # stdin: full keys
  cat > "${WORK}/rm.list"
  if [ ! -s "${WORK}/rm.list" ]; then return 0; fi
  rc delete --s3-no-check-bucket --files-from-raw "${WORK}/rm.list" "bk:${BUCKET}"
}

owned_gen() { # predecessor generations (a deleted same-name addon) are not ours
  local s="${1:0:8}${1:9:6}"
  if [ -z "${OWNER_SINCE:-}" ] || [[ ! "${s}" < "${OWNER_SINCE}" ]]; then return 0; fi
  s3_get "${PROJECT}/${ADDON}/.kuso-owner.json" "${WORK}/owner.json" || return 1
  grep -qF "\"addonUID\":\"${OWNER_UID:-none}\"" "${WORK}/owner.json"
}

all_gens() {
  local keys
  keys=$(s3_keys "${PITR_PREFIX}/") || return 1
  printf '%s\n' "${keys}" | sed -n "s|^${PITR_PREFIX}/\([0-9]\{8\}T[0-9]\{6\}Z-[0-9]*\)/.*|\1|p" | sort -u
}

# prune: keep the newest base that ended before the cutoff (it covers the
# cutoff itself), drop older bases and the WAL only they needed. A whole
# closed generation goes once its watermark is past the cutoff.
prune() {
  if [ "${RETENTION_DAYS:-0}" -le 0 ]; then return 0; fi
  local cutoff bases b keep="" start gens g wm keys segs stale
  cutoff="$(date -u -d "@$(( $(date +%s) - RETENTION_DAYS * 86400 ))" +%Y-%m-%dT%H:%M:%S.000000Z)" || return 1
  bases=$(remote_bases "${GEN}") || return 1
  for b in ${bases}; do
    s3_get "${PITR_PREFIX}/${GEN}/base/${b}.json" "${WORK}/pb.json" || return 1
    if [[ "$(jstr "${WORK}/pb.json" stopTime)" < "${cutoff}" ]]; then keep="${b}"; start=$(jstr "${WORK}/pb.json" startWAL); fi
  done
  if [ -n "${keep}" ] && is_seg "${start}"; then
    for b in ${bases}; do
      if [[ "${b}" < "${keep}" ]]; then
        printf '%s\n' "${PITR_PREFIX}/${GEN}/base/${b}.json" | rm_keys || return 1
        printf '%s\n' "${PITR_PREFIX}/${GEN}/base/${b}.tar.gz.enc" | rm_keys || return 1
        log "pruned base ${b}"
      fi
    done
    segs=$(remote_segs "${GEN}") || return 1
    printf '%s\n' "${segs}" | segs_before "${start}" | sed "s|^|${PITR_PREFIX}/${GEN}/wal/|" | rm_keys || return 1
  fi
  # Base data without metadata: the upload or a prune died in between, and
  # nothing can restore it. Two days is past any upload still running.
  stale="$(date -u -d "@$(( $(date +%s) - 172800 ))" +%Y%m%dT%H%M%SZ)" || return 1
  keys=$(s3_keys "${PITR_PREFIX}/${GEN}/base/") || return 1
  for b in $(printf '%s\n' "${keys}" | sed -n 's|.*/base/\([0-9]\{8\}T[0-9]\{6\}Z\)\.tar\.gz\.enc$|\1|p'); do
    if [[ "${b}" < "${stale}" ]] && ! printf '%s\n' "${keys}" | grep -qxF "${PITR_PREFIX}/${GEN}/base/${b}.json"; then
      printf '%s\n' "${PITR_PREFIX}/${GEN}/base/${b}.tar.gz.enc" | rm_keys || return 1
      log "pruned base data without metadata ${b}"
    fi
  done
  gens=$(all_gens) || return 1
  for g in ${gens}; do
    if [ "${g}" = "${GEN}" ] || [ -z "${GEN}" ]; then continue; fi
    owned_gen "${g}" || continue
    s3_get "${PITR_PREFIX}/${g}/watermark.json" "${WORK}/pw.json"
    case $? in
      0) wm=$(jstr "${WORK}/pw.json" time) ;;
      2) wm="${g:0:4}-${g:4:2}-${g:6:2}T${g:9:2}:${g:11:2}:${g:13:2}.000000Z" ;;
      *) return 1 ;;
    esac
    if [ -n "${wm}" ] && [[ "${wm}" < "${cutoff}" ]]; then
      keys=$(s3_keys "${PITR_PREFIX}/${g}/") || return 1
      printf '%s\n' "${keys}" | grep . | rm_keys || return 1
      log "pruned generation ${g}"
    fi
  done
}

# audit: every base's chain must still be whole in the bucket. A hole in
# the live chain starts a new generation (and so a new base) at once.
audit() {
  local gens g segs bases first end
  gens=$(all_gens) || return 1
  for g in ${gens}; do
    owned_gen "${g}" || continue
    bases=$(remote_bases "${g}") || return 1
    if [ -z "${bases}" ]; then continue; fi
    first=$(base_start "${g}" "$(printf '%s\n' "${bases}" | head -1)") || return 1
    if ! is_seg "${first}"; then continue; fi
    segs=$(remote_segs "${g}") || return 1
    if [ "${g}" = "${GEN}" ]; then end="${LAST_SEG}"; else
      s3_get "${PITR_PREFIX}/${g}/watermark.json" "${WORK}/aw.json"
      case $? in 0) end=$(jstr "${WORK}/aw.json" wal) ;; 2) continue ;; *) return 1 ;; esac
    fi
    if [ -z "${end}" ]; then continue; fi
    contiguous_end "${first}" <<< "${segs}"
    if [ -z "${CHAIN_END}" ] || [[ "${CHAIN_END}" < "${end}" ]]; then
      still_missing "${g}" "${HOLE:-${first}}"; case $? in 1) continue ;; 2) return 1 ;; esac
      mark_broken "${g}" "${HOLE:-${first}}" || return 1
      if [ "${g}" = "${GEN}" ]; then new_generation "archived segment ${HOLE:-${first}} is missing from the bucket" || return 1; fi
    fi
  done
  AUDIT_AT=$(date +%s)
}

# --- main loop ---------------------------------------------------------

shutdown() {
  log "stopping"
  trap '' TERM INT
  kill_base
  if [ -n "${RECV_PID}" ]; then stop_receiver; fi
  if [ -n "${GEN}" ]; then upload_pending >/dev/null 2>&1; fi
  exit 0
}
trap shutdown TERM INT

step() {
  if [ -z "${PGBIN}" ]; then set_state failed "this backup image has no Postgres ${PG_MAJOR} tools"; return; fi
  if ! load_s3; then set_state failed "backup storage is not configured"; return; fi
  if ! check_store; then set_state waiting "backup storage settings are changing"; return; fi
  if [ ! -s "${KEY_FILE}" ]; then set_state failed "the backup encryption key is missing"; return; fi
  if ! nc -z -w3 "${POSTGRES_HOST}" 5432 2>/dev/null; then set_state waiting "the database is not reachable"; return; fi
  # A failed login re-runs setup: the data directory may have been
  # re-created, or a password rotated.
  if [ "${SETUP_OK}" = 0 ] || [ $(( $(date +%s) - SETUP_AT )) -gt 3600 ]; then
    SETUP_ERR=""; SETUP_WAIT=""
    if ! setup_db; then SETUP_OK=0; if [ -n "${SETUP_WAIT}" ]; then set_state waiting "${SETUP_WAIT}"; return; fi; set_state failed "${SETUP_ERR:-database setup failed}"; return; fi
    SETUP_OK=1; SETUP_AT=$(date +%s)
  fi
  if ! ident; then SETUP_OK=0; set_state waiting "cannot open a replication connection: $(tail -1 "${WORK}/rq.err")"; return; fi
  if [ -z "${SEGSIZE}" ]; then
    SEGSIZE=$(rq -c "SELECT setting FROM pg_settings WHERE name = 'wal_segment_size'") || { SEGSIZE=""; set_state waiting "cannot read wal_segment_size"; return; }
  fi
  if [ -n "${GEN}" ] && [ "${CUR_SYSID}" != "${SYSID}" ]; then new_generation "the database was re-created (system identifier changed)" || { set_state failed "could not start a new archive"; return; }
  elif [ -n "${GEN}" ] && [ "${CUR_TLI}" != "${TLI}" ]; then new_generation "the database is on a new timeline" || { set_state failed "could not start a new archive"; return; }
  elif [ -z "${GEN}" ]; then resume_generation || { GEN=""; set_state failed "cannot read or start the archive in the backup bucket"; return; }; fi
  if [ -z "${GEN}" ]; then return; fi
  if ! ensure_receiver; then set_state failed "cannot stream WAL: $(tail -1 "${WORK}/rq.err")"; return; fi
  upload_pending; case $? in
    1) set_state failed "${UPLOAD_ERR:-archiving was interrupted}"; return ;;
    2) return ;;
  esac
  if [ $(( $(date +%s) - MARK_AT )) -ge "${MARK_EVERY}" ]; then take_mark || { set_state waiting "cannot query the database"; return; }; fi
  publish_mark || { set_state failed "writing to the backup bucket failed"; return; }
  step_base
  if [ $(( $(date +%s) - AUDIT_AT )) -gt 86400 ]; then audit || log "audit skipped: the bucket could not be listed"; fi
  if [ "${RECV_FAILS}" -ge 12 ]; then set_state failed "cannot stream WAL: $(grep -i error "${WORK}/recv.log" | head -1)"
  elif [ "${HAVE_BASE}" = 0 ]; then
    if [ -n "${BASE_ERR}" ]; then set_state failed "${BASE_ERR}"
    elif [ -n "${GAP_NOTE}" ]; then set_state gap "taking a new base backup after a gap: ${GAP_NOTE}"
    else set_state starting "taking the first base backup"; fi
  elif [ -n "${BASE_ERR}" ]; then set_state archiving "last base backup failed: ${BASE_ERR}"
  else set_state archiving ""; fi
}

UPLOAD_ERR=""
while :; do
  beat
  step
  if load_s3 && check_store; then publish; fi
  sleep "${TICK}" & wait $!
done
