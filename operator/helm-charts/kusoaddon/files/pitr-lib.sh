# shellcheck shell=bash
# Shared by pitr-archive.sh and pitr-fetch.sh (both run in the kuso-backup
# image under bash). Object layout under s3://$BUCKET/$PITR_PREFIX/:
#
#   current.json               generation being written, and the addon UID that owns it
#   status.json                archiver heartbeat
#   <gen>/gen.json             one unbroken WAL chain of one database system
#   <gen>/base/<stamp>.tar.gz.enc + <stamp>.json   base backup (json written last)
#   <gen>/wal/<segment>        "KUSOWAL1 <sha256> <mac> <mark>\n" + sealed gzip
#   <gen>/watermark.json       every commit up to .time is in segments <= .wal
#   <gen>/broken.json          .missing = a segment an audit found gone
#
# A generation never spans a gap: whatever breaks the chain starts a new one.
log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $*" >&2; }

read_secret() { # file -> value without trailing newline, "" when absent
  if [ -r "$1" ]; then cat "$1"; fi
}

# Credentials are mounted files so a rotated key reaches this pod.
load_s3() {
  S3_ENDPOINT=$(read_secret "${S3_DIR}/endpoint")
  AWS_ACCESS_KEY_ID=$(read_secret "${S3_DIR}/accessKeyId")
  AWS_SECRET_ACCESS_KEY=$(read_secret "${S3_DIR}/secretAccessKey")
  AWS_SESSION_TOKEN=$(read_secret "${S3_DIR}/sessionToken")
  AWS_DEFAULT_REGION=$(read_secret "${S3_DIR}/region")
  BUCKET="${BUCKET_OVERRIDE:-}"
  if [ -z "${BUCKET}" ]; then BUCKET=$(read_secret "${S3_DIR}/bucket"); fi
  if [ -z "${BUCKET}" ] || [ -z "${S3_ENDPOINT}" ] || [ -z "${AWS_ACCESS_KEY_ID}" ] || [ -z "${AWS_SECRET_ACCESS_KEY}" ]; then return 1; fi
  if [ -z "${AWS_DEFAULT_REGION}" ]; then AWS_DEFAULT_REGION=us-east-1; fi
  export S3_ENDPOINT AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_DEFAULT_REGION
  if [ -n "${AWS_SESSION_TOKEN}" ]; then export AWS_SESSION_TOKEN; else unset AWS_SESSION_TOKEN; fi
  export AWS_REQUEST_CHECKSUM_CALCULATION=when_required AWS_RESPONSE_CHECKSUM_VALIDATION=when_required
  export RCLONE_CONFIG_BK_TYPE=s3 RCLONE_CONFIG_BK_PROVIDER=Other RCLONE_CONFIG_BK_NO_CHECK_BUCKET=true
  export RCLONE_CONFIG_BK_ENDPOINT="${S3_ENDPOINT}" RCLONE_CONFIG_BK_REGION="${AWS_DEFAULT_REGION}"
  export RCLONE_CONFIG_BK_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID}" RCLONE_CONFIG_BK_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY}"
  export RCLONE_CONFIG_BK_SESSION_TOKEN="${AWS_SESSION_TOKEN:-}"
  export RCLONE_CONFIG=/dev/null
}

rc() { timeout "${S3_TIMEOUT:-600}" rclone --retries 3 --low-level-retries 5 --contimeout 15s --timeout 60s "$@"; }

# s3_keys PREFIX: every key under it, one per line. A failed listing is an
# error, never an empty result.
s3_keys() {
  local out
  out=$(timeout 300 aws s3api list-objects-v2 --endpoint-url "${S3_ENDPOINT}" --bucket "${BUCKET}" --prefix "$1" --query 'Contents[].Key' --output text) || return 1
  printf '%s\n' "${out}" | tr '\t' '\n' | grep -vxE '(None)?' || true
}

# s3_get KEY DEST: 0 fetched, 2 the object does not exist, 1 anything else.
s3_get() {
  local keys
  keys=$(s3_keys "$1") || return 1
  if ! printf '%s\n' "${keys}" | grep -qxF -- "$1"; then return 2; fi
  rc copyto --s3-no-check-bucket "bk:${BUCKET}/$1" "$2" || return 1
}

# s3_put_dir DIR PREFIX: upload every file in DIR, then read back each
# object's size. rclone itself compares the MD5 after each upload.
s3_put_dir() {
  local names
  names=$(ls -1 "$1") || return 1
  if [ -z "${names}" ]; then return 0; fi
  printf '%s\n' "${names}" > "${WORK}/put.list"
  rc copy --s3-no-check-bucket --ignore-times --no-traverse --files-from-raw "${WORK}/put.list" "$1" "bk:${BUCKET}/$2" || return 1
  rc lsf --files-from-raw "${WORK}/put.list" --format ps --separator ' ' "bk:${BUCKET}/$2" | sort > "${WORK}/put.remote" || return 1
  (cd "$1" && for n in *; do echo "$n $(wc -c < "$n" | tr -d ' ')"; done) | sort > "${WORK}/put.local"
  if ! cmp -s "${WORK}/put.local" "${WORK}/put.remote"; then log "uploaded objects under $2 do not match what was sent"; return 1; fi
}

# s3_put_json TEXT KEY: one small object.
s3_put_json() {
  printf '%s\n' "$1" > "${WORK}/obj.json"
  rc copyto --s3-no-check-bucket --ignore-times "${WORK}/obj.json" "bk:${BUCKET}/$2"
}

