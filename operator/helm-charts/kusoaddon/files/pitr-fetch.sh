# shellcheck shell=bash
# First restore init container (kuso-backup image): fill an empty data
# directory with the base backup and exactly the verified WAL needed to
# reach TARGET. Re-run at any point it starts over; once the restore is
# done it does nothing, for good.
set -uo pipefail
. "${LIB:-/scripts/pitr-lib.sh}"

DATA="${DATA:-/var/lib/postgresql/data}"
PGDATA="${PGDATA:-${DATA}/pgdata}"
RST="${DATA}/.kuso-restore"
WORK="${WORK:-/tmp/pitr}"
TERMLOG="${TERMLOG:-/dev/termination-log}"
FINISHED="${FINISHED:-/scripts/finished}"
export HOME="${WORK}" LC_ALL=C
rm -rf "${WORK:?}"; mkdir -p "${WORK}"

say() { log "$*"; printf '%s' "$*" | cut -c1-2000 > "${TERMLOG}" 2>/dev/null || true; }
die() { printf '%s\n' "$*" > "${RST}/error" 2>/dev/null; say "restore failed: $*"; exit 1; }

if [ -f "${RST}/done.json" ]; then log "already restored"; exit 0; fi
# The restored volume is gone and this one replaced it. Its past is not
# coming back by itself: the database starts empty, as any addon's would.
if [ -f "${FINISHED}" ] && [ ! -e "${RST}/in-progress" ]; then log "the restore finished on another volume; nothing to do"; exit 0; fi

if [ "${ONLY_IF_REPLAY_TO_END:-}" = "1" ] && [ ! -f "${RST}/replay-to-end" ]; then die "the first recovery pass did not finish"; fi

if [ -d "${PGDATA}" ] && [ -n "$(ls -A "${PGDATA}" 2>/dev/null)" ]; then
  if [ "$(cat "${RST}/in-progress" 2>/dev/null)" != "${RESTORE_ID}" ]; then
    echo "${PGDATA} is not empty and this restore did not create it; refusing to touch it" >&2
    say "restore refused: ${PGDATA} is not empty"; exit 1
  fi
fi
mkdir -p "${RST}" || { say "restore failed: cannot write to the data volume"; exit 1; }
if [ -f "${RST}/in-progress" ] && [ "$(cat "${RST}/in-progress")" != "${RESTORE_ID}" ]; then die "another restore started in this volume"; fi
printf '%s' "${RESTORE_ID}" > "${RST}/in-progress" && sync || die "cannot write to the data volume"
# A failure that would repeat stops re-downloading after a few tries.
tries=$(cat "${RST}/tries" 2>/dev/null || echo 0)
if [ "${tries}" -ge 5 ]; then say "restore failed: $(cat "${RST}/error" 2>/dev/null) (gave up after ${tries} tries; delete this addon and restore again)"; exit 1; fi
echo $(( tries + 1 )) > "${RST}/tries"
rm -rf "${PGDATA:?}"
# The second pass replays exactly what the first one proved holds nothing
# past TARGET: the archive has grown since. A first pass starts over.
CAP=""
if [ "${ONLY_IF_REPLAY_TO_END:-}" = "1" ]; then
  CAP=$(cat "${RST}/first-end" 2>/dev/null)
  is_seg "${CAP}" || die "the first recovery pass left no end"
else
  rm -f "${RST}/replay-to-end" "${RST}/first-end"
fi
rm -rf "${RST}/wal" "${RST}/fetched" "${RST}/dl" "${RST}/recovery.log" "${RST}/recovered" "${RST}/started"
mkdir -p "${PGDATA}" "${RST}/wal" "${RST}/dl" || die "cannot write to the data volume"
chmod 700 "${PGDATA}"

load_s3 || die "the backup storage Secret is missing or incomplete"
[ -s "${KEY_FILE}" ] || die "the source addon's backup key is missing"
G="${PITR_PREFIX}/${GEN}"

