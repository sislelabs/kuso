#!/usr/bin/env bash
# Prints the packages worth testing under -race: the ones whose own code
# starts goroutines or shares memory. The rest have nothing for the detector.
set -euo pipefail
cd "$(dirname "$0")/../.."

shared='\bgo (func|[a-zA-Z_.]+)\(|\bsync\.|\batomic\.|\berrgroup\b|\.Go\(func'
# shellcheck disable=SC2046
go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}} {{.Dir}}{{range .GoFiles}} {{.}}{{end}}{{end}}' $(go list -m -f '{{.Path}}/...') |
  while read -r pkg dir files; do
    [[ -n "$pkg" ]] || continue
    # shellcheck disable=SC2086
    if (cd "$dir" && grep -qE "$shared" $files /dev/null); then echo "$pkg"; fi
  done
