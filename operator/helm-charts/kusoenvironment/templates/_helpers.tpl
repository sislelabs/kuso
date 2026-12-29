{{- define "kusoenvironment.fullname" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* The name of one mounted file inside its volume, from its path. */}}
{{- define "kusoenvironment.fileKey" -}}
f{{ sha256sum . | trunc 12 }}
{{- end -}}

{{- define "kusoenvironment.labels" -}}
app.kubernetes.io/name: kusoenvironment
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
kuso.sislelabs.com/project: {{ .Values.project | default "unknown" | quote }}
kuso.sislelabs.com/service: {{ (.Values.workloadLabels).service | default .Values.service | default "unknown" | quote }}
kuso.sislelabs.com/env-kind: {{ (.Values.workloadLabels).kind | default .Values.kind | default "production" | quote }}
{{- end }}

{{- define "kusoenvironment.selectorLabels" -}}
app.kubernetes.io/name: kusoenvironment
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
kusoenvironment.waitForAddonsScript — body of the wait-for-addons initContainer.
An older copy of server-go/internal/releaserun/releaserun.go
(waitForAddonsScript), for envs from before spec.waitScript. Never change it: that restarts every app that still has it.
*/}}
{{- define "kusoenvironment.waitForAddonsScript" -}}
set -u
# host_port_from_url <url> -> prints "host port" parsed from a
# scheme://[user[:pass]]@host[:port]/... connection string, or nothing.
host_port_from_url() {
  u=$1
  # NATS HA seeds are comma-separated (nats://a@h1,nats://a@h2); keep
  # only the first seed so the rest of the parse sees one authority.
  first=$(printf '%s' "$u" | sed -e 's#,.*$##')
  # drop the scheme.
  rest=$(printf '%s' "$first" | sed -e 's#^[a-zA-Z][a-zA-Z0-9+.-]*://##')
  # authority is everything before the first / or ? (the path/query).
  authority=$(printf '%s' "$rest" | sed -e 's#[/?].*$##')
  # strip userinfo up to the LAST @ (passwords can contain @, e.g.
  # postgres://user:p@ss@host:5432) so we keep only host[:port].
  case "$authority" in
    *@*) hostport=$(printf '%s' "$authority" | sed -e 's#^.*@##') ;;
    *)   hostport=$authority ;;
  esac
  host=$(printf '%s' "$hostport" | sed -e 's#:.*$##')
  port=$(printf '%s' "$hostport" | sed -n 's#^[^:]*:\([0-9][0-9]*\).*$#\1#p')
  [ -z "$host" ] && return 0
  printf '%s %s' "$host" "$port"
}

wait_one() {
  name=$1; host=$2; port=$3
  [ -z "$host" ] && return 0
  [ -z "$port" ] && port=$4
  echo "wait-for-addons: waiting for $name at $host:$port"
  # WAIT_FOR_ADDONS_ATTEMPTS counts the 2s slots of the old fixed retry;
  # callers size their budget with it, so it still means attempts x 2s.
  budget=$(( ${WAIT_FOR_ADDONS_ATTEMPTS:-60} * 2 ))
  deadline=$(( $(date +%s) + budget ))
  while :; do
    # A fresh pod's first SYN is often dropped until its network policy
    # is programmed; a short timeout and a quick retry get through as
    # soon as it is, instead of sitting out a 2s timeout plus a 2s sleep.
    if nc -z -w 1 "$host" "$port" 2>/dev/null; then
      echo "wait-for-addons: $name reachable at $host:$port"
      return 0
    fi
    [ "$(date +%s)" -lt "$deadline" ] || break
    sleep 0.25
  done
  echo "wait-for-addons: $name at $host:$port not reachable after ${budget}s" >&2
  return 1
}

# One background probe per addon: the wait is the slowest addon, not the sum.
pids=""
if [ -n "${DATABASE_URL:-}" ]; then
  set -- $(host_port_from_url "$DATABASE_URL"); wait_one postgres "${1:-}" "${2:-}" 5432 & pids="$pids $!"