jstr() { grep -o "\"$2\":\"[^\"]*\"" "$1" | head -1 | cut -d'"' -f4; }
jnum() { grep -o "\"$2\":[0-9]*" "$1" | head -1 | cut -d: -f2; }

hex_of() { od -An -v -tx1 | tr -d ' \n'; }

mac() { # text -> HMAC-SHA256 under the addon's backup key
  # Built from plain digests: openssl only takes an HMAC key as an argument,
  # where every process in the pod can read it.
  local k i b ipad="" opad="" x
  k=$(printf '%s' "$(cat "${KEY_FILE}")" | hex_of)
  if [ ${#k} -gt 128 ]; then k=$(printf '%s' "$(cat "${KEY_FILE}")" | openssl dgst -sha256 -binary | hex_of); fi
  if [ -z "${k}" ]; then return 1; fi
  for (( i = 0; i < 64; i++ )); do
    b=${k:$(( i * 2 )):2}; b=$(( 16#${b:-00} ))
    printf -v x '\\x%02x' $(( b ^ 0x36 )); ipad="${ipad}${x}"
    printf -v x '\\x%02x' $(( b ^ 0x5c )); opad="${opad}${x}"
  done
  { printf "${opad}"; { printf "${ipad}"; printf '%s' "$1"; } | openssl dgst -sha256 -binary; } | openssl dgst -sha256 | awk '{print $NF}'
}

ENC_ARGS=(-aes-256-cbc -pbkdf2 -iter 100000 -md sha256)

sha_of() { sha256sum "$1" | cut -d' ' -f1; }

# next_seg NAME SEGSIZE: sets NEXT to the following segment, same timeline.
next_seg() {
  local per=$(( 0x100000000 / $2 )) hi=$((16#${1:8:8})) lo=$((16#${1:16:8}))
  lo=$(( lo + 1 ))
  if [ "${lo}" -ge "${per}" ]; then lo=0; hi=$(( hi + 1 )); fi
  printf -v NEXT '%s%08X%08X' "${1:0:8}" "${hi}" "${lo}"
}

# open_object FILE NAME GEN DEST [gz]: verify and decrypt one archived WAL
# object into DEST (uncompressed), or with gz into DEST.gz as stored. Sets
# OBJ_MARK. Any mismatch fails.
open_object() {
  local magic sha m mark hdr
  hdr=$(head -n 1 "$1" | head -c 400 | tr -d '\0')
  read -r magic sha m mark <<< "${hdr}"
  if [ "${magic}" != "KUSOWAL1" ] || [ -z "${mark}" ]; then log "$2: not an archived WAL object"; return 1; fi
  if [ "${m}" != "$(mac "kuso-pitr-wal:$3:$2:${sha}:${mark}")" ]; then log "$2: signature MISMATCH (not written with this addon's backup key)"; return 1; fi
  tail -c +$(( ${#hdr} + 2 )) "$1" | openssl enc -d "${ENC_ARGS[@]}" -pass "file:${KEY_FILE}" -out "$4.gz" 2>/dev/null || { rm -f "$4.gz"; log "$2: cannot decrypt"; return 1; }
  if [ "$(sha_of "$4.gz")" != "${sha}" ]; then rm -f "$4.gz"; log "$2: checksum MISMATCH"; return 1; fi
  if [ "${5:-}" = gz ]; then OBJ_MARK="${mark}"; return 0; fi
  gunzip -c "$4.gz" > "$4" || { rm -f "$4.gz" "$4"; log "$2: cannot decompress"; return 1; }
  rm -f "$4.gz"
  OBJ_MARK="${mark}"
}

# seg_of_lsn TLI LSN SEGSIZE: the last segment holding any record before
# LSN. An insert position within a segment's long page header (40 bytes)
# means the segment is still empty.
seg_of_lsn() {
  local hi lo pos seg per
  hi=${2%%/*}; lo=${2##*/}
  pos=$(( (16#${hi} << 32) + 16#${lo} )); per=$(( 0x100000000 / $3 ))
  seg=$(( pos / $3 ))
  if [ $(( pos % $3 )) -le 40 ]; then seg=$(( seg - 1 )); fi
  printf '%08X%08X%08X' "$((10#$1))" $(( seg / per )) $(( seg % per ))
}

lsn_pos() { # LSN: its byte position
  local hi=${1%%/*} lo=${1##*/}
  echo $(( (16#${hi} << 32) + 16#${lo} ))
}

seg_containing() { # TLI LSN SEGSIZE: the segment a record starting at LSN is in
  local hi=${2%%/*} lo=${2##*/} pos per
  pos=$(( (16#${hi} << 32) + 16#${lo} )); per=$(( 0x100000000 / $3 ))
  printf '%08X%08X%08X' "$((10#$1))" $(( pos / $3 / per )) $(( pos / $3 % per ))
}

# segs_from FIRST [LAST] / segs_before SEG: filter segment names on stdin. The
# "x" keeps awk from comparing names as numbers: 0..03, 0..04 and 0..05 are one
# floating point value, and 0..01E5 reads as an exponent.
segs_from() { awk -v s="x$1" -v e="${2:+x$2}" '$0 != "" && "x" $0 >= s && (e == "" || "x" $0 <= e)'; }
segs_before() { awk -v s="x$1" '$0 != "" && "x" $0 < s'; }

is_seg() { [[ "$1" =~ ^[0-9A-F]{24}$ ]]; }
