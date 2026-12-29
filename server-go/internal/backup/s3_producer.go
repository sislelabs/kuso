package backup

import _ "embed"

// s3SnapshotPy also runs in the backup CronJob, from the chart's
// files/s3-snapshot.py (TestEngineScriptsMatchTheChart).
//
//go:embed scripts/s3-snapshot.py
var s3SnapshotPy string

// --- s3 (MinIO) ---------------------------------------------------------

// s3Producer restores an s3 addon snapshot: the .snap-<stamp>/ prefix (or a
// .snap-<stamp>.bucket-<name>/ sibling) the backup CronJob made of the addon's
// buckets. It has an index (scripts/s3-snapshot.py), shares objects with
// other snapshots and is restored by that script. An older one, <stamp>/, is a
// full copy: rclone-crypt encrypted if .kuso-snapshot.manifest.json says so
// (BLOB-6), or plaintext without a manifest.
type s3Producer struct{}

func (s3Producer) Kind() string        { return "s3" }
func (s3Producer) PayloadKind() string { return "s3-snapshot" }
func (s3Producer) ArtifactExt() string { return "" }

// S3SnapshotRestoreScript is exported for the real-image test.
var S3SnapshotRestoreScript = `
set -eu
# KEY is any key inside a snapshot (the list shows objects): reduce it to
# <project>/<addon>/<snapshot dir>.
rest=${KEY#*/}; rest=${rest#*/}
seg=${rest%%/*}
case "${seg#.snap-}" in
  [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z) TB="${TGT_BUCKET}" ;;
  [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z.bucket-?*) TB="${seg#*.bucket-}" ;;
  *) echo "==> ${KEY} is not inside an s3 snapshot" >&2; exit 1 ;;
esac
SNAP="${KEY%"${rest}"}${seg}"
export RCLONE_CONFIG_BK_TYPE=s3 RCLONE_CONFIG_BK_PROVIDER=Other
export RCLONE_CONFIG_BK_ENDPOINT="${S3_ENDPOINT}" RCLONE_CONFIG_BK_REGION="${AWS_DEFAULT_REGION:-us-east-1}"
export RCLONE_CONFIG_BK_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID}" RCLONE_CONFIG_BK_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY}"
export RCLONE_CONFIG_BK_SESSION_TOKEN="${AWS_SESSION_TOKEN:-}"
export RCLONE_CONFIG_TGT_TYPE=s3 RCLONE_CONFIG_TGT_PROVIDER=Other RCLONE_CONFIG_TGT_ENDPOINT="${TGT_ENDPOINT}"
export RCLONE_CONFIG_TGT_ACCESS_KEY_ID="${TGT_ACCESS_KEY}" RCLONE_CONFIG_TGT_SECRET_ACCESS_KEY="${TGT_SECRET_KEY}"
# Keys byte for byte, as the backup wrote them: rclone's default encoding
# reads a key with U+201B (its escape character) as another name.
export RCLONE_CONFIG_BK_ENCODING=Raw RCLONE_CONFIG_TGT_ENCODING=Raw
# A fresh pod has no network until the NetworkPolicy for its IP syncs:
# retry until the snapshot lists, then until the addon's MinIO answers.
_i=0
until LISTING=$(rclone lsf "bk:${BUCKET}/${SNAP}/" --max-depth 1 2>/dev/null) && [ -n "${LISTING}" ]; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> snapshot s3://${BUCKET}/${SNAP}/ not found or unreachable after 60s" >&2; exit 1; fi
  sleep 2
done
_i=0
until rclone lsd tgt: >/dev/null 2>&1; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> MinIO ${TGT_ENDPOINT} unreachable after 60s" >&2; exit 1; fi
  sleep 2
done
SRC="bk:${BUCKET}/${SNAP}"
MANIFEST=$(rclone cat "bk:${BUCKET}/${SNAP}/.kuso-snapshot.manifest.json" 2>/dev/null) || MANIFEST=""
case "${MANIFEST}" in *'"index"'*)
  cat > /tmp/s3-snapshot.py <<'KUSOPY'
` + s3SnapshotPy + `KUSOPY
  exec python3 /tmp/s3-snapshot.py restore "${SNAP}" ;;
esac
# What is left of an incremental snapshot is not the snapshot.
if printf '%s\n' "${LISTING}" | grep -qE '^\.kuso-snapshot\.(index|partial|expired)$'; then
  echo "==> snapshot ${SNAP} is unfinished or past its retention; nothing was touched" >&2
  exit 1
fi
if case "${MANIFEST}" in *'"encryption"'*) true ;; *) false ;; esac; then
  if [ -z "${BACKUP_ENCRYPTION_KEY:-}" ]; then
    echo "==> snapshot is encrypted but the addon's backup key is missing; cannot restore" >&2
    exit 1
  fi
  export RCLONE_CONFIG_ENC_TYPE=crypt RCLONE_CONFIG_ENC_REMOTE="bk:${BUCKET}/${SNAP}"
  export RCLONE_CONFIG_ENC_FILENAME_ENCRYPTION=off RCLONE_CONFIG_ENC_DIRECTORY_NAME_ENCRYPTION=false
  RCLONE_CONFIG_ENC_PASSWORD=$(rclone obscure "${BACKUP_ENCRYPTION_KEY}")
  export RCLONE_CONFIG_ENC_PASSWORD
  SRC="enc:"
  echo "==> decrypting snapshot ${SNAP}"
elif [ -n "${BACKUP_ENCRYPTION_KEY:-}" ]; then
  # This addon encrypts its snapshots, so a plaintext one is either from
  # before encryption or was planted by whoever can write the bucket (drop
  # the manifest, swap the objects). Same rule as the dump restores.
  if [ "${ALLOW_UNVERIFIED:-}" != "1" ]; then
    echo "==> snapshot ${SNAP} is NOT encrypted (or its manifest is missing), but this addon encrypts its backups: refusing to restore it. If it predates encryption and you trust it, retry with allowUnverified (kuso CLI: --allow-unverified)." >&2
    exit 1
  fi
  echo "==> snapshot ${SNAP} is not encrypted: integrity NOT verified, proceeding (allowUnverified set)"
else
  echo "==> snapshot ${SNAP} is not encrypted (taken before encryption, or without a key)"
fi
rclone mkdir "tgt:${TB}"
echo "==> copying ${SNAP} into bucket ${TB} (existing objects of the same name are overwritten; others are kept)"
rclone copy "${SRC}" "tgt:${TB}" --exclude "/.kuso-snapshot.manifest.json" \
  --metadata --transfers 16 --checkers 16 --retries 3 --s3-no-check-bucket --stats-one-line --stats 30s
echo "==> done"
`

func (s3Producer) RestoreScript() string { return S3SnapshotRestoreScript }
