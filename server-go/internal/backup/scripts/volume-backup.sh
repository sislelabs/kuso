# shellcheck shell=bash
# Copies one service volume to the backup bucket (kuso-backup image).
# Run by the scheduled, on-demand and pre-restore Jobs (internal/volbackup).
#
# Nothing is staged on disk: tar, gzip and openssl stream into a multipart
# upload. An object counts as a backup only once its manifest is beside it;
# a run that fails removes what it uploaded.
set -euo pipefail

VOLUME_DIR="${VOLUME_DIR:-/volume}"
SUFFIX="${SUFFIX:-}"
die() { echo "ERROR: $*" >&2; exit 1; }

[ -n "${BUCKET:-}" ] || die "backup S3 not configured (no kuso-backup-s3 secret); nothing was backed up"
[ -n "${BACKUP_ENCRYPTION_KEY:-}" ] || die "no backup key mounted; refusing to upload an unencrypted volume"
[[ "$(tar --version 2>/dev/null)" == *'GNU tar'* ]] || die "this kuso-backup image has no GNU tar; volume backups need the image of the same kuso release"
[ -d "${VOLUME_DIR}" ] || die "${VOLUME_DIR} is not mounted"

# A fresh pod has no network until its NetworkPolicy is programmed.
i=0
until aws s3api list-objects-v2 --endpoint-url "${S3_ENDPOINT}" --bucket "${BUCKET}" --prefix "${PREFIX}" --max-keys 1 >/dev/null 2>/tmp/s3.err; do
  i=$((i+1))
  if [ "${i}" -ge 30 ]; then cat /tmp/s3.err >&2; die "backup bucket unreachable after 60s"; fi
  sleep 2
done

TS=$(date -u +%Y%m%dT%H%M%SZ)
KEY="${PREFIX}${TS}${SUFFIX}.tar.gz"
URL="s3://${BUCKET}/${KEY}"
DONE=""
cleanup() {
  [ -z "${DONE}" ] || return 0
  aws s3 rm --endpoint-url "${S3_ENDPOINT}" "${URL}" >/dev/null 2>&1 || true
  aws s3 rm --endpoint-url "${S3_ENDPOINT}" "${URL}.manifest.json" >/dev/null 2>&1 || true
}
trap cleanup EXIT

cd "${VOLUME_DIR}"
# Left out: the filesystem's own lost+found, a restore's staging directory,
# and device nodes, which a restore has no right to create.
EXCLUDE=/tmp/exclude
printf '%s\n' './lost+found' './.kuso-restore' > "${EXCLUDE}"
find . -xdev \( -type b -o -type c \) -print >> "${EXCLUDE}" || true

# The volume is mounted read-only here but the app may be writing to it. If
# nothing was touched between the two fingerprints the copy is one point in
# time. The sleep keeps a write that lands inside the copy from sharing a
# timestamp second with the first fingerprint.
fingerprint() {
  { find . -xdev ! -path ./.kuso-restore ! -path './.kuso-restore/*' -exec stat -c '%n|%i|%s|%Y|%Z' {} + 2>/dev/null || true; } | sort | sha256sum
}

# A restore that stopped while swapping its copy in leaves the rest of it in
# .kuso-restore and the volume half old, half restored: not a copy to trust.
INTERRUPTED=""
if [ -n "$(find ./.kuso-restore -mindepth 1 -maxdepth 1 2>/dev/null | head -1)" ]; then
  INTERRUPTED=1
  echo "WARNING: a restore into this volume did not finish (.kuso-restore is not empty), so it may hold part of the old files and part of the restored ones; this copy is marked changed. Run the restore again." >&2
fi

USED_KB=$({ du -skx . 2>/dev/null || true; } | awk 'END {print $1 + 0}')
EXPECT=$(( USED_KB * 1126 + 1048576 ))

copy() {
  rm -f /tmp/sha.p /tmp/len.p; mkfifo /tmp/sha.p /tmp/len.p
  sha256sum < /tmp/sha.p > /tmp/sha & SHA_PID=$!
  wc -c < /tmp/len.p > /tmp/len & LEN_PID=$!
  # Exit 1 is "a file changed while it was read": the copy stands, marked
  # changed. Anything above is a file that could not be read.
  { rc=0
    tar --create --file=- --format=posix --numeric-owner --sparse --one-file-system \
      --xattrs --xattrs-include='user.*' --xattrs-include=security.capability --acls \
      --anchored --no-wildcards --exclude-from="${EXCLUDE}" . || rc=$?
    echo "${rc}" > /tmp/tar.rc
    [ "${rc}" -le 1 ]; } \
    | gzip -c | tee /tmp/sha.p \
    | openssl enc -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -salt -pass env:BACKUP_ENCRYPTION_KEY \
    | tee /tmp/len.p \
    | aws s3 cp --endpoint-url "${S3_ENDPOINT}" --expected-size "${EXPECT}" - "${URL}"
  wait "${SHA_PID}"; wait "${LEN_PID}"
}

