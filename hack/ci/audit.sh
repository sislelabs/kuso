#!/usr/bin/env bash
# The checks of CI's `audit` job. CI runs them one step at a time and
# `make audit` runs them all, so the two can't drift apart.
#
#   hack/ci/audit.sh             every step
#   hack/ci/audit.sh fast        the offline ones (the pre-push hook runs these)
#   hack/ci/audit.sh STEP...     gofmt shell scripts sandbox vuln operator pnpm tidy
#
# BASE (gofmt): files changed since this commit are checked; default is the
# merge base with origin/main.
set -euo pipefail
cd "$(dirname "$0")/../.."

FAST=(gofmt shell scripts sandbox)
ALL=("${FAST[@]}" vuln operator pnpm tidy)

# Only changed files: some older ones are not formatted.
step_gofmt() {
  hack/ci/gofmt-changed.sh "${BASE:-$(git merge-base HEAD origin/main 2>/dev/null || true)}"
}

# Shell scripts by extension, plus the extensionless ones with a shell shebang.
shell_files() {
  git ls-files -- '*.sh'
  git ls-files -- hack/hooks hack/sandbox | while IFS= read -r f; do
    [[ "$f" != *.* && -f "$f" ]] || continue
    if head -n 1 "$f" | grep -qE '^#!.*\b(ba|da)?sh\b'; then echo "$f"; fi
  done
}

step_shell() {
  local files=()
  while IFS= read -r f; do files+=("$f"); done < <(shell_files)
  if command -v shellcheck >/dev/null 2>&1; then
    shellcheck -S error "${files[@]}"
  else
    docker run --rm -v "$PWD:/mnt:ro" -w /mnt koalaman/shellcheck:stable -S error "${files[@]}"
  fi
  python3 hack/ci/silent-exit.py "${files[@]}"
}

step_scripts() {
  local f
  for f in install.sh install-cli.sh; do
    diff "hack/$f" "server-go/internal/installscripts/scripts/$f" \
      || { echo "run: make sync-install-scripts" >&2; return 1; }
  done
}

step_sandbox() { hack/sandbox/check-drift.sh; }

# Fails only on vulnerabilities the code can reach.
step_vuln() {
  local bin m rc=0
  bin="$(mktemp -d)"
  GOWORK=off GOBIN="$bin" go install golang.org/x/vuln/cmd/govulncheck@v1.6.0
  for m in $(go list -m -f '{{.Dir}}'); do
    echo "--- $m"
    (cd "$m" && "$bin/govulncheck" ./...) || rc=1
  done
  echo "--- build/incident-bot"
  (cd build/incident-bot && GOWORK=off "$bin/govulncheck" ./...) || rc=1
  rm -rf "$bin"
  return "$rc"
}

# The helm-operator binary, whatever it can reach: it is built from upstream
# source with patched pins, outside this repo's modules.
step_operator() {
  local bin rc=0
  bin="$(mktemp -d)"
  GOWORK=off GOBIN="$bin" go install golang.org/x/vuln/cmd/govulncheck@v1.6.0
  hack/ci/operator-vuln.sh "$bin/govulncheck" || rc=1
  rm -rf "$bin"
  return "$rc"
}

# Each module must build on its own (GOWORK=off), as a packager builds it.
step_tidy() {
  local m rc=0
  for m in $(go list -m -f '{{.Dir}}'); do
    (cd "$m" && GOWORK=off go mod tidy -diff) || { echo "untidy: ${m#"$PWD"/} (run: cd ${m#"$PWD"/} && GOWORK=off go mod tidy)" >&2; rc=1; }
  done
  return "$rc"
}

step_pnpm() { (cd web && pnpm audit --audit-level high); }

steps=("$@")
case "${1:-all}" in
  all)  steps=("${ALL[@]}") ;;
  fast) steps=("${FAST[@]}") ;;
esac
failed=()
for s in "${steps[@]}"; do
  declare -F "step_$s" >/dev/null || { echo "unknown step: $s (want: ${ALL[*]})" >&2; exit 2; }
  if [[ "${#steps[@]}" -eq 1 ]]; then
    "step_$s"
  else
    echo "==> $s"
    # In a child bash: a function called in an || list loses set -e.
    hack/ci/audit.sh "$s" || failed+=("$s")
  fi
done
if [[ "${#failed[@]}" -gt 0 ]]; then
  echo "audit FAILED: ${failed[*]}" >&2
  exit 1
fi
