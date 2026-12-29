{{- define "kusoaddon.fullname" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /*
podSecurityContext / containerSecurityContext

Set runAsNonRoot=true plus the official non-root UID/GID for each
upstream addon image. Without the explicit UID, the kubelet sees
the image's default user (which for stock postgres / redis / etc.
is `root` in the image metadata even when the entrypoint later
drops to a non-root account), and the runAsNonRoot=true policy
fails the container before the entrypoint can run.

Defaults pulled from each upstream image's docs:
  postgres:16       → UID 999  (postgres)
  redis:7           → UID 999  (redis)
  meilisearch       → UID 1000 (meili)
  clickhouse        → UID 101  (clickhouse)
  bitnami/minio (s3)→ UID 1001
  axllent/mailpit   → UID 1000
  nats:2            → UID 1000

We fall back to UID 1000 for any kind we haven't mapped explicitly
(safe default — most upstream images either honor it or have a
matching `nobody` user).
*/ -}}
{{- define "kusoaddon.uidForKind" -}}
{{- if eq .Values.kind "postgres" -}}999
{{- else if eq .Values.kind "redis" -}}999
{{- else if eq .Values.kind "valkey" -}}999
{{- else if eq .Values.kind "mongodb" -}}999
{{- else if eq .Values.kind "rabbitmq" -}}999
{{- else if eq .Values.kind "clickhouse" -}}101
{{- else if eq .Values.kind "s3" -}}1001
{{- else -}}1000
{{- end -}}
{{- end -}}

{{- /* Pod-level hardening. The SA-token drop is gated on spec.podHardening,
       which kuso-server sets only when it CREATES an addon: flipping it
       on an existing addon changes the pod template and restarts the DB,
       so existing addons render byte-identical until someone opts them
       in (kubectl patch spec.podHardening=true). It lives in this helper
       so every template that includes it (s3.yaml too) picks it up. No
       addon image talks to the kube API. runAsUser/fsGroup are unchanged
       from what live StatefulSets already run with. */ -}}
{{- define "kusoaddon.podSecurityContext" -}}
{{- if .Values.podHardening -}}
automountServiceAccountToken: false
{{ end -}}
securityContext:
  runAsNonRoot: true
  runAsUser: {{ include "kusoaddon.uidForKind" . }}
  runAsGroup: {{ include "kusoaddon.uidForKind" . }}
  fsGroup: {{ include "kusoaddon.uidForKind" . }}
  seccompProfile:
    type: RuntimeDefault
{{- end -}}

{{- define "kusoaddon.containerSecurityContext" -}}
securityContext:
  allowPrivilegeEscalation: false
  capabilities:
    drop: ["ALL"]
{{- end -}}

{{- /* Alias of containerSecurityContext under the name other templates
       are told to use. */ -}}
{{- define "kusoaddon.securityContext" -}}
{{- include "kusoaddon.containerSecurityContext" . -}}
{{- end -}}

{{- /* MUST stay byte-identical to kusoenvironment.subscriberKey: env pods
       that mount <conn> carry this label key, and the addon's
       subscribers NetworkPolicy admits them by it. */ -}}
{{- define "kusoaddon.subscriberKey" -}}
{{- printf "conn.kuso.sislelabs.com/%s" (sha256sum . | trunc 20) -}}
{{- end -}}

{{/*
Connection secret name. Convention from docs/REDESIGN.md:
  <project>-<addon>-conn
The server reads addons in a project, collects these secret names, and
populates KusoEnvironment.spec.envFromSecrets so every container gets the
addon's connection envs via envFrom.
*/}}
{{- define "kusoaddon.connSecretName" -}}
{{ .Release.Name }}-conn
{{- end -}}

{{- define "kusoaddon.labels" -}}
app.kubernetes.io/name: kusoaddon
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
kuso.sislelabs.com/project: {{ .Values.project | default "unknown" | quote }}
kuso.sislelabs.com/addon: {{ .Release.Name | quote }}
kuso.sislelabs.com/addon-kind: {{ .Values.kind | quote }}
{{- end }}

{{- /* Labels for pods CNPG creates (HA postgres instances + Pooler). Only
       the kuso.* identity labels: the app.kubernetes.io selector labels
       would pull them into Services that select this release's own pods. */ -}}
{{- define "kusoaddon.cnpgPodLabels" -}}
kuso.sislelabs.com/project: {{ .Values.project | default "unknown" | quote }}
kuso.sislelabs.com/addon: {{ .Release.Name | quote }}
kuso.sislelabs.com/addon-kind: {{ .Values.kind | quote }}
{{- end }}