# A fresh pod has no network until its NetworkPolicy syncs.
i=0
until s3_keys "${G}/base/${BASE}" > "${WORK}/probe" 2>"${WORK}/probe.err"; do
  i=$(( i + 1 ))
  if [ ${i} -ge 45 ]; then die "cannot reach the backup bucket: $(tail -1 "${WORK}/probe.err")"; fi
  sleep 2
done

s3_get "${G}/base/${BASE}.json" "${WORK}/base.json" || die "base backup ${BASE} is not in the bucket"
SHA=$(jstr "${WORK}/base.json" sha256); SWAL=$(jstr "${WORK}/base.json" startWAL); EWAL=$(jstr "${WORK}/base.json" stopWAL)
STOP=$(jstr "${WORK}/base.json" stopTime); SYS=$(jstr "${WORK}/base.json" sysid); SEGSIZE=$(jnum "${WORK}/base.json" segSize)
if [ "$(jnum "${WORK}/base.json" pgMajor)" != "${PG_MAJOR}" ]; then die "base backup is Postgres $(jnum "${WORK}/base.json" pgMajor), this addon is ${PG_MAJOR}"; fi
if [ "$(jstr "${WORK}/base.json" mac)" != "$(mac "kuso-pitr-base:${GEN}:${BASE}:${SHA}:${SWAL}:${EWAL}:${STOP}:${SYS}")" ]; then die "base backup metadata signature MISMATCH"; fi
is_seg "${SWAL}" && is_seg "${EWAL}" || die "base backup metadata is malformed"
[[ "${SEGSIZE}" =~ ^[1-9][0-9]{5,9}$ ]] || die "base backup metadata has no valid WAL segment size"
if [[ "${TARGET}" < "${STOP}" ]]; then die "target ${TARGET} is before this base backup ended (${STOP})"; fi

log "fetching base backup ${BASE}"
mkfifo "${WORK}/f1"
(sha256sum < "${WORK}/f1" | cut -d' ' -f1 > "${WORK}/sha") & p1=$!
S3_TIMEOUT=86400 rc cat "bk:${BUCKET}/${G}/base/${BASE}.tar.gz.enc" \
  | openssl enc -d "${ENC_ARGS[@]}" -pass "file:${KEY_FILE}" \
  | tee "${WORK}/f1" | gunzip -c | tar -x -f - -C "${PGDATA}"
st=("${PIPESTATUS[@]}")
wait "${p1}"
if [ "${st[*]}" != "0 0 0 0 0" ]; then die "fetching the base backup failed (exit ${st[*]}): missing, corrupted, wrong key, or the volume is full"; fi
if [ "$(cat "${WORK}/sha")" != "${SHA}" ]; then die "base backup checksum MISMATCH"; fi
"/usr/libexec/postgresql${PG_MAJOR}/pg_verifybackup" -n -q "${PGDATA}" > "${WORK}/verify.log" 2>&1 || die "base backup failed verification: $(head -1 "${WORK}/verify.log")"
log "base backup verified"

