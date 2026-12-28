# shellcheck shell=bash
# Restores one volume backup (kuso-backup image) into the volume mounted at
# VOLUME_DIR. The archive is verified in full before anything is unpacked,
# unpacked beside the current files, and swapped in only when that finished,
# so a bad archive or a full disk leaves the volume as it was.
set -euo pipefail

VOLUME_DIR="${VOLUME_DIR:-/volume}"
STAGE="${VOLUME_DIR}/.kuso-restore"
URL="s3://${BUCKET}/${KEY}"
die() { echo "ERROR: $*" >&2; exit 1; }

[ -n "${BACKUP_ENCRYPTION_KEY:-}" ] || die "no backup key mounted"
[[ "$(tar --version 2>/dev/null)" == *'GNU tar'* ]] || die "this kuso-backup image has no GNU tar; volume restores need the image of the same kuso release"
[ -d "${VOLUME_DIR}" ] || die "${VOLUME_DIR} is not mounted"

i=0
until aws s3 cp --endpoint-url "${S3_ENDPOINT}" "${URL}.manifest.json" /tmp/manifest.json >/dev/null 2>/tmp/s3.err; do
  if grep -qF 'An error occurred (404)' /tmp/s3.err; then die "this backup has no manifest, so it did not finish; the volume was NOT touched"; fi
  i=$((i+1))
  if [ "${i}" -ge 30 ]; then cat /tmp/s3.err >&2; die "could not download the manifest after 60s; the volume was NOT touched"; fi
  sleep 2
done
field() { grep -o "\"$1\":\"[^\"]*\"" /tmp/manifest.json | head -1 | cut -d'"' -f4 || true; }
WANT=$(field sha256)
MAC_WANT=$(field mac)
if [ -z "${WANT}" ] || [ -z "${MAC_WANT}" ]; then die "the manifest has no signature; the volume was NOT touched"; fi
MAC_GOT=$(printf 'kuso-volume-mac:%s:%s' "${KEY}" "${WANT}" | openssl dgst -sha256 -hmac "${BACKUP_ENCRYPTION_KEY}" | awk '{print $NF}')
[ "${MAC_WANT}" = "${MAC_GOT}" ] || die "manifest signature mismatch: it was written with another key, or for another backup; the volume was NOT touched"

fetch() {
  aws s3 cp --endpoint-url "${S3_ENDPOINT}" "${URL}" - \
    | openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY
}
echo "==> verifying ${URL}"
GOT=$(fetch | sha256sum | awk '{print $1}') || die "could not read the backup; the volume was NOT touched"
[ "${GOT}" = "${WANT}" ] || die "checksum mismatch: the backup is damaged; the volume was NOT touched"
echo "==> checksum and signature OK"

rm -rf "${STAGE}"
mkdir -m 0700 "${STAGE}"
trap 'rm -rf "${STAGE}"' EXIT
USED_KB=$(grep -o '"usedKB":[0-9]*' /tmp/manifest.json | cut -d: -f2 || true)
FREE_KB=$(df -Pk "${VOLUME_DIR}" | awk 'NR==2 {print $4}')
if [ "${USED_KB:-0}" -gt 0 ] && [ "${FREE_KB}" -lt $(( USED_KB + USED_KB / 10 + 10240 )) ]; then
  die "the backup needs ${USED_KB} KB next to the current files and the disk has ${FREE_KB} KB free; the volume was NOT touched. Restore into a new volume instead."
fi

# GNU tar refuses a member that names a path outside the archive, and
# creates symlinks that could redirect a later member last. Either way it
# exits non-zero and nothing is swapped in.
echo "==> unpacking"
rm -f /tmp/sha.p; mkfifo /tmp/sha.p
sha256sum < /tmp/sha.p > /tmp/sha & SHA_PID=$!
fetch | tee /tmp/sha.p | gzip -dc \
  | tar --extract --file=- --directory="${STAGE}" --numeric-owner --same-owner --same-permissions \
      --delay-directory-restore --xattrs --xattrs-include='user.*' --xattrs-include=security.capability --acls \
  || die "unpacking failed; the volume was NOT touched"
wait "${SHA_PID}"
[ "$(awk '{print $1}' /tmp/sha)" = "${WANT}" ] || die "the backup changed while it was read; the volume was NOT touched"

ROOT_OWNER=$(stat -c '%u:%g' "${STAGE}")
ROOT_MODE=$(stat -c '%a' "${STAGE}")
echo "==> replacing the volume's files"
# From here the staged copy is the good one: never clean it up on failure.
trap - EXIT
find "${VOLUME_DIR}" -mindepth 1 -maxdepth 1 ! -name .kuso-restore ! -name lost+found -exec rm -rf {} +
find "${STAGE}" -mindepth 1 -maxdepth 1 -exec mv {} "${VOLUME_DIR}/" \;
[ -z "$(find "${STAGE}" -mindepth 1 -maxdepth 1 | head -1)" ] \
  || die "some files could not be moved into place; the restored copy is in .kuso-restore. Run the restore again."
rmdir "${STAGE}"
chown "${ROOT_OWNER}" "${VOLUME_DIR}"
chmod "${ROOT_MODE}" "${VOLUME_DIR}"
sync
echo "==> done: $(find "${VOLUME_DIR}" -xdev | wc -l) entries restored"