{{- define "kusoaddon.selectorLabels" -}}
app.kubernetes.io/name: kusoaddon
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
Placement renders nodeSelector + (optional) hostname-restricted
nodeAffinity from .Values.placement. Mirrors the kusoenvironment
chart so a service and its addon land on the same set of nodes
when the operator pins both. region label also gets a matching
toleration so the kuso.sislelabs.com/region NoSchedule taint
doesn't block scheduling.
*/}}
{{- define "kusoaddon.placement" -}}
{{- /* postgis/postgis is published for amd64 only. */ -}}
{{- $amd64 := and (eq .Values.kind "postgres") (eq (.Values.variant | default "") "postgis") (not (include "kusoaddon.postgisLegacy" .)) }}
{{- if and $amd64 (not .Values.placement) }}
nodeSelector:
  kubernetes.io/arch: amd64
{{- end }}
{{- with .Values.placement }}
{{- /*
  Value labels → nodeSelector (exact match). Empty-value labels are
  capability flags (e.g. `gpu`) → nodeAffinity Exists (a nodeSelector
  value "" would exact-match the empty string, not check presence).
  Mirrors kusoenvironment/templates/deployment.yaml. Empty-label Exists
  terms + the hostname pin (.nodes) share one matchExpressions list.
*/}}
{{- $valueLabels := dict }}
{{- $flagLabels := list }}
{{- range $k, $v := .labels }}
{{- if $v }}{{ $_ := set $valueLabels $k $v }}{{ else }}{{ $flagLabels = append $flagLabels $k }}{{ end }}
{{- end }}
{{- if or $valueLabels $amd64 }}
nodeSelector:
  {{- if $amd64 }}
  kubernetes.io/arch: amd64
  {{- end }}
  {{- range $k, $v := $valueLabels }}
  {{ printf "kuso.sislelabs.com/%s" $k | quote }}: {{ $v | quote }}
  {{- end }}
{{- end }}
{{- if or .nodes $flagLabels }}
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
        - matchExpressions:
            {{- range $flagLabels }}
            - key: {{ printf "kuso.sislelabs.com/%s" . | quote }}
              operator: Exists
            {{- end }}
            {{- if .nodes }}
            - key: kubernetes.io/hostname
              operator: In
              values:
                {{- range .nodes }}
                - {{ . | quote }}
                {{- end }}
            {{- end }}
{{- end }}
{{- if and .labels .labels.region }}
tolerations:
  - key: kuso.sislelabs.com/region
    operator: Equal
    value: {{ .labels.region | quote }}
    effect: NoSchedule
{{- end }}
{{- end }}
{{- end -}}

{{/*
storage size by t-shirt size. Override via .Values.storageSize.

SECURITY: storageSize is user-supplied (KusoAddon.spec.storageSize, set
by anyone with project-editor rights) and is rendered into 15 manifests.
It used to be emitted RAW. A YAML block scalar could therefore carry a
newline plus `---` and inject a COMPLETE, SEPARATE Kubernetes object into
the release — reproduced with a privileged, hostPID Pod, which Helm's
kind-ordering even installs BEFORE the StatefulSet. On a namespace with
no PodSecurity labels (notably the home namespace, which deliberately
carries none so buildkitd can run privileged) that is node compromise
from a semi-trusted role.

`regexMatch` against a strict Kubernetes quantity is the fix: anything
that is not a bare quantity falls back to the t-shirt default, so a
malicious value renders as `5Gi` instead of as markup. Quoting alone
would not be enough here — the value lands in a context where a
multi-line scalar can still break out.

The API boundary validates this too (addons.validateStorageSize); this
layer also covers a CR applied directly with kubectl.
*/}}
{{- define "kusoaddon.storageSize" -}}
{{- if and .Values.storageSize (regexMatch "^[0-9]+(\\.[0-9]+)?(E|P|T|G|M|K|Ei|Pi|Ti|Gi|Mi|Ki)?$" (toString .Values.storageSize)) -}}
{{ .Values.storageSize }}
{{- else if eq .Values.size "small" -}}
5Gi
{{- else if eq .Values.size "medium" -}}
20Gi
{{- else if eq .Values.size "large" -}}
100Gi
{{- else -}}
5Gi
{{- end -}}
{{- end -}}

{{- /*
kusoaddon.ownsDisk: "true" when this release renders the data PVC itself
(data-pvc.yaml) so storageSize can grow. Only for addons created since that
exists: a PVC a StatefulSet made from its template can't be adopted.
*/ -}}
{{- define "kusoaddon.ownsDisk" -}}
{{- $single := list "mysql" "mongodb" "valkey" "rabbitmq" "clickhouse" "meilisearch" "redpanda" "s3" -}}
{{- $orHA := list "postgres" "redis" "nats" -}}
{{- if and (or (has .Values.kind $single) (and (has .Values.kind $orHA) (not .Values.ha))) (not .Values.external) (not .Values.useInstanceAddon) -}}
{{- $name := include "kusoaddon.fullname" . -}}
{{- $pvc := lookup "v1" "PersistentVolumeClaim" .Release.Namespace (printf "data-%s-0" $name) -}}
{{- if $pvc -}}
{{- if eq (get ($pvc.metadata.annotations | default dict) "meta.helm.sh/release-name") .Release.Name -}}true{{- end -}}
{{- else if not (lookup "apps/v1" "StatefulSet" .Release.Namespace $name) -}}
true
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* Size in the StatefulSet's volumeClaimTemplates: immutable, so it stays
       what it was created with while the PVC itself grows. */ -}}
{{- define "kusoaddon.vctStorage" -}}
{{- $sts := dict -}}
{{- if include "kusoaddon.ownsDisk" . -}}
{{- $sts = lookup "apps/v1" "StatefulSet" .Release.Namespace (include "kusoaddon.fullname" .) | default dict -}}
{{- end -}}
{{- if $sts.spec -}}
{{- (index $sts.spec.volumeClaimTemplates 0).spec.resources.requests.storage -}}
{{- else -}}
{{- include "kusoaddon.storageSize" . -}}
{{- end -}}
{{- end -}}