fi
if [ -n "${REDIS_URL:-}" ]; then
  set -- $(host_port_from_url "$REDIS_URL"); wait_one redis "${1:-}" "${2:-}" 6379 & pids="$pids $!"
fi
if [ -n "${NATS_URL:-}" ]; then
  set -- $(host_port_from_url "$NATS_URL"); wait_one nats "${1:-}" "${2:-}" 4222 & pids="$pids $!"
fi
rc=0
for pid in $pids; do
  wait "$pid" || rc=1
done
# Strict (default): a present addon that never answers is a failure — the
# release Job runs with backoffLimit 0 and wants a clear verdict, not a
# migration attempted against nothing. Soft (WAIT_FOR_ADDONS_SOFT=1): app
# pods. Some apps hold a DATABASE_URL/REDIS_URL they only touch lazily, or
# one that is plain wrong yet has never stopped them running; turning that
# into a hard block would fail a rollout that used to succeed. Warn loudly
# and hand over to the app, which knows whether it can live without it.
if [ "$rc" -ne 0 ] && [ "${WAIT_FOR_ADDONS_SOFT:-}" = "1" ]; then
  echo "wait-for-addons: not every addon answered — starting the app anyway (WAIT_FOR_ADDONS_SOFT=1)" >&2
  exit 0
fi
exit $rc
{{- end -}}

{{/*
kusoenvironment.waitForAddonsScript2 — the same for spec.waitScript 2. Copied VERBATIM from
releaserun.go; TestWaitForAddonsScript_ChartMatchesGo fails the build if the
two drift. Every env has it once it has deployed: change it under a new number.
*/}}
{{- define "kusoenvironment.waitForAddonsScript2" -}}
set -u
# default_port <scheme> <port when there is no scheme> -> the port a URL
# without one means, or nothing when that is not known.
default_port() {
  case "${1%%+*}" in
    '')                            printf '%s' "$2" ;;
    postgres|postgresql|postgis)   echo 5432 ;;
    mysql|mysql2|mariadb)          echo 3306 ;;
    mongodb)                       [ "$1" = mongodb ] && echo 27017 ;;
    sqlserver|mssql)               echo 1433 ;;
    redis|rediss|valkey|valkeys)   echo 6379 ;;
    nats|tls)                      echo 4222 ;;
  esac
}

# host_port_from_url <url> <port when there is no scheme> -> prints
# "host port" parsed from a scheme://[user[:pass]]@host[:port]/... connection
# string, or nothing when there is no host and port to wait for (a SQLite
# file, a mongodb+srv:// name).
host_port_from_url() {
  u=$1
  case "$u" in
    *://*) scheme=$(printf '%s' "${u%%://*}" | tr 'A-Z' 'a-z') ;;
    file:*|sqlite:*|*=*|*'('*) return 0 ;; # a file or a driver's own DSN
    *) scheme= ;;
  esac
  # drop the scheme.
  rest=$(printf '%s' "$u" | sed -e 's#^[a-zA-Z][a-zA-Z0-9+.-]*://##')
  # authority is everything before the first / or ? (the path/query).
  authority=$(printf '%s' "$rest" | sed -e 's#[/?].*$##')
  # strip userinfo up to the LAST @ (passwords can contain @, e.g.
  # postgres://user:p@ss@host:5432) so we keep only host[:port].
  case "$authority" in
    *@*) hostport=$(printf '%s' "$authority" | sed -e 's#^.*@##') ;;
    *)   hostport=$authority ;;
  esac
  # Several hosts are comma-separated (nats://a@h1,nats://a@h2): wait for
  # the first. Only now, a password can hold a comma too.
  hostport=${hostport%%,*}
  case "$hostport" in
    \[*\]*) # [IPv6]:port
      host=${hostport#\[}; host=${host%%\]*}
      port=$(printf '%s' "${hostport##*\]}" | sed -n 's#^:\([0-9][0-9]*\).*$#\1#p') ;;
    *)
      host=$(printf '%s' "$hostport" | sed -e 's#:.*$##')
      port=$(printf '%s' "$hostport" | sed -n 's#^[^:]*:\([0-9][0-9]*\).*$#\1#p') ;;
  esac
  [ -z "$port" ] && port=$(default_port "$scheme" "$2")
  { [ -z "$host" ] || [ -z "$port" ]; } && return 0
  printf '%s %s' "$host" "$port"
}

