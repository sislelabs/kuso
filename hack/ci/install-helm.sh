#!/usr/bin/env bash
# Installs the helm the operator renders charts with. A runner ships whatever
# helm is current, and helm 4 fails the server-side dry-run tests.
set -euo pipefail
cd "$(dirname "$0")/../.."

version=v3.18.6
sha256=3f43c0aa57243852dd542493a0f54f1396c0bc8ec7296bbb2c01e802010819ce # linux-amd64

if ! grep -q "helm\.sh/helm/v3 ${version}\$" operator/patches/deps.patch; then
  echo "operator/patches/deps.patch no longer names helm ${version}; bump the version and sha256 in $0" >&2
  exit 1
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 "https://get.helm.sh/helm-${version}-linux-amd64.tar.gz" -o "$tmp/helm.tar.gz"
echo "${sha256}  $tmp/helm.tar.gz" | sha256sum -c -
tar -xzf "$tmp/helm.tar.gz" -C "$tmp"
dest="${1:-/usr/local/bin}"
if [[ -w "$dest" ]]; then
  install -m 0755 "$tmp/linux-amd64/helm" "$dest/helm"
else
  sudo install -m 0755 "$tmp/linux-amd64/helm" "$dest/helm"
fi
helm version --short