{{/*
Container resources by t-shirt size. Every engine template renders this
via `include "kusoaddon.resources"` instead of `toYaml .Values.resources`
so an addon always lands with requests+limits — without them a datastore
sizes itself off the whole node (Redpanda/Seastar was observed reserving
14GB idle on a 15GB node because nothing capped it).

An explicit .Values.resources wins verbatim (BYO escape hatch). Otherwise
we derive from .Values.size. Requests are deliberately modest (schedulable
on a small node); limits are the real memory ceiling the engine must
respect. memRequestMB / memLimitMB below MUST stay in step with these so
Redpanda's --memory flag matches its cgroup limit.
*/}}
{{- define "kusoaddon.resources" -}}
{{- if .Values.resources -}}
{{- toYaml .Values.resources -}}
{{- else if and (eq .Values.size "tiny") (has .Values.kind (list "postgres" "redis" "valkey" "nats" "mailpit" "meilisearch")) -}}
{{- /* Same 1Gi ceiling as small; only the reservation shrinks. Other
       engines idle above 96Mi and get small (addons.tinyKinds). */ -}}
requests:
  cpu: 50m
  memory: 96Mi
limits:
  cpu: "1"
  memory: 1Gi
{{- else if eq .Values.size "medium" -}}
requests:
  cpu: 250m
  memory: 512Mi
limits:
  cpu: "2"
  memory: 2Gi
{{- else if eq .Values.size "large" -}}
requests:
  cpu: 500m
  memory: 1Gi
limits:
  cpu: "4"
  memory: 4Gi
{{- else -}}
requests:
  cpu: 100m
  memory: 256Mi
limits:
  cpu: "1"
  memory: 1Gi
{{- end -}}
{{- end -}}

{{/*
Redpanda --memory value in whole MB. Seastar pre-reserves this at startup
regardless of load, so it must sit UNDER the container memory limit from
kusoaddon.resources (leave headroom for the entrypoint/rpk sidecar work
and page cache). We target ~75% of the size's memory limit:
  small  → 1Gi limit  → 768M
  medium → 2Gi limit  → 1536M
  large  → 4Gi limit  → 3072M
When a user overrides .Values.resources with a plain Gi/Mi memory limit we
take 75% of it; any other limit shape falls back to the small default.
*/}}
{{- define "kusoaddon.redpandaMemMB" -}}
{{- $lim := "" -}}
{{- if and .Values.resources (kindIs "map" .Values.resources.limits) -}}
{{- $lim = toString (default "" .Values.resources.limits.memory) -}}
{{- end -}}
{{- if regexMatch "^[0-9]+Gi$" $lim -}}
{{- div (mul (int (trimSuffix "Gi" $lim)) 1024 3) 4 -}}
{{- else if regexMatch "^[0-9]+Mi$" $lim -}}
{{- div (mul (int (trimSuffix "Mi" $lim)) 3) 4 -}}
{{- else if .Values.resources -}}
768
{{- else if eq .Values.size "medium" -}}
1536
{{- else if eq .Values.size "large" -}}
3072
{{- else -}}
768
{{- end -}}
{{- end -}}

{{- /*
   PgBouncer ini for the opt-in single-node pooler (postgres-pooler.yaml).
   Context: dict Values, authQuery, externalPooled, backendHost, backendPort.
   The ini is a named template so the ConfigMap body and the pod-template
   checksum below render from one source. pgbouncer.ini is a subPath mount,
   which kubelet never refreshes; without the checksum a config change
   (poolSize, host, TLS mode) updates the ConfigMap and nothing else, and the
   running PgBouncer keeps its old settings until an unrelated restart.
*/ -}}
{{- define "kusoaddon.poolerIni" -}}
[databases]
; * matches whatever dbname the client connects with, routed at the
; backend below — the addon's own StatefulSet Service, or the external
; provider's host when pooler.externalBackend is set.
* = host={{ .backendHost }} port={{ .backendPort }}

[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432
; scram-sha-256, not md5: the addon's stock postgres:16 image
; defaults password_encryption=scram-sha-256, so the role's
; stored verifier is SCRAM. An md5 auth_type + md5 userlist
; can't authenticate to a SCRAM backend — pgbouncer rejects the
; backend login with "wrong password type". With auth_type
; scram-sha-256 and a plaintext-password userlist, pgbouncer
; runs SCRAM both to the client and to the backend.
auth_type = scram-sha-256
auth_file = /etc/pgbouncer/userlist.txt
{{- if .authQuery }}
; auth_query mode (shared cluster-DB pooler): the backend serves many
; per-project roles created/rotated dynamically as projects opt in, so a
; static userlist can't keep up. PgBouncer logs in as auth_user (the
; instance superuser, the only entry in userlist.txt) and looks up each
; client's SCRAM verifier from pg_shadow via auth_query — no pooler
; restart when a new per-project role appears.
; auth_user is the postgres chart's fixed superuser "kuso" (same
; literal the chart stamps into the conn secret + pg_isready probe);
; it's the sole entry rendered into userlist.txt below.
auth_user = kuso
auth_query = SELECT usename, passwd FROM pg_shadow WHERE usename=$1
{{- end }}
pool_mode = transaction
{{- /* Client side of the pooler. Each app pod holds a pgx/libpq pool of its
       own (25 is a common default), so 200 was exhausted by ~8 pods and the
       9th got "no more connections allowed" — a scaling wall unrelated to the
       backend's cap. Client connections are cheap (a few KB each, fd limit is
       1M); the backend pool (default_pool_size) is what actually protects the
       database. */}}
