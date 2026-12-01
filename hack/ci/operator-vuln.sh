#!/usr/bin/env bash
# Scans the helm-operator kuso ships: the source operator/Dockerfile names with
# operator/patches applied, built as it builds it. The upstream image's pins
# are old and nothing else looks at them.
#
# Usage: hack/ci/operator-vuln.sh GOVULNCHECK
set -euo pipefail
cd "$(dirname "$0")/../.."
govulncheck="$1"

# What no version of a module helm can use fixes.
#   GO-2026-5932  x/crypto/openpgp is unmaintained; helm 3 verifies chart
#                 provenance with it, which kuso's built-in charts have none of.
allowed="GO-2026-5932"

commit="$(sed -n 's/.*HELM_OPERATOR_COMMIT=\([0-9a-f]*\).*/\1/p' operator/Dockerfile)"
tags="$(sed -n 's/.*-tags=\([^ ]*\).*/\1/p' operator/Dockerfile)"
go="$(sed -n 's/^FROM .*golang:\([0-9.]*\).*/\1/p' operator/Dockerfile)"
if [[ -z "$commit" || -z "$tags" || -z "$go" ]]; then
  echo "operator/Dockerfile doesn't name the commit, build tags and Go version any more" >&2
  exit 1
fi

src="$(mktemp -d)"
trap 'rm -rf "$src"' EXIT
curl -fsSL --retry 3 "https://github.com/operator-framework/operator-sdk/archive/$commit.tar.gz" | tar xz -C "$src" --strip-components=1
for p in operator/patches/*.patch; do
  patch -d "$src" -p1 --quiet <"$p"
done
(cd "$src" && GOWORK=off GOTOOLCHAIN="go$go" CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOFLAGS=-mod=readonly \
  go build -trimpath -tags="$tags" -o helm-operator.bin ./cmd/helm-operator)

rc=0
out="$("$govulncheck" -mode=binary "$src/helm-operator.bin")" || rc=$?
echo "$out"
if [[ "$rc" != 0 && "$rc" != 3 ]]; then
  exit "$rc"
fi
found="$(sed -n 's/^Vulnerability #[0-9]*: \(GO-[0-9-]*\).*/\1/p' <<<"$out" | sort)"
if [[ "$found" != "$(tr ' ' '\n' <<<"$allowed" | sort)" ]]; then
  echo "operator: found [$(tr '\n' ' ' <<<"$found")], expected [$allowed]" >&2
  echo "bump the module in operator/patches/deps.patch, or correct the list in $0" >&2
  exit 1
fi
