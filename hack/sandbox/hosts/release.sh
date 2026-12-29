#!/usr/bin/env bash
#
# release.sh <out dir> <git ref|worktree> <version|-> <broken|ok>
#
# Turns a tree into a signed release this rig can install: builds the images,
# pushes them to the rig's registry, and writes release.json, crds.yaml,
# upgrade-manifests.yaml, install-manifests.tar.gz and install.sh to
# <out dir>. The version bump and the assets come from the tree's own
# hack/release.sh, whose sections are run here as they are; only the signing
# key and where images live differ.
#
# version "-" keeps the tree's own. "broken" makes a server image that
# migrates the database, never becomes ready, and exits.
set -euo pipefail
OUT="$1" REF="$2" VERSION="$3" KIND="$4"
: "${KUSO_HOSTS_REGISTRY_PORT:?}" "${KUSO_HOSTS_STATE:?}" "${REPO_ROOT:?}"
KEY="${KUSO_HOSTS_STATE}/tls/release.pem"
TREE="${OUT}.tree"

say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
rm -rf "$OUT" "$TREE"
mkdir -p "$OUT" "$TREE"

if [[ "$REF" == worktree ]]; then
  (cd "$REPO_ROOT" && git ls-files -co --exclude-standard | while IFS= read -r f; do [[ -e "$f" ]] && printf '%s\n' "$f"; done \
    | tar -cf - -T -) | tar -xf - -C "$TREE"
else
  git -C "$REPO_ROOT" archive "$REF" | tar -xf - -C "$TREE"
fi
cd "$TREE"

# section <first line, regex> <line after the last, regex>: cut that part of
# this tree's release.sh into ${OUT}.part.sh, to be sourced.
section() {
  A="$1" B="$2" awk '!on && $0 ~ ENVIRON["A"] { on = 1; print; next } on && $0 ~ ENVIRON["B"] { exit } on' \
    hack/release.sh > "${OUT}.part.sh"
  [[ -s "${OUT}.part.sh" ]] || { echo "error: hack/release.sh has no section matching $1" >&2; exit 1; }
}

# A key of this run instead of kuso's: every place that pins it.
OLD_PUB="$(tr -d '[:space:]' < server-go/internal/updater/releasekey.pub)"
NEW_PUB="$(openssl pkey -in "$KEY" -pubout -outform DER | tail -c 32 | openssl base64 -A)"
for f in server-go/internal/updater/releasekey.pub cli/cmd/kusoCli/releasekey.pub hack/install.sh hack/install-cli.sh \
         server-go/internal/installscripts/scripts/install.sh server-go/internal/installscripts/scripts/install-cli.sh; do
  OLD="$OLD_PUB" NEW="$NEW_PUB" python3 -c 'import os, sys
p = sys.argv[1]; s = open(p).read(); assert os.environ["OLD"] in s, p
open(p, "w").write(s.replace(os.environ["OLD"], os.environ["NEW"]))' "$f"
done

log()  { :; }
warn() { printf 'warn: %s\n' "$*" >&2; }
fail() { printf 'error: %s\n' "$*" >&2; exit 1; }
dry()  { :; }
DRY_RUN=0
CURRENT="$(tr -d '[:space:]' < server-go/internal/version/VERSION)"
[[ "$VERSION" != - ]] || VERSION="$CURRENT"
# It reads earlier manifests from git; the copy has no history of its own.
GIT_DIR="$(git -C "$REPO_ROOT" rev-parse --absolute-git-dir)"
export GIT_DIR GIT_WORK_TREE="$TREE"
section '^if \[\[ "\$CURRENT" != "\$VERSION" \]\]; then$' '^# ---- '
# shellcheck disable=SC1090,SC1091
source "${OUT}.part.sh"
unset GIT_DIR GIT_WORK_TREE
cp hack/install.sh server-go/internal/installscripts/scripts/install.sh
OPERATOR_VERSION="$(sed -nE 's/^KUSO_VERSION="\$\{KUSO_VERSION:-([^}]+)\}"$/\1/p' hack/install.sh)"

push() {
  local local_ref="localhost:${KUSO_HOSTS_REGISTRY_PORT}/sislelabs/$1"
  docker tag "$2" "$local_ref"
  docker push -q "$local_ref" >/dev/null
  docker rmi "$local_ref" >/dev/null
}
SRV="kuso-hosts/server:${VERSION}" OP="kuso-hosts/operator:${VERSION}" UPD="kuso-hosts/updater:${VERSION}"
say "${VERSION}: building the server, operator and updater from ${REF}"
docker build -q -t "$SRV" -f server-go/Dockerfile . >/dev/null
docker build -q -t "$OP" operator >/dev/null
docker build -q -t "$UPD" build/updater >/dev/null
if [[ "$KIND" == broken ]]; then
  docker build -q -t "$SRV" - >/dev/null <<DOCKER
