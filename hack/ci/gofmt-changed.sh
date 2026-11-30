#!/usr/bin/env bash
# Usage: hack/ci/gofmt-changed.sh BASE_SHA
# Fails when a Go file changed since BASE_SHA (or in HEAD, for a new branch
# or tag), committed or not, is not gofmt-formatted.
set -euo pipefail

base="${1:-}"
if [[ -z "$base" || "$base" =~ ^0+$ ]] || ! git cat-file -e "${base}^{commit}" 2>/dev/null; then
  base="HEAD~1"
fi
files=()
while IFS= read -r f; do files+=("$f"); done < <(git diff --name-only --diff-filter=ACMR "$base" -- '*.go')
[[ ${#files[@]} -gt 0 ]] || exit 0
bad="$(gofmt -l "${files[@]}")"
if [[ -n "$bad" ]]; then
  echo "not gofmt-formatted:" >&2
  echo "$bad" >&2
  exit 1
fi