max_client_conn = 1000
{{- /* default_pool_size is backend connections per user/db. 25 suits the
       in-cluster chart (max_connections=100); a managed backend with a
       small cap needs pooler.poolSize, or the pooler itself exhausts the
       provider under load. The reserve pool is ON TOP of the default, so
       it scales down with it (poolSize/4, min 1) rather than pushing the
       total back over the cap. */}}
{{- $poolSize := int (default 25 .Values.pooler.poolSize) }}
default_pool_size = {{ $poolSize }}
reserve_pool_size = {{ if .Values.pooler.poolSize }}{{ max 1 (div $poolSize 4) }}{{ else }}5{{ end }}
{{- /* Global backend caps across every pool of one user / one database.
       The shared instance pooler holds one pool per (tenant role, db), so
       these bound how much of the server one tenant's pools can take. Only
       rendered when set: changing pgbouncer.ini rolls the pooler, which drops
       every tenant's connections, so an upgrade must not change it for
       existing installs. Tenant roles also carry a CONNECTION LIMIT on the
       server, which bounds pooled + DIRECT_URL connections together. */}}
{{- with .Values.pooler.maxUserConnections }}
max_user_connections = {{ int . }}
{{- end }}
{{- with .Values.pooler.maxDbConnections }}
max_db_connections = {{ int . }}
{{- end }}
reserve_pool_timeout = 3
query_wait_timeout = 30
server_idle_timeout = 600
log_connections = 0
log_disconnections = 0
log_pooler_errors = 1
{{- /* "Still apply" below is wrong: PgBouncer drops these, so a client that picks
       its schema with a search_path startup parameter gets the default one
       (docs/ADDON_HA.md, Connection pooler). Correcting the text would restart
       every running pooler; do it with the next change that does. */}}
; transaction pooling rejects any startup parameter it doesn't know, and
; pgx sends both timeouts on every connect — without these, every Go app
; dies with "unsupported startup parameter" the moment it's pooled. The
; values still apply; clients that care set them per session instead.
ignore_startup_parameters = extra_float_digits,search_path,statement_timeout,idle_in_transaction_session_timeout
admin_users = kuso
{{- if .externalPooled }}
; Managed providers (PlanetScale, Neon, RDS) refuse unencrypted backend
; logins. PgBouncer connects in plaintext unless told otherwise, so this
; is required, not a hardening extra. The in-cluster path leaves it unset:
; that backend serves plaintext by default (see spec.tls on the addon).
server_tls_sslmode = {{ default "require" .Values.pooler.serverTLSSslmode }}
{{- end }}
{{- end -}}

{{- /*
Backup CronJob guards, shared by every kind in backup-cronjob.yaml.

startingDeadlineSeconds: a CronJob that misses >100 schedules (long
suspend, control-plane outage) otherwise stops starting Jobs for good.
activeDeadlineSeconds: a dump wedged on a dead connection otherwise holds
the Forbid concurrency slot and silently skips every later night. 6h is
far beyond any dump seen here; it caps the whole Job, retries included.
resources: requests only. A memory limit could OOM-kill a dump that works
today (mongodump / large aws multipart uploads), so none is set.
scratch: the dump is staged under /tmp; an emptyDir keeps it out of the
container's writable layer and is freed with the pod. It sits on the
node's root disk, so it is capped (BLOB-7): a runaway dump gets its pod
evicted (a visible backup failure) instead of putting the node, and every
pod on it, under DiskPressure. The cap is backup.scratchSizeLimit, else
3x the addon's storage size (dump + its encrypted copy, or an RDB plus
its gzip, never reach that). External addons have no local size to go
by, so they stay uncapped unless backup.scratchSizeLimit is set.
*/ -}}
{{- define "kusoaddon.backupStartingDeadline" -}}
startingDeadlineSeconds: 3600
{{- end -}}

{{- define "kusoaddon.backupActiveDeadline" -}}
activeDeadlineSeconds: 21600
{{- end -}}

{{- define "kusoaddon.backupScratchVolume" -}}
{{- $limit := "" -}}
{{- $override := toString ((.Values.backup).scratchSizeLimit | default "") -}}
{{- if regexMatch "^[0-9]+(\\.[0-9]+)?(E|P|T|G|M|K|Ei|Pi|Ti|Gi|Mi|Ki)?$" $override -}}
{{- $limit = $override -}}
{{- else if not .Values.external -}}
{{- $q := include "kusoaddon.storageSize" . -}}
{{- $n := regexFind "^[0-9]+(\\.[0-9]+)?" $q | float64 -}}
{{- $limit = printf "%d%s" (mulf $n 3 | ceil | int) (regexReplaceAll "^[0-9]+(\\.[0-9]+)?" $q "") -}}
{{- end -}}
volumes:
  - name: scratch
    {{- if $limit }}
    emptyDir:
      sizeLimit: {{ $limit }}
    {{- else }}
    emptyDir: {}
    {{- end }}
{{- end -}}