wait_one() {
  name=$1; host=$2; port=$3
  [ -z "$host" ] && return 0
  echo "wait-for-addons: waiting for $name at $host:$port"
  # WAIT_FOR_ADDONS_ATTEMPTS counts the 2s slots of the old fixed retry;
  # callers size their budget with it, so it still means attempts x 2s.
  budget=$(( ${WAIT_FOR_ADDONS_ATTEMPTS:-60} * 2 ))
  deadline=$(( $(date +%s) + budget ))
  while :; do
    # A fresh pod's first SYN is often dropped until its network policy
    # is programmed; a short timeout and a quick retry get through as
    # soon as it is, instead of sitting out a 2s timeout plus a 2s sleep.
    if nc -z -w 1 "$host" "$port" 2>/dev/null; then
      echo "wait-for-addons: $name reachable at $host:$port"
      return 0
    fi
    [ "$(date +%s)" -lt "$deadline" ] || break
    sleep 0.25
  done
  echo "wait-for-addons: $name at $host:$port not reachable after ${budget}s" >&2
  return 1
}

# One background probe per addon: the wait is the slowest addon, not the sum.
pids=""
if [ -n "${DATABASE_URL:-}" ]; then
  set -- $(host_port_from_url "$DATABASE_URL" 5432); wait_one postgres "${1:-}" "${2:-}" & pids="$pids $!"
fi
if [ -n "${REDIS_URL:-}" ]; then
  set -- $(host_port_from_url "$REDIS_URL" 6379); wait_one redis "${1:-}" "${2:-}" & pids="$pids $!"
fi
if [ -n "${NATS_URL:-}" ]; then
  set -- $(host_port_from_url "$NATS_URL" 4222); wait_one nats "${1:-}" "${2:-}" & pids="$pids $!"
fi
rc=0
for pid in $pids; do
  wait "$pid" || rc=1
done
# Strict (default): a present addon that never answers is a failure — the
# release Job runs with backoffLimit 0 and wants a clear verdict, not a
# migration attempted against nothing. Soft (WAIT_FOR_ADDONS_SOFT=1): app
# pods. Some apps hold a DATABASE_URL/REDIS_URL they only touch lazily, or
# one that is plain wrong yet has never stopped them running; turning that
# into a hard block would fail a rollout that used to succeed. Warn loudly
# and hand over to the app, which knows whether it can live without it.
if [ "$rc" -ne 0 ] && [ "${WAIT_FOR_ADDONS_SOFT:-}" = "1" ]; then
  echo "wait-for-addons: not every addon answered — starting the app anyway (WAIT_FOR_ADDONS_SOFT=1)" >&2
  exit 0
fi
exit $rc
{{- end -}}

{{/*
"true" when the env's Ingress routes to the activator: it sleeps, is
stopped, or is in maintenance (pods keep running; only routing changes).
activatorBypass only covers sleeping: a stopped or maintenance env must not
reach its pods because the activator is down.
*/}}
{{- define "kusoenvironment.useActivator" -}}
{{- if or .Values.stopped (and .Values.maintenance .Values.maintenance.enabled) (and (not .Values.activatorBypass) (or (and .Values.sleep .Values.sleep.enabled) .Values.autoSleep)) -}}true{{- end -}}
{{- end -}}

{{/*
Ingress backend Service for sleep/stop/maintenance routing. In the activator's own
namespace that's kuso-activator itself; elsewhere it's the per-env
ExternalName mirror rendered by activator-service.yaml.
*/}}
{{- define "kusoenvironment.activatorService" -}}
{{- if eq .Release.Namespace "kuso" -}}
kuso-activator
{{- else -}}
{{- printf "%s-activator" (include "kusoenvironment.fullname" . | trunc 53 | trimSuffix "-") -}}
{{- end -}}
{{- end -}}

