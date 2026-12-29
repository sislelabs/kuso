{{- define "kusorun.fullname" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "kusorun.labels" -}}
app.kubernetes.io/name: kusorun
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/component: kusorun
kuso.sislelabs.com/project: {{ .Values.project | default "unknown" | quote }}
kuso.sislelabs.com/service: {{ .Values.service | default "unknown" | quote }}
kuso.sislelabs.com/run: {{ .Release.Name | quote }}
{{- end }}

{{/*
kusorun.waitForAddonsScript — body of the wait-for-addons initContainer.
An older copy of server-go/internal/releaserun/releaserun.go
(waitForAddonsScript), for runs from before spec.waitScript. Never change it: that fails the release of every run under way.
*/}}
{{- define "kusorun.waitForAddonsScript" -}}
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
kusorun.waitForAddonsScript2 — the same for spec.waitScript 2. Copied VERBATIM from
releaserun.go; TestWaitForAddonsScript_ChartMatchesGo fails the build if the
two drift. Runs under way have it: change it under a new number.
*/}}
{{- define "kusorun.waitForAddonsScript2" -}}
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
kusorun.envBlock — the env + envFrom of the run container, shared with the
wait-for-addons init so both resolve the same DATABASE_URL etc. Pass
(dict "Values" .Values "waitEnv" true) to prepend the init's WAIT_FOR_ADDONS_* knobs.
*/}}
{{- define "kusorun.envBlock" -}}
{{- if or .waitEnv .Values.env }}
env:
{{- if .waitEnv }}
  - name: WAIT_FOR_ADDONS_SOFT
    value: "1"
{{- end }}
{{- range .Values.env }}
  - name: {{ .name | quote }}
    {{- if .valueFrom }}
    {{- /* A ${{ }} alias (secretKeyRef/configMapKeyRef). Resolves
           against the same Secrets mounted via envFromSecrets, so a
           run sees the service's aliased env (e.g. DATABASE_URI). */}}
    valueFrom:
      {{- toYaml .valueFrom | nindent 6 }}
    {{- else }}
    value: {{ .value | quote }}
    {{- end }}
{{- end }}
{{- end }}
{{- with .Values.envFromSecrets }}
envFrom:
  {{- range . }}
  # optional=true mirrors the kusoenvironment chart's
  # rendering — a missing secret (e.g. an addon that's been
  # uninstalled while a run reference still carries its
  # conn-secret name) shouldn't pin the pod in
  # CreateContainerConfigError. The run still starts and
  # the missing-env-var hint surfaces in the user's code.
  - secretRef:
      name: {{ . | quote }}
      optional: true
  {{- end }}
{{- end }}
{{- end -}}

{{- /* Env identity + addon-subscription pod labels (ISO-3). Only when the
       server stamped spec.envScope (crons/runs created or synced since it
       exists), so an upgrade changes no existing job template. Mirrors
       kusoenvironment.isolationLabels; the subscriber key MUST stay
       byte-identical to kusoaddon.subscriberKey. */ -}}
{{- define "kusorun.isolationLabels" -}}
{{- if .Values.envScope -}}
kuso.sislelabs.com/env: {{ .Values.envScope | quote }}
{{- $conns := dict }}
{{- $names := list }}
{{- range (.Values.envFromSecrets | default list) }}{{ $names = append $names (toString .) }}{{ end }}
{{- range (.Values.env | default list) }}
{{- if and (kindIs "map" .) (kindIs "map" .valueFrom) (kindIs "map" .valueFrom.secretKeyRef) }}
{{- $names = append $names (toString .valueFrom.secretKeyRef.name) }}
{{- end }}
{{- end }}
{{- range $n := $names }}
{{- if hasSuffix "-readonly" $n }}{{ $n = printf "%s-conn" (trimSuffix "-readonly" $n) }}{{ end }}
{{- if hasSuffix "-conn" $n }}{{ $_ := set $conns $n true }}{{ end }}
{{- end }}
{{- range $n := keys $conns | sortAlpha }}
{{ printf "conn.kuso.sislelabs.com/%s" (sha256sum $n | trunc 20) }}: "true"
{{- end }}
{{- end }}
{{- end -}}

{{/*
kusorun.sandboxCloneScript — the clone init container of a sandbox with a
repository: a shallow fetch of REPO_REF (a branch, tag or commit) into
/workspace/src, readable and writable by whatever user the image runs as.
*/}}
{{- define "kusorun.sandboxCloneScript" -}}
set -eu
if [ -n "${KUSO_GIT_TOKEN:-}" ]; then
  export GIT_CONFIG_COUNT=1
  export GIT_CONFIG_KEY_0=http.extraHeader
  GIT_CONFIG_VALUE_0="Authorization: Basic $(printf '%s:%s' "$REPO_USER" "$KUSO_GIT_TOKEN" | base64 | tr -d '\n')"
  export GIT_CONFIG_VALUE_0
fi
unset KUSO_GIT_TOKEN
git init -q /workspace/src
cd /workspace/src
git remote add origin "$REPO_URL"
git fetch -q --depth 1 origin "$REPO_REF"
git -c advice.detachedHead=false checkout -q FETCH_HEAD
echo "sandbox: checked out $REPO_REF at $(git rev-parse HEAD)"
chmod -R a+rwX /workspace/src
{{- end -}}