{{- /*
kusoaddon.backupRunState — sets TS, the run's stamp, and defines landed.
The stamp is the Job's, not the attempt's: with a new one per attempt, one
tenant database or bucket that always fails stored a full copy of all the
others each time the Job retried. A retry skips every artifact whose
manifest (written last) is already there under the stamp.

The Job's name ends in its time: minutes for a scheduled run (the CronJob
controller's suffix), seconds for one kuso-server starts. Any other Job keeps
the first attempt's stamp in /tmp, which a restarted container still has.
*/ -}}
{{- define "kusoaddon.backupRunState" -}}
case "${JOB_NAME:-}" in
  *-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) TS=$(date -u -d "@$(( ${JOB_NAME##*-} * 60 ))" +%Y%m%dT%H%M%SZ) ;;
  *-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) TS=$(date -u -d "@${JOB_NAME##*-}" +%Y%m%dT%H%M%SZ) ;;
  *)
    if [ ! -s /tmp/.run-stamp ]; then
      date -u +%Y%m%dT%H%M%SZ > /tmp/.run-stamp.new
      mv /tmp/.run-stamp.new /tmp/.run-stamp
    fi
    TS=$(cat /tmp/.run-stamp) ;;
esac
s3_found() { # <key prefix>: lists it into FOUND, fails when S3 doesn't answer
  for _try in 1 2 3 4 5; do
    _rc=0
    FOUND=$(aws s3 ls --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/$1" 2>/dev/null) || _rc=$?
    # Exit 1 is "no such object".
    [ "${_rc}" -gt 1 ] || return 0
    sleep 3
  done
  return 1
}
# Without an answer (no list permission, or a NetworkPolicy not programmed
# yet) what an earlier attempt stored is unknown: take a stamp of our own
# rather than write over it.
if ! s3_found "${PROJECT}/${ADDON}/${TS}"; then
  NO_LISTING=1
  TS=$(date -u +%Y%m%dT%H%M%SZ)
fi
landed() { # <manifest key>
  [ -z "${NO_LISTING:-}" ] || return 1
  if ! s3_found "$1"; then
    echo "ERROR: S3 stopped answering, so it is unknown whether $1 is there already" >&2
    exit 1
  fi
  printf '%s\n' "${FOUND}" | awk -v k="${1##*/}" '{ sub(/^[^ ]+ +[^ ]+ +[0-9]+ /, "") } $0 == k { f = 1 } END { exit !f }' || return 1
  echo "==> $1 is there from an earlier attempt of this run"
}
{{- end -}}

{{- /*
kusoaddon.backupSealFn — shell function every backup script calls on a
staged artifact before upload. seal FILE sets SHA (digest of the
plaintext: the restore verifies what it applies), BYTES (stored size)
and ENC_JSON (the manifest's encryption entry plus "mac", an HMAC of SHA
under the backup key that the restore checks; "" when unencrypted).

Encrypts in place (BLOB-8) when the addon's key Secret is mounted AND
the image has openssl; an older backup image without openssl uploads
plaintext with a warning rather than failing the backup. The format is
read by server-go/internal/backup/crypt.go and the restore Job's s3_fetch.
Explicit `|| return 1`: callers use `if ! seal`, which disables set -e
inside the function.
*/ -}}
{{- define "kusoaddon.backupSealFn" -}}
seal() {
  SHA=$(sha256sum "$1" | awk '{print $1}') || return 1
  ENC_JSON=""
  if [ -n "${BACKUP_ENCRYPTION_KEY:-}" ]; then
    if command -v openssl >/dev/null 2>&1; then
      openssl enc -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -salt -pass env:BACKUP_ENCRYPTION_KEY -in "$1" -out "$1.enc" || return 1
      mv "$1.enc" "$1" || return 1
      KEYID=$(printf 'kuso-backup-key:%s' "${BACKUP_ENCRYPTION_KEY}" | sha256sum | cut -c1-16)
      MAC=$(printf 'kuso-backup-mac:%s' "${SHA}" | openssl dgst -sha256 -hmac "${BACKUP_ENCRYPTION_KEY}" | awk '{print $NF}') || return 1
      ENC_JSON=$(printf ',"encryption":{"alg":"openssl-aes-256-cbc-pbkdf2-sha256","keyId":"%s"},"mac":"%s"' "${KEYID}" "${MAC}")
    else
      echo "WARNING: backup image has no openssl; uploading $1 unencrypted" >&2
    fi
  fi
  BYTES=$(wc -c < "$1" | tr -d ' ') || return 1
}
{{- end -}}

{{- /*
kusoaddon.backupKeySecretName — per-addon Secret with the backup
encryption key. Mirrored by backup.KeySecretName in server-go.
*/ -}}
{{- define "kusoaddon.s3RootSecretName" -}}
{{- printf "%s-root" (include "kusoaddon.fullname" .) -}}
{{- end -}}

{{- define "kusoaddon.s3ReadOnlySecretName" -}}
{{- printf "%s-readonly" (include "kusoaddon.fullname" .) -}}
{{- end -}}

{{- define "kusoaddon.backupKeySecretName" -}}
{{- printf "%s-backup-key" .Release.Name -}}
{{- end -}}

{{- /*
kusoaddon.backupS3SecretName — the backup storage Secret a CronJob reads.
kuso-backup-s3-<project> (project-scoped key, BLOB-4) when kuso-server has
rendered one into this namespace, else the shared kuso-backup-s3. Mirrored
by kube.ProjectBackupSecretName. lookup is empty under `helm template`,
which keeps the shared name.
*/ -}}
{{- define "kusoaddon.backupS3SecretName" -}}
{{- $scoped := printf "kuso-backup-s3-%s" (.Values.project | default "") -}}
{{- if and .Values.project (lookup "v1" "Secret" .Release.Namespace $scoped) -}}
{{- $scoped -}}
{{- else -}}
kuso-backup-s3
{{- end -}}
{{- end -}}

{{- /*
kusoaddon.backupExtraEnv — env shared by every backup CronJob:
  JOB_NAME               the run's identity (kusoaddon.backupRunState).
  BACKUP_ENCRYPTION_KEY  optional: no Secret → plaintext, as before.
  OWNER_SINCE/OWNER_UID  this addon CR's creation stamp (minus 2 minutes of
                         clock skew) and UID, read with lookup. The prune
                         uses them to leave a deleted same-name
                         predecessor's dumps alone (BLOB-4). Empty when
                         lookup returns nothing (helm template), which
                         keeps the old prune behaviour.
*/ -}}
{{- define "kusoaddon.backupExtraEnv" -}}
{{- $cr := lookup "application.kuso.sislelabs.com/v1alpha1" "KusoAddon" .Release.Namespace .Release.Name -}}
{{- $since := "" -}}
{{- $uid := "" -}}
{{- if and $cr $cr.metadata -}}
{{- with $cr.metadata.creationTimestamp -}}
{{- $since = dateInZone "20060102150405" (toDate "2006-01-02T15:04:05Z07:00" . | dateModify "-2m") "UTC" -}}
{{- end -}}
{{- $uid = $cr.metadata.uid | default "" -}}
{{- end -}}
- { name: JOB_NAME, valueFrom: { fieldRef: { fieldPath: "metadata.labels['batch.kubernetes.io/job-name']" } } }
- { name: OWNER_SINCE, value: {{ $since | quote }} }
- { name: OWNER_UID,   value: {{ $uid | quote }} }
- { name: BACKUP_ENCRYPTION_KEY, valueFrom: { secretKeyRef: { name: {{ include "kusoaddon.backupKeySecretName" . | quote }}, key: key, optional: true } } }
{{- end -}}

{{- define "kusoaddon.backupContainerExtras" -}}
resources:
  requests:
    cpu: 50m
    memory: 128Mi
    ephemeral-storage: 1Gi
  limits:
    memory: 2Gi
volumeMounts:
  - name: scratch
    mountPath: /tmp
{{- end -}}

{{/*
kusoaddon.image renders the main image ref, quoted. Call with
(list $ "<repo>:<tag>"). spec.imagePin (stamped by the server's addon
image updater) appends its digest only while pin.image equals this
exact ref, so changing spec.version drops a stale pin by itself.
*/}}
{{- define "kusoaddon.image" -}}
{{- $root := index . 0 -}}
{{- $ref := index . 1 -}}
{{- $pin := $root.Values.imagePin | default dict -}}
{{- if and (eq ($pin.image | default "") $ref) ($pin.digest | default "") -}}
{{- printf "%s@%s" $ref $pin.digest | quote -}}
{{- else -}}
{{- $ref | quote -}}
{{- end -}}
{{- end -}}

{{- /*
kusoaddon.adminPassword: the DB superuser password for an addon created with
spec.appRole (call with (list $ <fullname> <existing StatefulSet>)). Reused
from <fullname>-admin. A StatefulSet whose admin Secret is gone already holds
a superuser initialised with the lost password, and appRole on an addon that
predates it would never run the init script, so both refuse rather than mint
a password nothing matches. Empty without appRole.
*/ -}}
{{- define "kusoaddon.adminPassword" -}}
{{- $root := index . 0 -}}
{{- $name := index . 1 -}}
{{- $sts := index . 2 -}}
{{- if $root.Values.appRole -}}
{{- $existing := lookup "v1" "Secret" $root.Release.Namespace (printf "%s-admin" $name) -}}
{{- if and $existing $existing.data (index $existing.data "ADMIN_PASSWORD") -}}
{{- index $existing.data "ADMIN_PASSWORD" | b64dec -}}
{{- else if $sts -}}
{{- fail (include "kusoaddon.lostSecret" (list $root (printf "%s-admin" $name))) -}}
{{- else -}}
{{- randAlphaNum 32 -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /*
Image of a single-node postgres, without digest. The variant references must
match addons.postgresVariants (kuso-server), which stamps the digest of the
same reference into spec.imagePin when the addon is created. The minor tags
are fixed on purpose: raising one here restarts live databases onto it.
*/ -}}
{{- define "kusoaddon.postgresRef" -}}
{{- $major := include "kusoaddon.pgMajor" . -}}
{{- if eq (.Values.variant | default "") "pgvector" -}}
pgvector/pgvector:pg{{ $major }}
{{- else if and (eq (.Values.variant | default "") "postgis") (not (include "kusoaddon.postgisLegacy" .)) -}}
postgis/postgis:{{ $major }}-3.6
{{- else -}}
postgres:{{ .Values.version | default "16" }}
{{- end -}}
{{- end -}}

{{- /*
kusoaddon.postgisLegacy: non-empty for a single-node postgis addon whose
StatefulSet already runs a plain postgres image (v0.53.1 and earlier rendered
postgis that way). Its PVC may sit on an arm64 node, and postgis/postgis is
amd64-only, so such an addon keeps its image and gets no arch pin.
*/ -}}
{{- define "kusoaddon.postgisLegacy" -}}
{{- if and (eq .Values.kind "postgres") (eq (.Values.variant | default "") "postgis") (not .Values.ha) -}}
{{- $sts := lookup "apps/v1" "StatefulSet" .Release.Namespace (include "kusoaddon.fullname" .) -}}
{{- range ((($sts.spec | default dict).template | default dict).spec | default dict).containers | default list -}}
{{- if and (eq .name "postgres") .image (not (hasPrefix "postgis/postgis:" .image)) -}}true{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "kusoaddon.variantExtension" -}}
{{- get (dict "pgvector" "vector" "postgis" "postgis") (.Values.variant | default "") -}}
{{- end -}}