ATTEMPT=1
while :; do
  BEFORE=$(fingerprint); sleep 2
  START=$(date +%s)
  echo "==> copying volume ${VOLUME} of ${ENVIRONMENT} to ${URL} (attempt ${ATTEMPT})"
  copy
  AFTER=$(fingerprint)
  if [ "$(cat /tmp/tar.rc)" = "0" ] && [ "${BEFORE}" = "${AFTER}" ]; then CONSISTENCY=stable; break; fi
  CONSISTENCY=changed
  # Try again for a quiet moment, unless the volume is so large that the
  # next pass is no likelier to find one.
  if [ "${ATTEMPT}" -ge 3 ] || [ $(( $(date +%s) - START )) -gt 300 ]; then
    echo "WARNING: files changed while the volume was copied; a database file in it may be torn. Back it up with the service stopped (stopDuring) for a clean copy." >&2
    break
  fi
  ATTEMPT=$((ATTEMPT+1))
done
[ -z "${INTERRUPTED}" ] || CONSISTENCY=changed

SHA=$(awk '{print $1}' /tmp/sha)
BYTES=$(tr -d ' \n' < /tmp/len)
if [ -z "${SHA}" ] || [ "${BYTES:-0}" -le 0 ]; then die "nothing was produced"; fi
STORED=$(aws s3api head-object --endpoint-url "${S3_ENDPOINT}" --bucket "${BUCKET}" --key "${KEY}" --query ContentLength --output text)
[ "${STORED}" = "${BYTES}" ] || die "the bucket holds ${STORED} bytes but ${BYTES} were sent"

KEYID=$(printf 'kuso-backup-key:%s' "${BACKUP_ENCRYPTION_KEY}" | sha256sum | cut -c1-16)
# The signature covers the object's name, so an authentic archive can't be
# moved over another volume's.
MAC=$(printf 'kuso-volume-mac:%s:%s' "${KEY}" "${SHA}" | openssl dgst -sha256 -hmac "${BACKUP_ENCRYPTION_KEY}" | awk '{print $NF}')
printf '{"schemaVersion":1,"createdAt":"%s","project":"%s","addon":"%s","addonKind":"volume","producer":"tar","volume":"%s","consistency":"%s","stopped":%s,"usedKB":%s,"artifacts":[{"key":"%s","sha256":"%s","bytes":%s,"payloadKind":"tar","encryption":{"alg":"openssl-aes-256-cbc-pbkdf2-sha256","keyId":"%s"},"mac":"%s"}]}\n' \
  "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${PROJECT}" "${ENVIRONMENT}" "${VOLUME}" "${CONSISTENCY}" "${STOPPED:-false}" "${USED_KB}" \
  "${KEY}" "${SHA}" "${BYTES}" "${KEYID}" "${MAC}" > /tmp/manifest.json
aws s3 cp --endpoint-url "${S3_ENDPOINT}" /tmp/manifest.json "${URL}.manifest.json"
DONE=1
echo "==> backup done (sha256=${SHA} bytes=${BYTES} consistency=${CONSISTENCY})"
# Backup health reads this to flag a volume whose copies keep coming out torn.
{ printf 'consistency=%s\n' "${CONSISTENCY}" > "${KUSO_TERMINATION_LOG:-/dev/termination-log}"; } 2>/dev/null || true

# Retention: the newest KEEP_MIN of each series (scheduled, manual,
# pre-restore) survive whatever their age. A prune problem never fails the
# backup.
if [ "${RETENTION_DAYS:-0}" -gt 0 ]; then
  { KEEP_MIN=3
    CUTOFF=$(date -u -d "@$(( $(date +%s) - RETENTION_DAYS * 86400 ))" +%Y%m%d%H%M%S) || CUTOFF=""
    case "${CUTOFF}" in
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) ;;
      *) echo "    bad cutoff; not pruning"; CUTOFF="" ;;
    esac
    if [ -n "${CUTOFF}" ] && LISTING=$(aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}"); then
      NAMES=$(printf '%s\n' "${LISTING}" | awk '$1 != "PRE" {print $4}')
      # Objects of an earlier env of the same name are not this env's to
      # prune unless an admin adopted them (the owner marker names it).
      if [ -n "${OWNER_SINCE:-}" ] && ! aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${OWNER_PREFIX}.kuso-owner.json" - 2>/dev/null \
          | grep -qF "\"addonUID\":\"${OWNER_UID:-}\""; then
        NAMES=$(printf '%s\n' "${NAMES}" | awk -v since="${OWNER_SINCE}" \
          'match($0, /^[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z/) { s = substr($0, 1, 8) substr($0, 10, 6); if (s >= since) print }')
      fi
      printf '%s\n' "${NAMES}" \
        | sed -n 's/^\([0-9]\{8\}\)T\([0-9]\{6\}\)Z\(.*\)$/\1\2|\3|&/p' \
        | sort -t '|' -k2,2 -k1,1r \
        | awk -F '|' -v keep="${KEEP_MIN}" -v cutoff="${CUTOFF}" \
            '{ if ($2 != prev) { n = 0; prev = $2 } n++; if (n > keep && ($1 + 0) < (cutoff + 0)) print $3 }' \
        | while read -r name; do
          echo "    rm s3://${BUCKET}/${PREFIX}${name}"
          aws s3 rm --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}${name}" || true
        done
    else
      echo "    listing failed; not pruning"
    fi ; } || true
fi
echo "==> done"