{{/*
Replica floor: the fewest pods the env runs in steady state. With the
HPA on that's autoscaling.minReplicas (the HPA owns spec.replicas),
otherwise replicaCount. The PDB and topology spread both key on it.
*/}}
{{- define "kusoenvironment.minReplicas" -}}
{{- if and .Values.autoscaling .Values.autoscaling.enabled -}}
{{- int (default 1 .Values.autoscaling.minReplicas) -}}
{{- else -}}
{{- int .Values.replicaCount -}}
{{- end -}}
{{- end -}}

{{/*
kusoenvironment.liveReplicas — spec.replicas for an env whose HPA owns the
count, or "" to leave the field out.

Once a release's manifest has had the field (a fixed scale, the pre-build
hold, a stop), leaving it out makes helm's three-way patch null it and the
apiserver default it to 1: a service at 5 pods dropped to 1 when autoscaling
was turned on. So such a Deployment keeps the field for as long as the HPA
is on, tracking the live count, and an annotation remembers it. One that
never had it (HPA there, no annotation) stays without.

An env the scaler put to sleep renders 0: its CR is marked before its
Deployment reaches 0, and the live count read in between would wake it.

Needs lookup, so the KusoEnvironment watch sets dryRunOption: server.
*/}}
{{- define "kusoenvironment.liveReplicas" -}}
{{- if and (.Values.autoscaling | default dict).enabled (.Values.image | default dict).repository (not .Values.stopped) -}}
{{- $name := include "kusoenvironment.fullname" . -}}
{{- $dep := lookup "apps/v1" "Deployment" .Release.Namespace $name -}}
{{- if $dep -}}
{{- $hpa := lookup "autoscaling/v2" "HorizontalPodAutoscaler" .Release.Namespace $name -}}
{{- $follows := eq (get ($dep.metadata.annotations | default dict) "kuso.sislelabs.com/replicas-follow-live") "true" -}}
{{- if or $follows (not $hpa) -}}
{{- $live := int $dep.spec.replicas -}}
{{- $cr := lookup "application.kuso.sislelabs.com/v1alpha1" "KusoEnvironment" .Release.Namespace .Release.Name | default dict -}}
{{- if hasKey ((($cr).metadata).annotations | default dict) "kuso.sislelabs.com/pre-sleep-replicas" -}}
0
{{- else if and $hpa (gt $live 0) -}}
{{- $live -}}
{{- else if gt $live 0 -}}
{{- max $live (int .Values.autoscaling.minReplicas) -}}
{{- else -}}
{{- max 1 (int .Values.replicaCount) (int .Values.autoscaling.minReplicas) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
kusoenvironment.envVars — .Values.envVars minus entries whose valueFrom
names no source. The CRD schema declares only valueFrom.secretKeyRef, so
the apiserver prunes a configMapKeyRef/fieldRef written through the API to
`valueFrom: {}`, which Deployment validation rejects: the env's whole helm
upgrade failed on every reconcile. Such an entry could never resolve, so
dropping it leaves running pods as they were. Returns JSON (fromJsonArray).
*/}}
{{- define "kusoenvironment.envVars" -}}
{{- $out := list }}
{{- range (.Values.envVars | default list) }}
{{- if not (and (kindIs "map" .) (kindIs "map" .valueFrom) (eq (len .valueFrom) 0)) }}
{{- $out = append $out . }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{/*
kusoenvironment.volumes — .Values.volumes minus entries the apiserver
would reject: a name that isn't a DNS-1123 label, an empty mountPath, or
a duplicate name/mountPath. Any one of those used to fail the env's whole
helm upgrade, freezing every later change to the env until someone found
the bad entry. A rejected entry could never have been mounted, so dropping
it leaves running pods exactly as they were. The server validates on
write; this covers CRs written around it. Returns JSON (fromJsonArray).
*/}}
{{- /* Usable files (JSON). The server validates them on write; the checks here
       keep a CR written around it from mounting one path twice or over a
       volume, which the apiserver refuses. */ -}}
{{- define "kusoenvironment.files" -}}
{{- $out := list }}
{{- $paths := dict }}
{{- range (include "kusoenvironment.volumes" . | fromJsonArray) }}
{{- $_ := set $paths (toString .mountPath) true }}
{{- end }}
{{- range (.Values.files | default list) }}
{{- if kindIs "map" . }}
{{- $path := toString (default "" .path) }}
{{- if and (regexMatch "^/[A-Za-z0-9._@+/-]{1,254}$" $path) (not (hasKey $paths $path)) (or (not .secret) .secretKey) }}
{{- $_ := set $paths $path true }}
{{- $mode := 292 }}
{{- if and .mode (regexMatch "^[0-9]{1,3}$" (toString .mode)) }}{{ $mode = int (toString .mode) }}{{ end }}
{{- $out = append $out (dict "path" $path "content" (toString (default "" .content)) "secret" (toString (default "" .secret)) "secretKey" (toString (default "" .secretKey)) "mode" $mode) }}
{{- end }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- define "kusoenvironment.volumes" -}}
{{- $out := list }}
{{- $names := dict }}
{{- $paths := dict }}
{{- range (.Values.volumes | default list) }}
{{- if kindIs "map" . }}
{{- $name := toString (default "" .name) }}
{{- $path := toString (default "" .mountPath) }}
{{- if and (regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" $name) $path (not (hasKey $names $name)) (not (hasKey $paths $path)) }}
{{- $_ := set $names $name true }}
{{- $_ := set $paths $path true }}
{{- $out = append $out . }}
{{- end }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- /* Per-service ingress limits (templates/ingress-limits.yaml).

       limitsOn is "true" only when the operator has switched the feature
       on (ingressLimitsEnabled, set from its KUSO_INGRESS_LIMITS env via
       watches.yaml overrideValues) and the Ingress is a Traefik one. The
       switch exists because the Middleware needs traefik.io RBAC on the
       operator: without it the whole release fails, and an Ingress that
       names a missing Middleware loses its router. The API check covers
       a cluster whose Traefik was installed without its CRDs. */ -}}
{{- define "kusoenvironment.limitsOn" -}}
{{- if and (eq (toString .Values.ingressLimitsEnabled) "true") (eq (toString .Values.ingressClassName) "traefik") (.Capabilities.APIVersions.Has "traefik.io/v1alpha1/Middleware") -}}true{{- end -}}
{{- end -}}

{{- /* TLS Secret of one host. The primary keeps the pre-custom-domain name. */ -}}
{{- define "kusoenvironment.tlsSecretName" -}}
{{- if eq .host .ctx.Values.host -}}
{{- printf "%s-tls" (include "kusoenvironment.fullname" .ctx) -}}
{{- else -}}
{{- printf "%s-tls-extra-%s" (include "kusoenvironment.fullname" .ctx) (regexReplaceAll "[^a-z0-9-]" (lower .host) "-") -}}
{{- end -}}
{{- end -}}

{{- define "kusoenvironment.ingressBackend" -}}
backend:
  service:
    {{- if include "kusoenvironment.useActivator" . }}
    name: {{ include "kusoenvironment.activatorService" . }}
    port:
      number: 80
    {{- else }}
    name: {{ include "kusoenvironment.fullname" . }}
    port:
      name: http
    {{- end }}
{{- end -}}

{{- /* Usable domainRoutes (JSON): entries for hosts the env serves, first
       one per host. The server validates every field on write; the checks
       here keep a CR written around it from putting anything else into a
       Traefik rule or Middleware. An unusable path drops the whole host
       rather than serving it at "/". */ -}}
{{- define "kusoenvironment.routes" -}}
{{- $out := list -}}
{{- $seen := dict -}}
{{- $hosts := list -}}
{{- range .hosts -}}{{- $hosts = append $hosts (lower .) -}}{{- end -}}
{{- range (.ctx.Values.domainRoutes | default list) -}}
{{- if kindIs "map" . -}}
{{- $host := lower (toString (default "" .host)) -}}
{{- $path := toString (default "" .path) -}}
{{- if and (has $host $hosts) (not (hasKey $seen $host)) -}}
{{- $_ := set $seen $host true -}}
{{- $to := toString (default "" .redirectTo) -}}
{{- $headers := dict -}}
{{- range $n, $v := (.headers | default dict) -}}
{{- if and (regexMatch "^[A-Za-z0-9-]{1,128}$" $n) (regexMatch "^[ -~]+$" (toString $v)) -}}{{- $_ := set $headers $n (toString $v) -}}{{- end -}}
{{- end -}}
{{- if not (regexMatch "^[a-z0-9.-]{1,253}$" $to) -}}{{- $to = "" -}}{{- end -}}
{{- $out = append $out (dict "host" $host "path" $path "ok" (regexMatch "^(/[A-Za-z0-9._~-]+)*$" $path) "stripPath" (eq (toString .stripPath) "true") "redirectTo" $to "headers" $headers) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- define "kusoenvironment.limitsBase" -}}
{{- $full := include "kusoenvironment.fullname" . -}}
{{- if gt (len $full) 52 -}}
{{- printf "%s-%s" ($full | trunc 43 | trimSuffix "-") (sha256sum $full | trunc 8) -}}
{{- else -}}
{{- $full -}}
{{- end -}}
{{- end -}}

{{- /* Comma-separated Traefik references for the Ingress annotation;
       empty when nothing is limited. */ -}}
{{- define "kusoenvironment.limitMiddlewares" -}}
{{- $refs := list -}}
{{- if include "kusoenvironment.limitsOn" . -}}
{{- $l := .Values.requestLimits | default dict -}}
{{- $base := printf "%s-%s" .Release.Namespace (include "kusoenvironment.limitsBase" .) -}}
{{- if gt (int ($l.maxConcurrent | default 0)) 0 -}}
{{- $refs = append $refs (printf "%s-inflight@kubernetescrd" $base) -}}
{{- end -}}
{{- if gt (int ($l.ratePerSecond | default 0)) 0 -}}
{{- $refs = append $refs (printf "%s-ratelimit@kubernetescrd" $base) -}}
{{- end -}}
{{- end -}}
{{- join "," $refs -}}
{{- end -}}

{{- /* Label key a pod carries when it mounts an addon's conn Secret, keyed
       by a hash because a conn Secret name can exceed the 63-char label
       name limit. MUST stay byte-identical to kusoaddon.subscriberKey: the
       addon's NetworkPolicy admits pods carrying this key. */ -}}
{{- define "kusoenvironment.subscriberKey" -}}
{{- printf "conn.kuso.sislelabs.com/%s" (sha256sum . | trunc 20) -}}
{{- end -}}

{{- /* Env identity + addon-subscription labels for the pod template.
       Rendered only once kuso-server has stamped spec.envScope, so an
       upgrade alone changes no pod template (no fleet-wide restart);
       the labels land with the env's next write. */ -}}
{{- /* An s3 addon's <name>-readonly Secret (what previews mount, BLOB-2)
       subscribes to the addon exactly like <name>-conn. Mirrored by
       kube.EnvIsolationLabels for Jobs the server creates. */ -}}
{{- define "kusoenvironment.isolationLabels" -}}
{{- if .Values.envScope -}}
kuso.sislelabs.com/env: {{ .Values.envScope | quote }}
{{- $conns := dict }}
{{- range (.Values.envFromSecrets | default list) }}
{{- $n := toString . }}
{{- if hasSuffix "-readonly" $n }}{{ $n = printf "%s-conn" (trimSuffix "-readonly" $n) }}{{ end }}
{{- if hasSuffix "-conn" $n }}{{ $_ := set $conns $n true }}{{ end }}
{{- end }}
{{- range (include "kusoenvironment.envVars" . | fromJsonArray) }}
{{- if and (kindIs "map" .) (kindIs "map" .valueFrom) (kindIs "map" .valueFrom.secretKeyRef) }}
{{- $n := toString .valueFrom.secretKeyRef.name }}
{{- if hasSuffix "-readonly" $n }}{{ $n = printf "%s-conn" (trimSuffix "-readonly" $n) }}{{ end }}
{{- if hasSuffix "-conn" $n }}{{ $_ := set $conns $n true }}{{ end }}
{{- end }}
{{- end }}
{{- range $n := keys $conns | sortAlpha }}
{{ include "kusoenvironment.subscriberKey" $n }}: "true"
{{- end }}
{{- end }}
{{- end -}}