{{- /*
kusoaddon.lostSecret: what to tell somebody whose addon lost a generated
Secret (call with (list $ <secret>)). Its value is in use by the running
datastore, so rendering a new one would lock everybody out; kuso-server puts
the old one back.
*/ -}}
{{- define "kusoaddon.lostSecret" -}}
{{- $root := index . 0 -}}
{{- $project := $root.Values.project | default "" -}}
{{- printf "Secret %s/%s is missing and its value can't be generated again. kuso puts it back by itself; to do it now run: kuso project addon repair-password %s %s" $root.Release.Namespace (index . 1) $project (trimPrefix (printf "%s-" $project) $root.Release.Name) -}}
{{- end -}}

{{- /* kusoaddon.keptSecret fails the render when an addon that is running
       has lost a generated Secret: (list $ <fullname> <secret>). */ -}}
{{- define "kusoaddon.keptSecret" -}}
{{- $root := index . 0 -}}
{{- if and (lookup "apps/v1" "StatefulSet" $root.Release.Namespace (index . 1)) (not (lookup "v1" "Secret" $root.Release.Namespace (index . 2))) -}}
{{- fail (include "kusoaddon.lostSecret" (list $root (index . 2))) -}}
{{- end -}}
{{- end -}}

{{- /* kusoaddon.adminSecret renders <fullname>-admin: (list $ <fullname> <user> <password>). */ -}}
{{- define "kusoaddon.adminSecret" -}}
{{- $root := index . 0 -}}
{{- $name := index . 1 -}}
apiVersion: v1
kind: Secret
metadata:
  name: {{ printf "%s-admin" $name }}
  annotations:
    # Lives as long as the data PVC, like the conn Secret.
    helm.sh/resource-policy: keep
  labels:
    {{- include "kusoaddon.labels" $root | nindent 4 }}
    kuso.sislelabs.com/role: db-admin