FROM ${SRV}
USER root
RUN printf '%s\n' '#!/bin/sh' 'KUSO_HTTP_ADDR=127.0.0.1:3999 timeout 40 /usr/local/bin/kuso-server "\$@"' 'exit 1' > /broken && chmod 755 /broken
USER kuso
ENTRYPOINT ["/broken"]
DOCKER
fi
push "kuso-server-go:${VERSION}" "$SRV"
push "kuso-operator:${OPERATOR_VERSION}" "$OP"
push "kuso-updater:${VERSION}" "$UPD"
docker rmi "$SRV" "$OP" "$UPD" >/dev/null

# release.sh asks the registry for digests; ours are in the rig's.
docker() {
  local name digest
  if [[ "$1 ${2:-} ${3:-}" == "buildx imagetools inspect" && "${4:-}" == ghcr.io/sislelabs/* ]]; then
    name="${4#ghcr.io/}"
    digest="$(curl -fsSI "http://localhost:${KUSO_HOSTS_REGISTRY_PORT}/v2/${name%%:*}/manifests/${name##*:}" \
      -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json' \
      | tr -d '\r' | sed -nE 's/^[Dd]ocker-[Cc]ontent-[Dd]igest: //p')"
    printf '{"digest":"%s","manifests":[{"platform":{"os":"linux","architecture":"%s"}}]}\n' "$digest" "$ARCH"
    return 0
  fi
  # Docker Hub limits lookups per address; Google's mirror has the same digests.
  if [[ "$1 ${2:-} ${3:-}" == "buildx imagetools inspect" && ! "${4:-}" =~ ^[^/]+\.[^/]+/ ]]; then
    name="$4"
    [[ "$name" == */* ]] || name="library/${name}"
    command docker buildx imagetools inspect "mirror.gcr.io/${name}" "${@:5}" 2>/dev/null && return 0
  fi
  command docker "$@"
}
ARCH="$(command docker version -f '{{.Server.Arch}}')"
# What release.sh has worked out before it gets to the assets. Images are
# built for this machine only. Releases up to v0.62 have no such check.
if grep -q '^RELEASE_PLATFORMS=' hack/release.sh; then
  section '^RELEASE_PLATFORMS=' '^# ---- '
  # shellcheck disable=SC1090,SC1091
  source "${OUT}.part.sh"
  RELEASE_PLATFORMS=("linux/${ARCH}")
  export RELEASE_PLATFORM_LIST="linux/${ARCH}"
fi
KUSO_RELEASE_IMAGE=ghcr.io/sislelabs/kuso-server-go
OPERATOR_IMAGE=ghcr.io/sislelabs/kuso-operator
UPDATER_IMAGE=ghcr.io/sislelabs/kuso-updater
CRD_GUARD_PREV_TAG="" ALLOW_BREAKING_CRDS=0 BREAKING=false MIN_SERVER=v0.58.0
SOURCE_COMMIT="$(git -C "$REPO_ROOT" rev-parse HEAD)" CI_STATE=unchecked CI_URL="" GATE_FORCED=""
export KUSO_RELEASE_IMAGE OPERATOR_IMAGE UPDATER_IMAGE CRD_GUARD_PREV_TAG ALLOW_BREAKING_CRDS BREAKING MIN_SERVER \
  SOURCE_COMMIT CI_STATE CI_URL GATE_FORCED OPERATOR_VERSION DRY_RUN
RIG_ROOT="$REPO_ROOT"
REPO_ROOT="$TREE"
say "${VERSION}: writing and signing the release assets"
exec 4>&2
trap 'tail -20 "${OUT}.log" >&4' EXIT
section '^# ---- 4b\. release\.json' '^# ---- 4b2\.'
# shellcheck disable=SC1090,SC1091
source "${OUT}.part.sh" > "${OUT}.log" 2>&1
trap - EXIT
REPO_ROOT="$RIG_ROOT"

# The updater Job reads these two over HTTP (see net/nginx.conf.template).
sed -i.bak -E "s#https://github.com/sislelabs/kuso/releases/download/(${VERSION}/(crds|upgrade-manifests)\\.yaml)#http://release.e2e.kusotest/\\1#" dist/release.json
openssl pkeyutl -sign -inkey "$KEY" -rawin -in dist/release.json | openssl base64 -A > dist/release.json.sig
cp dist/{release.json,release.json.sig,crds.yaml,upgrade-manifests.yaml,install-manifests.tar.gz} hack/install.sh "$OUT/"
jq -n --arg v "$VERSION" '{tag_name: $v, body: "e2e", assets: [("release.json", "release.json.sig", "crds.yaml", "upgrade-manifests.yaml", "install-manifests.tar.gz")
  | {name: ., browser_download_url: "https://github.com/sislelabs/kuso/releases/download/\($v)/\(.)"}]}' > "$OUT/api.json"
rm -rf "$TREE" "${OUT}.part.sh"
