# shellcheck shell=sh
# The retention step of the s3 backup CronJob as v0.62.0 rendered it: what
# runs again after a rollback of the operator. Don't edit.
# retention-prune:begin
if [ -n "${RETENTION_DAYS:-}" ] && [ "${RETENTION_DAYS}" -gt 0 ]; then
  # `{ ... } || true`: the backup already uploaded by here, so a prune
  # problem must never fail the Job and fire a false backup-failed alert.
  # set -e does not apply inside it, hence the explicit checks.
  { KEEP_MIN=3
    CUTOFF=$(date -u -d "@$(( $(date +%s) - RETENTION_DAYS * 86400 ))" +%Y%m%d%H%M%S) || CUTOFF=""
    echo "==> pruning snapshots older than ${RETENTION_DAYS}d (cutoff=${CUTOFF}, keep newest ${KEEP_MIN})"
    case "${CUTOFF}" in
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) ;;
      *) echo "    bad cutoff; not pruning"; CUTOFF="" ;;
    esac
    if [ -z "${CUTOFF}" ]; then
      :
    elif ! LISTING=$(aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${PREFIX}"); then
      echo "    listing failed; not pruning"
    else
      NAMES=$(printf '%s\n' "${LISTING}" | awk '$1 == "PRE" {print $2}')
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
      printf '%s\n' "${NAMES}" \
        | sed -n 's/^\([0-9]\{8\}\)T\([0-9]\{6\}\)Z\(.*\)$/\1\2|\3|&/p' \
        | sort -t '|' -k2,2 -k1,1r \
        | awk -F '|' -v keep="${KEEP_MIN}" -v cutoff="${CUTOFF}" \
            '{ if ($2 != prev) { n = 0; prev = $2 } n++; if (n > keep && ($1 + 0) < (cutoff + 0)) print $3 }' \
        | while IFS= read -r name; do
          echo "    rm -r s3://${BUCKET}/${PREFIX}${name}"
          aws s3 rm --endpoint-url "${S3_ENDPOINT}" --recursive "s3://${BUCKET}/${PREFIX}${name}" || true
      done
    fi ; } || true
fi
# retention-prune:end