type: Opaque
data:
  ADMIN_USER: {{ index . 2 | b64enc | quote }}
  ADMIN_PASSWORD: {{ index . 3 | b64enc | quote }}
{{- end -}}

{{- /* Postgres major the addon runs, from its version tag ("16.4" -> 16). */ -}}
{{- define "kusoaddon.pgMajor" -}}
{{- regexFind "^[0-9]+" (toString (.Values.version | default "16")) -}}
{{- end -}}

{{- /* Whether the addon gets a WAL archiver (postgres-pitr.yaml). */ -}}
{{- define "kusoaddon.pitrOn" -}}
{{- if and (eq .Values.kind "postgres") (not .Values.external) (not .Values.useInstanceAddon) (((.Values.backup).pitr).enabled) (has (include "kusoaddon.pgMajor" .) (list "16" "17" "18")) }}true{{ end -}}
{{- end -}}

{{- /* WAL a dead archiver's slot may hold on the database volume: a fifth of
       it, at least 512MB, never more than half. */ -}}
{{- define "kusoaddon.pitrSlotKeepMB" -}}
{{- $q := include "kusoaddon.storageSize" . -}}
{{- $n := regexFind "^[0-9]+(\\.[0-9]+)?" $q | float64 -}}
{{- $u := regexReplaceAll "^[0-9]+(\\.[0-9]+)?" $q "" -}}
{{- $per := get (dict "Ki" 0.000977 "Mi" 1.0 "Gi" 1024.0 "Ti" 1048576.0 "Pi" 1073741824.0 "Ei" 1099511627776.0 "K" 0.00095 "M" 0.95 "G" 953.0 "T" 953674.0 "P" 953674316.0 "E" 953674316406.0 "" 0.00000095) $u -}}
{{- $mb := mulf $n $per | int -}}
{{- min (max 512 (div $mb 5)) (max 64 (div $mb 2)) -}}
{{- end -}}