# WAL from the base's first segment until one that was still open at
# TARGET (its mark proves every commit up to then is in it or earlier).
# The watermark is read before the listing: a live archiver keeps moving.
s3_get "${G}/watermark.json" "${WORK}/wm.json" || die "the archive has no watermark"
WT=$(jstr "${WORK}/wm.json" time); WW=$(jstr "${WORK}/wm.json" wal)
if [ "$(jstr "${WORK}/wm.json" mac)" != "$(mac "kuso-pitr-mark:${GEN}:${WT}:${WW}")" ]; then die "watermark signature MISMATCH"; fi
if [[ "${WT}" < "${TARGET}" ]]; then die "the archive only reaches ${WT}, before ${TARGET}"; fi
keys=$(s3_keys "${G}/wal/") || die "cannot list the archived WAL"
printf '%s\n' "${keys}" | sed -n 's|.*/wal/\([0-9A-F]\{24\}\)$|\1|p' | sort | awk -v s="${SWAL}" -v e="${CAP}" '$0 >= s && (e == "" || $0 <= e)' > "${WORK}/names" || die "cannot write to ${WORK} (is the node's disk full?)"
rc lsf --format sp --separator ' ' "bk:${BUCKET}/${G}/wal/" > "${WORK}/sizes" || die "cannot list the archived WAL"
# room_for_batch: refuse before the volume fills, with what it lacks. The
# replay needs a few segments of its own besides.
room_for_batch() {
  local need free size
  # The shell does the arithmetic: the image's busybox awk prints %d through
  # a 32-bit int, which made 50 GiB free read as -2 GiB.
  need=$(( 4 * SEGSIZE + 268435456 ))
  for size in $(awk 'NR == FNR { want[$1] = 1; next } ($2 in want) { print $1 }' "${WORK}/batch" "${WORK}/sizes"); do
    # Bash arithmetic runs a command inside a[$(...)], and an object's name may hold a newline.
    [[ "${size}" =~ ^(0|[1-9][0-9]{0,14})$ ]] || die "the bucket listing gives an archived WAL segment a size that is not a number"
    need=$(( need + size ))
  done
  free=$(df -Pk "${RST}" | awk 'NR == 2 { print $4 }')
  if [ -z "${free}" ]; then return 0; fi
  free=$(( free * 1024 ))
  if [ "${free}" -lt "${need}" ]; then
    die "the restore volume is too small: the archived WAL up to ${TARGET} does not fit ($(( free / 1048576 )) MiB free, the next part needs $(( need / 1048576 )) MiB); restore again into an addon with a bigger storage size"
  fi
}
want="${SWAL}"; END=""; reached=0
while [ "${reached}" = 0 ]; do
  : > "${WORK}/batch" || die "cannot write to ${WORK} (is the node's disk full?)"
  n=0
  while [ ${n} -lt 32 ] && grep -qxF "${want}" "${WORK}/names"; do
    echo "${want}" >> "${WORK}/batch" || die "cannot write to ${WORK} (is the node's disk full?)"
    next_seg "${want}" "${SEGSIZE}"; want="${NEXT}"; n=$(( n + 1 ))
  done
  if [ ${n} = 0 ]; then
    if [ -n "$(awk -v s="${want}" '$0 > s' "${WORK}/names" | head -1)" ] || [ -z "${END}" ]; then die "archived WAL segment ${want} is missing"; fi
    break
  fi
  rm -rf "${RST}/dl"; mkdir -p "${RST}/dl"
  room_for_batch
  rc copy --s3-no-check-bucket --no-traverse --transfers 8 --files-from-raw "${WORK}/batch" "bk:${BUCKET}/${G}/wal" "${RST}/dl" || die "downloading WAL failed"
  while read -r name; do
    [ -f "${RST}/dl/${name}" ] || die "archived WAL segment ${name} is missing"
    # Kept compressed: a segment a switch closed early is mostly zeros, and
    # the replay unpacks one at a time.
    open_object "${RST}/dl/${name}" "${name}" "${GEN}" "${RST}/wal/${name}" gz || die "archived WAL segment ${name} is corrupted"
    if [ "$(gunzip -c "${RST}/wal/${name}.gz" | wc -c | tr -d ' ')" != "${SEGSIZE}" ]; then die "archived WAL segment ${name} has the wrong size"; fi
    END="${name}"
    rm -f "${RST}/dl/${name}"
    if [ "${OBJ_MARK}" != "-" ] && [[ ! "${OBJ_MARK}" < "${TARGET}" ]]; then reached=1; break; fi
  done < "${WORK}/batch"
done
rm -rf "${RST}/dl"
if [ -n "${CAP}" ]; then
  if [ "${END}" != "${CAP}" ]; then die "archived WAL segment after ${END} is missing"; fi
elif [ "${reached}" = 0 ] && [[ "${END}" < "${WW}" ]]; then die "archived WAL segment after ${END} is missing"; fi
if [[ "${END}" < "${EWAL}" ]]; then die "archived WAL ends before the base backup does"; fi
printf '%s' "${END}" > "${RST}/first-end"
printf '%s %s\n' "${END}" "${SEGSIZE}" > "${RST}/fetched"
sync
log "fetched WAL ${SWAL}..${END}"
