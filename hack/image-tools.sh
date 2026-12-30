#!/usr/bin/env bash
# Prints the commands a Docker Hub image has on its PATH, read from its
# layers in the registry (no Docker). Only commands present for both
# linux/amd64 and linux/arm64 are printed; an image missing either fails.
#
# A script that runs in a stock image can only call what that image ships.
# The list this prints is what the script's test may put on its PATH:
#   hack/image-tools.sh alpine/k8s:1.36.8 > server-go/internal/pkgupdates/testdata/apply-image-tools.txt
#
# Usage: image-tools.sh <repo>:<tag>[@sha256:...]
set -euo pipefail
ref=$1
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
name=${ref%%@*}; name=${name%%:*}
case "$name" in */*) ;; *) name="library/$name" ;; esac
case "$ref" in *@*) want=${ref##*@} ;; *) want=${ref##*:} ;; esac
tok=$(curl -fsSL "https://auth.docker.io/token?service=registry.docker.io&scope=repository:$name:pull" | jq -r .token)
acc='Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json'
reg="https://registry-1.docker.io/v2/$name"
idx=$(curl -fsSL -H "Authorization: Bearer $tok" -H "$acc" "$reg/manifests/$want")
for arch in amd64 arm64; do
  m=$(printf '%s' "$idx" | jq -r --arg a "$arch" '.manifests[]? | select(.platform.architecture==$a and .platform.os=="linux") | .digest' | head -1)
  [ -n "$m" ] || { echo "$ref has no linux/$arch image" >&2; exit 1; }
  : > "$work/$arch.files"
  for l in $(curl -fsSL -H "Authorization: Bearer $tok" -H "$acc" "$reg/manifests/$m" | jq -r '.layers[].digest'); do
    curl -fsSL -H "Authorization: Bearer $tok" "$reg/blobs/$l" -o "$work/layer.tgz"
    tar -tzf "$work/layer.tgz" >> "$work/$arch.files"
  done
  sed -nE 's#^(\./)?(usr/local/sbin|usr/local/bin|usr/sbin|usr/bin|sbin|bin)/([^/]+)$#\3#p' "$work/$arch.files" | sort -u > "$work/$arch.tools"
done
echo "# ${ref%%@*}"
comm -12 "$work/amd64.tools" "$work/arm64.tools"