{{- /* Bytes JetStream may store: 90% of the disk. A disk too small for that
       to reach the 1GB every addon used to get keeps 1GB, or the whole disk. */ -}}
{{- define "kusoaddon.natsStoreLimit" -}}
{{- $q := include "kusoaddon.storageSize" . -}}
{{- $n := regexFind "^[0-9]+(\\.[0-9]+)?" $q | float64 -}}
{{- $u := regexReplaceAll "^[0-9]+(\\.[0-9]+)?" $q "" -}}
{{- $per := get (dict "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "Pi" 1125899906842624.0 "Ei" 1152921504606846976.0 "K" 1e3 "M" 1e6 "G" 1e9 "T" 1e12 "P" 1e15 "E" 1e18 "" 1.0) $u -}}
{{- $disk := mulf $n $per -}}
{{- maxf (mulf $disk 0.9) (minf $disk 1073741824.0) | int64 -}}
{{- end -}}

{{- /* kusoaddon.pitrRestoreInit: the init containers that fill a restored
       addon's empty volume. Everything volatile (image, Secret names) is
       stamped into spec.restoreFrom at create, so no release or settings
       change ever edits this pod template. Two fetch/recover rounds: the
       second runs only when the target is past the last archived commit.
       Secret refs are optional because a finished restore must keep
       starting after the source is gone. */ -}}
{{- define "kusoaddon.pitrRestoreInit" -}}
{{- $r := .Values.restoreFrom -}}
{{- $name := include "kusoaddon.fullname" . -}}
{{- $pg := include "kusoaddon.image" (list $ (include "kusoaddon.postgresRef" .)) -}}
{{- range $i, $round := list "" "-again" }}
- name: pitr-fetch{{ $round }}
  image: {{ $r.image | quote }}
  {{- include "kusoaddon.containerSecurityContext" $ | nindent 2 }}
  imagePullPolicy: {{ ternary "IfNotPresent" "Always" (contains "@sha256:" (toString $r.image)) }}
  command: ["bash", "/scripts/pitr-fetch.sh"]
  env:
    - { name: RESTORE_ID, value: {{ $r.id | quote }} }
    - { name: PITR_PREFIX, value: {{ $r.prefix | quote }} }
    - { name: GEN, value: {{ $r.generation | quote }} }
    - { name: BASE, value: {{ $r.base | quote }} }
    - { name: TARGET, value: {{ $r.targetTime | quote }} }
    - { name: PG_MAJOR, value: {{ include "kusoaddon.pgMajor" $ | quote }} }
    - { name: BUCKET_OVERRIDE, value: {{ $r.bucket | default "" | quote }} }
    - { name: S3_DIR, value: /etc/pitr/s3 }
    - { name: KEY_FILE, value: /etc/pitr/key/key }
    - { name: PGDATA, value: /var/lib/postgresql/data/pgdata }
    - { name: WORK, value: /tmp/pitr }
    {{- if $i }}
    - { name: ONLY_IF_REPLAY_TO_END, value: "1" }
    {{- end }}
  resources:
    requests:
      cpu: 100m
      memory: 128Mi
    limits:
      cpu: "2"
      memory: 1Gi
  volumeMounts:
    - { name: data, mountPath: /var/lib/postgresql/data }
    - { name: restore-tmp, mountPath: /tmp }
    - { name: restore-scripts, mountPath: /scripts, readOnly: true }
    - { name: restore-key, mountPath: /etc/pitr/key, readOnly: true }
    - { name: restore-s3, mountPath: /etc/pitr/s3, readOnly: true }
- name: pitr-recover{{ $round }}
  image: {{ $pg }}
  {{- include "kusoaddon.containerSecurityContext" $ | nindent 2 }}
  command: ["bash", "/scripts/pitr-recover.sh"]
  env:
    - { name: RESTORE_ID, value: {{ $r.id | quote }} }
    - { name: TARGET, value: {{ $r.targetTime | quote }} }
    - { name: PG_MAJOR, value: {{ include "kusoaddon.pgMajor" $ | quote }} }
    - { name: PGDATA, value: /var/lib/postgresql/data/pgdata }
    - { name: POSTGRES_DB, value: {{ $.Values.database | default $.Values.project | quote }} }
    - { name: SUPERUSER, value: {{ ternary "postgres" "kuso" (eq (toString $.Values.appRole) "true") }} }
    - name: CONN_PASSWORD
      valueFrom: { secretKeyRef: { name: {{ include "kusoaddon.connSecretName" $ }}, key: POSTGRES_PASSWORD } }
    {{- if $.Values.appRole }}
    - name: ADMIN_PASSWORD
      valueFrom: { secretKeyRef: { name: {{ printf "%s-admin" $name }}, key: ADMIN_PASSWORD } }
    {{- end }}
  resources:
    {{- include "kusoaddon.resources" $ | nindent 4 }}
  volumeMounts:
    - { name: data, mountPath: /var/lib/postgresql/data }
    - { name: restore-tmp, mountPath: /tmp }
    - { name: restore-scripts, mountPath: /scripts, readOnly: true }
{{- end }}
{{- end -}}

{{- define "kusoaddon.pitrRestoreVolumes" -}}
- name: restore-tmp
  emptyDir:
    sizeLimit: 1Gi
- name: restore-scripts
  configMap:
    name: {{ printf "%s-restore" (include "kusoaddon.fullname" .) | quote }}
- name: restore-key
  secret:
    secretName: {{ .Values.restoreFrom.keySecret | quote }}
    defaultMode: 0440
    optional: true
- name: restore-s3
  secret:
    secretName: {{ .Values.restoreFrom.s3Secret | quote }}
    defaultMode: 0440
    optional: true
{{- end -}}

{{- /* The kuso-backup image every backup CronJob runs. The jobs get DB
       passwords, S3 credentials and the backup key, so a release pins it:
       hack/release.sh rewrites the line below to the release's tag@digest
       (it must stay alone on its line). The :latest value only exists in
       an unreleased tree. .Values.backup.image still overrides. */ -}}
{{- define "kusoaddon.backupImageDefault" -}}
ghcr.io/sislelabs/kuso-backup:v0.62.0@sha256:6e6b1cafa4024cd2aaa2a0dfdbb06b23b1d1e1d1e2f2994f176e596335bbda82
{{- end }}

{{- define "kusoaddon.backupImage" -}}
{{- default (include "kusoaddon.backupImageDefault" .) (.Values.backup).image -}}
{{- end }}

{{- /* A digest never changes, so a cached copy is correct; a tag must be
       re-pulled or each node keeps whatever it cached first (after the
       pg_dump-18 rebuild, two of three nodes kept the pg16 image). */ -}}
{{- define "kusoaddon.backupImagePullPolicy" -}}
{{- if contains "@sha256:" (include "kusoaddon.backupImage" .) }}IfNotPresent{{ else }}Always{{ end -}}
{{- end }}
