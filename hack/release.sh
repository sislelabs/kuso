#!/usr/bin/env bash
# release.sh — cut a kuso-server release.
#
# A release does ONE thing: produce a versioned bundle (image on ghcr +
# CLI binaries + crds.yaml + release.json) and publish a GitHub
# release. It does NOT roll any cluster. Live kuso instances poll the
# GH releases endpoint and pull themselves forward through their own
# in-cluster updater (`kuso upgrade`, the dashboard's Update button,
# or the auto-update setting). That keeps the release flow agnostic
# about who's running kuso and where.
#
# What it does (in order):
#   1. validates VERSION (vX.Y.Z) and git working tree (clean unless
#      KUSO_RELEASE_ALLOW_DIRTY=1).
#   2. rewrites server-go/internal/version/VERSION,
#      deploy/server-go.yaml, hack/install.sh, cli/.../CLI_VERSION
#      to the new tag.
#   2b. regenerates CHANGELOG.md via git-cliff (if installed).
#   3. builds the web app (pnpm/npm) so the embedded _next bundle
#      is up to date.
#   3b. syncs hack/install*.sh into the server-go embed dir.
#   3c. records the release's database schema for the restore tests, gofmts
#      what it rewrote and runs CI's cheap checks on the result.
#   4. cross-builds the server, updater and operator images for
#      linux/amd64 and linux/arm64 as one multi-arch tag each. Go and
#      Next.js compile natively for both; only the final stages' apk/dnf
#      steps are emulated for the CPU this machine doesn't have.
#   4b. emits dist/release.json + dist/crds.yaml.
#   4c. cross-builds the kuso CLI and kuso-mcp (darwin/linux/windows ×
#       amd64/arm64) and signs their SHA256SUMS.
#   4d. (KUSO_RELEASE_GH=1) cuts the GitHub release with all assets.
#   5. (DEV ONLY, KUSO_RELEASE_ROLL=1) ssh into the configured cluster
#      and `kubectl set image`. Used by `make local-roll` for the dev
#      test cluster; production clusters self-update via the updater
#      and should NEVER be in this path.
#   6. (KUSO_RELEASE_COMMIT=1) git commit + tag + push the version
#      bumps so install.sh-on-main and KUSO_REF=vX.Y.Z both resolve.
#
# Usage:
#   ./hack/release.sh v0.7.13
#   KUSO_RELEASE_COMMIT=1 KUSO_RELEASE_GH=1 KUSO_RELEASE_CLI=1 ./hack/release.sh v0.7.13
#   ./hack/release.sh --dry-run v0.7.13
#
# Tunables (env):
#   KUSO_RELEASE_GH=1         publish a GH release with all assets
#   KUSO_RELEASE_CLI=1        cross-build the CLI binaries
#   KUSO_RELEASE_COMMIT=1     git commit + tag + push the bumps
#   KUSO_RELEASE_PUSH=0       skip the git push (for local testing)
#   KUSO_RELEASE_OPERATOR=1   force operator image rebuild even if
#                             operator/ didn't change
#   BREAKING=yes|no           required: does this release need the user to do
#                             something, or change behaviour they rely on?
#                             "yes" turns off the one-click update and tells
#                             people to read the notes first.
#   FORCE=<what>              ship past a refused check, by naming it (comma
#                             list): red, running or unknown CI; branch (not
#                             on main); behind (origin/main has commits this
#                             HEAD lacks). Recorded in the release.
#   KUSO_RELEASE_ALLOW_DIRTY=1
#                             ship uncommitted changes. Recorded as "dirty".
#   KUSO_RELEASE_SKIP_VISIBILITY_CHECK=1
#                             skip the post-push ghcr public-pull check.
#                             Use when the target cluster has a private-
#                             registry pull-secret wired up (rare).
#
#   Local dev escape hatch (almost never use these):
#   KUSO_RELEASE_ROLL=1       ssh + kubectl set image after publish.
#                             Bypasses the self-update path; use only
#                             when iterating on the updater itself.
#   KUSO_RELEASE_HOST         ssh target for ROLL (required for ROLL)
#   KUSO_RELEASE_USER         ssh user (default: root)
#   KUSO_RELEASE_KEY          ssh key (required for ROLL)
#   KUSO_RELEASE_NS           kube namespace (default: kuso)
#   KUSO_RELEASE_DEPLOY       deployment name (default: kuso-server)
#   KUSO_RELEASE_IMAGE        image repo (default: ghcr.io/sislelabs/kuso-server-go)
#   KUSO_RELEASE_SKIP_BUILD=1 skip docker push (paired with ROLL when
#                             you just want to flip a cluster to an
#                             already-released tag)

set -euo pipefail

VERSION=""
DRY_RUN=0
ALLOW_BREAKING_CRDS="${KUSO_RELEASE_ALLOW_BREAKING_CRDS:-0}"
ALLOW_POD_RESTARTS="${KUSO_RELEASE_ALLOW_POD_RESTARTS:-0}"
# Parse args. Flags can come before or after VERSION; flag-style is
# the modern convention but bare positional VERSION still works for
# muscle memory + the Makefile shim.
while [[ $# -gt 0 ]]; do
  case "$1" in
    -n|--dry-run) DRY_RUN=1; shift ;;
    --allow-breaking-crds) ALLOW_BREAKING_CRDS=1; shift ;;
    --allow-pod-restarts) ALLOW_POD_RESTARTS=1; shift ;;
    -h|--help)
      cat <<EOF
usage: $0 [--dry-run] vX.Y.Z

Cuts a kuso release.

  --dry-run   don't push docker images, don't kubectl, don't gh release,
              don't git push. Logs every side-effecting step as
              [DRY-RUN]. Safe to run with no creds.

  --allow-breaking-crds
              skip the CRD breaking-change guard. Only pass this after
              applying the manual CRD migration to live clusters — the
              updater blindly re-applies crds.yaml and assumes additive.

  --allow-pod-restarts
              ship even though an addon chart's pod template changed, which
              restarts every addon of that kind on every cluster when the
              operator rolls (KUSO_RELEASE_ALLOW_POD_RESTARTS=1 via make ship).

Env knobs (see release.sh header for the full list):
  KUSO_RELEASE_ROLL=1       roll the live cluster after build
  KUSO_RELEASE_COMMIT=1     git commit the version bumps
  KUSO_RELEASE_GH=1         gh release create with all artifacts
  KUSO_RELEASE_CLI=1        cross-build CLI binaries
  KUSO_RELEASE_PUSH=0       skip git push of commit + tag
  KUSO_RELEASE_OPERATOR=1   force-rebuild the operator image
  BREAKING=yes|no           required: goes into release.json
  FORCE=red|running|unknown|branch|behind
                            ship past that one check (comma list for more)
EOF
      exit 0
      ;;
    -*) echo "unknown flag: $1" >&2; exit 2 ;;
    *)  if [[ -z "$VERSION" ]]; then VERSION="$1"; shift; else echo "extra arg: $1" >&2; exit 2; fi ;;
  esac
done
if [[ -z "$VERSION" ]]; then
  echo "usage: $0 [--dry-run] vX.Y.Z" >&2
  exit 2
fi
if ! [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]]; then
  echo "error: VERSION must look like vX.Y.Z (got $VERSION)" >&2
  exit 2
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [[ "$DRY_RUN" == "1" ]]; then
  printf '\033[1;35m=================================================\n'
  printf '          DRY RUN — no side effects will fire\n'
  printf '=================================================\033[0m\n'
fi

KUSO_RELEASE_HOST="${KUSO_RELEASE_HOST:-}"
KUSO_RELEASE_USER="${KUSO_RELEASE_USER:-root}"
KUSO_RELEASE_KEY="${KUSO_RELEASE_KEY:-}"
if [[ "${KUSO_RELEASE_ROLL:-0}" == "1" && ( -z "$KUSO_RELEASE_HOST" || -z "$KUSO_RELEASE_KEY" ) ]]; then
  echo "error: KUSO_RELEASE_ROLL=1 needs KUSO_RELEASE_HOST and KUSO_RELEASE_KEY" >&2
  exit 2
fi
KUSO_RELEASE_NS="${KUSO_RELEASE_NS:-kuso}"
KUSO_RELEASE_DEPLOY="${KUSO_RELEASE_DEPLOY:-kuso-server}"
KUSO_RELEASE_IMAGE="${KUSO_RELEASE_IMAGE:-ghcr.io/sislelabs/kuso-server-go}"
# Operator deploy lives in its own namespace (operator-sdk default).
# Container in the deployment is named "manager" by convention.
KUSO_OPERATOR_NS="${KUSO_OPERATOR_NS:-kuso-operator-system}"
KUSO_OPERATOR_DEPLOY="${KUSO_OPERATOR_DEPLOY:-kuso-operator-controller-manager}"
KUSO_OPERATOR_CONTAINER="${KUSO_OPERATOR_CONTAINER:-manager}"
OPERATOR_IMAGE="${KUSO_RELEASE_OPERATOR_IMAGE:-ghcr.io/sislelabs/kuso-operator}"

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m==>\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m==>\033[0m %s\n' "$*" >&2; exit 1; }

# latest_ghcr_tag <repo> — print the most recent vX.Y.Z tag for an
# org/repo container package on ghcr (anonymous read). Empty string
# on any failure (no curl, network, malformed JSON, no tags).
# Uses an external python script (hack/ghcr-latest-tag.py) so we
# don't have to escape multi-line python through bash heredocs —
# that's the path that broke when this was inlined.
latest_ghcr_tag() {
  local repo="$1"
  local script="${REPO_ROOT}/hack/ghcr-latest-tag.py"
  if ! command -v curl >/dev/null || ! command -v python3 >/dev/null; then
    return 0
  fi
  if [[ ! -x "$script" ]]; then
    return 0
  fi
  local tok
  tok="$(curl -sf "https://ghcr.io/token?scope=repository:${repo}:pull&service=ghcr.io" \
    | python3 -c 'import sys,json; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)"
  [[ -z "$tok" ]] && return 0
  # GHCR's /tags/list returns tags OLDEST-first and, without ?n=, only a
  # bounded first page. A naive single fetch on a repo with many tags
  # returns only the oldest page, so the "latest" picker lands on a stale
  # tag (this is how release.json once pinned the operator to an OLD
  # version → a downgrade). Walk every page via the RFC 5988
  # `Link: …; rel="next"` header, merge all tags into one JSON blob, then
  # let the python sorter pick the highest semver. `?n=1000` also keeps
  # the page count tiny for the foreseeable tag volume.
  python3 - "$repo" "$tok" "$script" <<'PYGHCR' 2>/dev/null || true
import json, re, subprocess, sys, urllib.request

repo, tok, script = sys.argv[1], sys.argv[2], sys.argv[3]
tags, url = [], f"https://ghcr.io/v2/{repo}/tags/list?n=1000"
seen_pages = 0
while url and seen_pages < 50:  # 50-page hard stop guards a pathological loop
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {tok}"})
    try:
        resp = urllib.request.urlopen(req, timeout=15)
    except Exception:
        break
    body = resp.read()
    try:
        tags.extend(json.loads(body).get("tags", []) or [])
    except json.JSONDecodeError:
        break
    seen_pages += 1
    # Follow Link: <…>; rel="next" if present.
    link = resp.headers.get("Link", "")
    m = re.search(r'<([^>]+)>;\s*rel="next"', link)
    if not m:
        break
    nxt = m.group(1)
    url = nxt if nxt.startswith("http") else f"https://ghcr.io{nxt}"

# Hand the merged tag list to the existing semver sorter so the picking
# logic stays in one place.
proc = subprocess.run(["python3", script], input=json.dumps({"tags": tags}).encode(),
                      capture_output=True)
sys.stdout.write(proc.stdout.decode())
PYGHCR
}
dry()  { printf '\033[1;35m[DRY-RUN]\033[0m %s\n' "$*"; }

# run executes its args unless DRY_RUN=1, in which case it just prints
# what would have happened. Cheap argv shell-escape (printf %q so the
# user can copy-paste the line and re-run by hand). Used to gate every
# real side effect (docker push, kubectl, gh release, git push) behind
# the --dry-run flag.
run() {
  if [[ "$DRY_RUN" == "1" ]]; then
    local q=""
    for a in "$@"; do q+=" $(printf '%q' "$a")"; done
    dry "$q"
    return 0
  fi
  "$@"
}

# ---- 1. preflight --------------------------------------------------

# Ship gates. Each refusal has a name, and only FORCE=<that name> gets past
# it, so an override for a red run can't also cover one that hasn't finished.
# local-roll (SKIP_BUILD) flips an already-released tag, so it isn't gated.
FORCE_NAMES="red running unknown branch behind"
GATE_FORCED=""

# KUSO_RELEASE_ALLOW_DIRTY=1 ships uncommitted changes; that is recorded as
# "dirty" next to the FORCE names.
dirty_gate() {
  local why="" untracked
  if ! git diff --quiet || ! git diff --cached --quiet; then
    why="working tree is dirty (commit the changes)"
  else
    # The image builds COPY these directories wholesale, so an untracked
    # file in them ships in an image that matches no commit CI tested.
    # Scoped to the build inputs so local notes elsewhere don't block a ship.
    untracked="$(git ls-files --others --exclude-standard -- web server-go api coolify compose mcp cli deploy operator build)"
    [[ -z "$untracked" ]] || why="untracked files would be copied into the release images (commit, delete or gitignore them):
$untracked"
  fi
  [[ -n "$why" ]] || return 0
  if [[ "${KUSO_RELEASE_ALLOW_DIRTY:-0}" != "1" ]]; then
    fail "$why
To ship anyway: KUSO_RELEASE_ALLOW_DIRTY=1"
  fi
  warn "$why. KUSO_RELEASE_ALLOW_DIRTY=1: shipping anyway"
  GATE_FORCED="${GATE_FORCED:+${GATE_FORCED},}dirty"
}

check_force() {
  local f
  for f in ${FORCE//,/ }; do
    [[ " $FORCE_NAMES " == *" $f "* ]] \
      || fail "FORCE=${f} doesn't say what to skip. Use one of: ${FORCE_NAMES// /, } (run without FORCE to see which applies)."
  done
}

# refuse <name> <why>: stops the ship unless FORCE names it.
refuse() {
  if [[ ",${FORCE// /}," == *",$1,"* ]]; then
    warn "$2. FORCE=$1: shipping anyway"
    GATE_FORCED="${GATE_FORCED:+${GATE_FORCED},}$1"
  elif [[ "$DRY_RUN" == "1" ]]; then
    warn "$2 (dry-run: not blocking; a real ship stops here unless FORCE=$1)"
  else
    fail "$2. To ship anyway: FORCE=$1"
  fi
}

branch_gate() {
  local branch remote
  branch="$(git rev-parse --abbrev-ref HEAD)"
  if [[ "$branch" != "main" ]]; then
    refuse branch "on ${branch}, not main"
  fi
  remote="$(git ls-remote origin refs/heads/main 2>/dev/null | awk '{print $1}')" || remote=""
  if [[ -z "$remote" ]]; then
    refuse unknown "can't read main on origin, so can't tell whether this HEAD is behind it"
  elif ! git merge-base --is-ancestor "$remote" HEAD 2>/dev/null; then
    refuse behind "origin/main (${remote:0:12}) has commits this HEAD lacks; pull first"
  fi
}

# The newest 'test' run of HEAD decides. A missing or unauthenticated gh is
# "unknown", which blocks the same as red.
CI_STATE=unchecked
CI_URL=""
ci_gate() {
  local sha run status="" conclusion=""
  sha="$(git rev-parse HEAD)"
  CI_STATE=unknown
  if ! command -v gh >/dev/null 2>&1; then
    refuse unknown "gh not on PATH, can't check CI for ${sha:0:12}"
    return 0
  fi
  if ! run="$(gh run list --workflow test --commit "$sha" --limit 1 --json status,conclusion,url \
      --jq '.[] | "\(.status) \(.conclusion) \(.url)"' 2>/dev/null)"; then
    refuse unknown "gh run list failed (try 'gh auth status'), can't check CI for ${sha:0:12}"
    return 0
  fi
  if [[ -z "$run" ]]; then
    refuse unknown "no 'test' run for ${sha:0:12}; push it and wait for CI"
    return 0
  fi
  # A run that hasn't finished has an empty conclusion.
  status="${run%% *}"
  CI_URL="${run##* }"
  conclusion="${run#* }"
  conclusion="${conclusion%% *}"
  if [[ "$status" != "completed" ]]; then
    CI_STATE=running
    refuse running "CI for ${sha:0:12} hasn't finished (${status}): ${CI_URL}"
    return 0
  fi
  case "$conclusion" in
    success)
      CI_STATE=green
      log "CI green for ${sha:0:12}: ${CI_URL}"
      ;;
    cancelled|skipped|neutral|stale)
      refuse unknown "CI for ${sha:0:12} was ${conclusion}, so it says nothing: ${CI_URL}"
      ;;
    *)
      CI_STATE=red
      refuse red "CI for ${sha:0:12} is red (${conclusion}): ${CI_URL}"
      ;;
  esac
}

# Commit messages carry no reliable marker, so the person shipping says it.
breaking_gate() {
  case "${BREAKING:-}" in
    yes) BREAKING=true ;;
    no)  BREAKING=false ;;
    "")
      BREAKING=false
      if [[ "$DRY_RUN" == "1" ]]; then
        warn "BREAKING is not set (dry-run: assuming no; a real ship needs BREAKING=yes or BREAKING=no)"
      else
        fail "say whether this release breaks anything for existing users: BREAKING=yes or BREAKING=no"
      fi
      ;;
    *) fail "BREAKING must be yes or no (got: ${BREAKING})" ;;
  esac
}

# Updaters judge only the newest release, so each one names the newest breaking
# release before it as crds.minServer: servers since v0.22 refuse an update
# past that one. Read from the previous release's release.json, which either
# is breaking itself or carries the name along.
MIN_SERVER=""
min_server_gate() {
  local repo="${KUSO_RELEASE_REPO:-sislelabs/kuso}" tags prev min why=""
  if ! tags="$(gh release list --repo "$repo" --limit 5000 --json tagName,isDraft \
      --jq '.[] | select(.isDraft | not) | .tagName' 2>/dev/null)"; then
    why="can't list the releases of ${repo} (try 'gh auth status')"
  elif ! prev="$(python3 -c '
import re, sys
def num(tag):
    m = re.match(r"v(\d+)\.(\d+)\.(\d+)(-.*)?$", tag)
    return tuple(map(int, m.groups()[:3])) if m else None
older = [t for t in sys.stdin.read().split() if num(t) and "-" not in t and num(t) < num(sys.argv[1])]
print(max(older, key=num, default=""))' "$VERSION" <<<"$tags")"; then
    why="can't tell which release comes before ${VERSION}"
  elif [[ -z "$prev" ]]; then
    why="${repo} has no release before ${VERSION}"
  elif ! min="$(gh release download "$prev" --repo "$repo" --pattern release.json --output - 2>/dev/null | python3 -c '
import json, re, sys
m = json.load(sys.stdin)
low = m["version"] if m["breaking"] is True else m["crds"]["minServer"]
if m["version"] != sys.argv[1] or type(m["breaking"]) is not bool or not re.fullmatch(r"v\d+\.\d+\.\d+", low):
    sys.exit(1)
print(low)' "$prev" 2>/dev/null)"; then
    why="can't read breaking and crds.minServer from the release.json of ${prev}"
  else
    MIN_SERVER="$min"
    log "servers older than ${MIN_SERVER} have to install that release before ${VERSION}"
    prerelease_breaking_gate "$repo" "$prev" "$tags"
    return 0
  fi
  why="${why}, so can't say which breaking release servers must not skip"
  [[ "$DRY_RUN" == "1" ]] || fail "$why"
  warn "$why (dry-run: not blocking; a real ship stops here)"
  MIN_SERVER="unknown"
}
# A published version is never shipped again: its images, binaries and
# signed release.json would be replaced by other code under the same name,
# and installs already on it would never be offered the new build. A draft
# left by a failed ship is fine. Only the highest version becomes "latest",
# so a fix for an older line doesn't take every install back to it.
RELEASE_LATEST=true
published_gate() {
  local repo="${KUSO_RELEASE_REPO:-sislelabs/kuso}" tags why=""
  if ! tags="$(gh release list --repo "$repo" --limit 5000 --json tagName,isDraft \
      --jq '.[] | select(.isDraft | not) | .tagName' 2>/dev/null)"; then
    why="can't list the releases of ${repo} (try 'gh auth status'), so can't tell whether ${VERSION} is already published"
  elif grep -qxF -- "$VERSION" <<<"$tags"; then
    why="${VERSION} is already published; ship the next version"
  else
    RELEASE_LATEST="$(python3 -c '
import re, sys
def num(tag):
    m = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)(-.*)?", tag)
    return tuple(map(int, m.groups()[:3])) if m else None
v = sys.argv[1]
newer = [t for t in sys.stdin.read().split() if num(t) and "-" not in t and num(t) >= num(v)]
print("false" if "-" in v or newer else "true")' "$VERSION" <<<"$tags")"
    [[ "$RELEASE_LATEST" == "true" ]] || log "${VERSION} won't be marked latest: a newer release is published"
    return 0
  fi
  [[ "$DRY_RUN" == "1" ]] || fail "$why"
  warn "$why (dry-run: not blocking; a real ship stops here)"
}
# A final carries every candidate shipped since the previous final, and
# only finals reach installs, so a candidate that broke something makes
# its final breaking too.
prerelease_breaking_gate() {
  local repo="$1" prev="$2" tags="$3" rc why=""
  [[ "$VERSION" != *-* && "$BREAKING" != "true" && "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]] || return 0
  for rc in $(python3 -c '
import re, sys
def num(tag):
    m = re.match(r"v(\d+)\.(\d+)\.(\d+)(-.*)?$", tag)
    return tuple(map(int, m.groups()[:3])) if m else None
lo, hi = num(sys.argv[1]), num(sys.argv[2])
print(" ".join(t for t in sys.stdin.read().split() if "-" in t and num(t) and lo < num(t) <= hi))' "$prev" "$VERSION" <<<"$tags"); do
    if ! gh release download "$rc" --repo "$repo" --pattern release.json --output - 2>/dev/null \
        | python3 -c 'import json, sys; sys.exit(0 if json.load(sys.stdin)["breaking"] is False else 1)' 2>/dev/null; then
      why="${rc} was shipped as breaking (or its release.json can't be read), and ${VERSION} carries it: ship with BREAKING=yes"
      break
    fi
  done
  [[ -n "$why" ]] || return 0
  [[ "$DRY_RUN" == "1" ]] || fail "$why"
  warn "$why (dry-run: not blocking; a real ship stops here)"
}
FORCE="${FORCE:-}"
dirty_gate
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  check_force
  breaking_gate
  branch_gate
  ci_gate
  published_gate
  min_server_gate
else
  BREAKING=false
  [[ "${KUSO_RELEASE_GH:-0}" != "1" ]] || min_server_gate
fi
SOURCE_COMMIT="$(git rev-parse HEAD)"

CURRENT="$(cat server-go/internal/version/VERSION | tr -d '[:space:]')"
if [[ "$CURRENT" == "$VERSION" ]]; then
  warn "VERSION already at $VERSION — skipping rewrite step"
else
  log "bumping $CURRENT → $VERSION"
fi

# ---- 1a. release key ------------------------------------------------
#
# Opened here, so a wrong passphrase stops the ship before anything is built.
# shellcheck source=hack/release-key.sh
source hack/release-key.sh
KUSO_KEYS_DIR="${KUSO_KEYS_DIR:-${HOME}/.kuso/release-keys}"
KUSO_RELEASE_PRIVATE_KEY="${KUSO_RELEASE_PRIVATE_KEY:-${KUSO_KEYS_DIR}/release.pem}"
if [[ "${KUSO_RELEASE_UNSIGNED:-0}" != "1" && "$DRY_RUN" != "1" && -f "$KUSO_RELEASE_PRIVATE_KEY" ]]; then
  release_key_unlock "$KUSO_RELEASE_PRIVATE_KEY" || fail "cannot sign with ${KUSO_RELEASE_PRIVATE_KEY}"
fi

# ---- 1b. CRD breaking-change guard ---------------------------------
#
# The in-cluster updater blindly `kubectl apply`s this release's
# crds.yaml, and release.json always declares migrations: [] — that
# contract is only safe while CRD changes stay ADDITIVE. Nothing used
# to enforce it. This guard diffs every CRD under
# operator/config/crd/bases/ against the previous released tag and
# FAILS the ship on anything non-additive: removed CRD files, removed
# versions, removed fields, removed/newly-added enum restrictions,
# type changes, changed defaults, newly-required fields, a dropped
# x-kubernetes-preserve-unknown-fields (prunes stored fields), and
# validation tightening (bounds, pattern, format, new CEL rules).
# The comparison lives in hack/crd-guard.py (tests: crd_guard_test.py).
#
# Runs before anything is built/pushed and before the version rewrite,
# so a guard failure leaves no side effects and a clean tree. Uses the
# local git tag as the reference (the same source the breaking-commit
# scan uses) — no network needed.
#
# Override with --allow-breaking-crds / KUSO_RELEASE_ALLOW_BREAKING_CRDS=1
# ONLY after the manual migration has been applied over ssh (see the
# crds.yaml bundling comment in step 4b).

# The previous release is the newest final below VERSION: a candidate's
# changes ship to installs only with its final, and a fix for an older line
# compares with that line, not with what is newer.
CRD_GUARD_PREV_TAG="$(git tag --list 'v*' | python3 -c '
import re, sys
def num(tag):
    m = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)(-.*)?", tag)
    return tuple(map(int, m.groups()[:3])) if m else None
older = [t for t in sys.stdin.read().split() if num(t) and "-" not in t and num(t) < num(sys.argv[1])]
print(max(older, key=num, default=""))' "$VERSION")"
if [[ "$ALLOW_BREAKING_CRDS" == "1" ]]; then
  warn "--allow-breaking-crds set — SKIPPING the CRD breaking-change guard"
elif [[ -z "$CRD_GUARD_PREV_TAG" ]]; then
  warn "no previous release tag found — skipping CRD breaking-change guard (first release?)"
elif ! python3 -c 'import yaml' >/dev/null 2>&1; then
  # A guard that silently skips is no guard. PyYAML is the only
  # non-stdlib dependency; refuse to ship without it rather than
  # letting a breaking CRD slip through unchecked.
  fail "CRD breaking-change guard needs python3 with PyYAML (pip3 install pyyaml).
       Install it, or pass --allow-breaking-crds to explicitly ship unguarded."
else
  log "CRD guard: diffing operator/config/crd/bases against ${CRD_GUARD_PREV_TAG}"
  CRD_GUARD_FAILED=0

  # A CRD file removed since the last release is breaking on its own
  # (the updater's crds.yaml would simply stop carrying it while live
  # clusters still hold CRs of that kind).
  while IFS= read -r oldf; do
    if [[ -n "$oldf" && ! -f "$oldf" ]]; then
      warn "CRD guard: ${oldf} existed in ${CRD_GUARD_PREV_TAG} but is gone"
      CRD_GUARD_FAILED=1
    fi
  done < <(git ls-tree -r --name-only "$CRD_GUARD_PREV_TAG" -- operator/config/crd/bases/ 2>/dev/null | grep '\.yaml$' || true)

  for f in operator/config/crd/bases/*.yaml; do
    [[ -f "$f" ]] || continue
    CRD_GUARD_OLD="$(mktemp)"
    if ! git show "${CRD_GUARD_PREV_TAG}:${f}" > "$CRD_GUARD_OLD" 2>/dev/null; then
      rm -f "$CRD_GUARD_OLD"
      continue  # new CRD this release — additive by definition
    fi
    if ! python3 hack/crd-guard.py "$CRD_GUARD_OLD" "$f"; then
      CRD_GUARD_FAILED=1
    fi
    rm -f "$CRD_GUARD_OLD"
  done

  if [[ "$CRD_GUARD_FAILED" == "1" ]]; then
    fail "non-additive CRD change(s) since ${CRD_GUARD_PREV_TAG} (details above).
       The auto-updater blindly re-applies crds.yaml and cannot migrate
       existing CRs. Apply the manual migration to live clusters first
       (kubectl apply over ssh — see docs), then re-run with
       --allow-breaking-crds to acknowledge."
  fi
  log "CRD guard passed — all CRD changes since ${CRD_GUARD_PREV_TAG} are additive"
fi

# ---- 1c. release-impact report -------------------------------------
#
# Three things a release can do to live clusters that the image roll hides:
# RBAC the updater can't apply (escalation prevention), a changed workload
# manifest it doesn't apply, and a changed pod template that restarts every env/addon
# at once when the operator rolls. Both are printed here and appended to
# the GitHub release notes; an addon pod-template change also blocks the
# ship unless acknowledged (below).
RELEASE_IMPACT_FILE="$(mktemp)"
if [[ -n "$CRD_GUARD_PREV_TAG" ]] && python3 -c 'import yaml' >/dev/null 2>&1; then
  if python3 hack/release-impact.py "$CRD_GUARD_PREV_TAG" > "$RELEASE_IMPACT_FILE"; then
    if [[ -s "$RELEASE_IMPACT_FILE" ]]; then
      warn "release impact since ${CRD_GUARD_PREV_TAG} (also goes into the release notes):"
      sed 's/^/    /' "$RELEASE_IMPACT_FILE"
    else
      log "release impact: no un-appliable RBAC, no pod-template changes since ${CRD_GUARD_PREV_TAG}"
    fi
  else
    warn "release-impact report failed; check RBAC and pod-template changes by hand"
    : > "$RELEASE_IMPACT_FILE"
  fi
else
  warn "release-impact report skipped (no previous tag or no PyYAML)"
fi
# Single-replica databases restart together when the operator rolls, so an
# addon pod-template change is a cluster-wide DB outage: make it deliberate.
if grep -q '^- kusoaddon `' "$RELEASE_IMPACT_FILE"; then
  if [[ "$ALLOW_POD_RESTARTS" == "1" ]]; then
    warn "--allow-pod-restarts: shipping an addon pod-template change (every matching addon restarts on upgrade)"
  else
    fail "addon pod template(s) changed since ${CRD_GUARD_PREV_TAG} (see the impact report above).
       Every addon of that kind restarts at once when the operator rolls.
       Re-run with --allow-pod-restarts (make ship: KUSO_RELEASE_ALLOW_POD_RESTARTS=1) to acknowledge."
  fi
fi

# ---- 2. rewrite version files --------------------------------------

if [[ "$CURRENT" != "$VERSION" ]]; then
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "rewrite server-go/internal/version/VERSION + deploy/server-go.yaml + hack/install.sh + cli/{cmd/kusoCli/version/CLI_VERSION,pkg/kusoApi/VERSION} + skills/kuso/SKILL.md: ${CURRENT} → ${VERSION}"
  else
    printf '%s\n' "$VERSION" > server-go/internal/version/VERSION

    # deploy/server-go.yaml: the image: line carries an explicit tag.
    sed -i.bak \
      "s|kuso-server-go:${CURRENT}|kuso-server-go:${VERSION}|g" \
      deploy/server-go.yaml
    rm deploy/server-go.yaml.bak

    # deploy/kuso-activator.yaml: runs the same kuso-server-go image in
    # --activator mode, so its tag must move in lockstep. Tolerant regex
    # (any prior version) so it can't go stale the way KUSO_SERVER_VERSION
    # once did.
    sed -i.bak \
      -E "s|kuso-server-go:v[0-9]+\\.[0-9]+\\.[0-9]+([-A-Za-z0-9.]*)?|kuso-server-go:${VERSION}|g" \
      deploy/kuso-activator.yaml
    rm deploy/kuso-activator.yaml.bak

    # deploy/operator.yaml: same shape — the image: line is the
    # source of truth for `kubectl apply -f deploy/` direct users.
    # Pre-v0.9.4 this was frozen at v0.1.0-dev for releases on end.
    sed -i.bak \
      -E "s|kuso-operator:v[0-9]+\\.[0-9]+\\.[0-9]+([-A-Za-z0-9.]*)?|kuso-operator:${VERSION}|g" \
      deploy/operator.yaml
    rm deploy/operator.yaml.bak

    # hack/install.sh: KUSO_SERVER_VERSION default + KUSO_VERSION
    # (operator pin) default + the sed line that rewrites the deploy
    # yaml during fresh installs.
    #
    # CRITICAL: match whatever the file CURRENTLY holds, not ${CURRENT}.
    # The version-default lines drift out of lockstep with
    # server-go/internal/version/VERSION (the source of ${CURRENT}) —
    # e.g. KUSO_SERVER_VERSION sat at v0.17.0 for many releases while
    # CURRENT marched on, so an `…:-${CURRENT}` anchored sed never
    # matched and the default went stale → fresh installs pulled an old
    # server image and the install's `kubectl wait` timed out. The
    # tolerant `v[0-9]…` regex (same as the KUSO_VERSION line) catches
    # any prior value, so the default is always rewritten to ${VERSION}.
    sed -i.bak \
      -e "s|KUSO_SERVER_VERSION=\"\${KUSO_SERVER_VERSION:-v[0-9][0-9.]*[a-zA-Z0-9.-]*}\"|KUSO_SERVER_VERSION=\"\${KUSO_SERVER_VERSION:-${VERSION}}\"|g" \
      -e "s|KUSO_VERSION=\"\${KUSO_VERSION:-v[0-9][0-9.]*[a-zA-Z0-9.-]*}\"|KUSO_VERSION=\"\${KUSO_VERSION:-${VERSION}}\"|g" \
      -e "s|kuso-server-go:v[0-9][0-9.]*[a-zA-Z0-9.-]*|kuso-server-go:${VERSION}|g" \
      -e "s|server image tag (default: v[0-9][0-9.]*[a-zA-Z0-9.-]*;|server image tag (default: ${VERSION};|g" \
      hack/install.sh
    rm hack/install.sh.bak

    # CLI VERSION embeds (kept in sync so dev builds without ldflags
    # report the right version).
    printf '%s\n' "$VERSION" > cli/cmd/kusoCli/version/CLI_VERSION
    printf '%s\n' "$VERSION" > cli/pkg/kusoApi/VERSION

    # The consumer skill states the release it was checked against.
    sed -i.bak -E "s|current to \*\*v[0-9][0-9.]*[a-zA-Z0-9.-]*\*\*|current to **${VERSION}**|" \
      skills/kuso/SKILL.md
    rm skills/kuso/SKILL.md.bak

    log "rewrote VERSION + deploy/server-go.yaml + hack/install.sh + CLI VERSIONs"
  fi
fi

# ---- 2a. pin the build clone image by digest -----------------------
#
# Every build's clone step runs this third-party image with the repo's
# clone token and writes the source tree buildkit compiles, so a re-pushed
# tag would be source injection across every project. Resolve the tag's
# current registry digest at ship time and bake tag@digest into the
# server binary. Re-resolved every ship,
# so bumping the tag in buildcontroller.go is all an image update needs.
CLONE_IMAGE_GO=server-go/internal/buildcontroller/buildcontroller.go
CLONE_IMAGE_TAG="$(sed -nE 's|^[[:space:]]*defaultCloneImage[[:space:]]*=[[:space:]]*"([^"@]+)(@sha256:[0-9a-f]{64})?"|\1|p' "$CLONE_IMAGE_GO")"
[[ -n "$CLONE_IMAGE_TAG" ]] || fail "could not read defaultCloneImage from ${CLONE_IMAGE_GO}"
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin ${CLONE_IMAGE_TAG} to its registry digest in ${CLONE_IMAGE_GO}"
else
  CLONE_IMAGE_DIGEST="$(docker buildx imagetools inspect "$CLONE_IMAGE_TAG" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
  [[ "$CLONE_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${CLONE_IMAGE_TAG} (got '${CLONE_IMAGE_DIGEST}')"
  CLONE_IMAGE_PINNED="${CLONE_IMAGE_TAG}@${CLONE_IMAGE_DIGEST}"
  sed -i.bak -E "s|^([[:space:]]*defaultCloneImage[[:space:]]*=[[:space:]]*)\"[^\"]+\"|\\1\"${CLONE_IMAGE_PINNED}\"|" "$CLONE_IMAGE_GO"
  rm "${CLONE_IMAGE_GO}.bak"
  grep -q "\"${CLONE_IMAGE_PINNED}\"" "$CLONE_IMAGE_GO" || fail "clone image pin did not land in ${CLONE_IMAGE_GO}"
  log "clone image pinned: ${CLONE_IMAGE_PINNED}"
fi

# ---- 2a+. pin the platform Job images by digest --------------------
#
# Node updates run privileged in the host's PID namespace, Renovate holds a
# GitHub App token, the others get a database, MinIO root or app credential.
# Same scheme as the clone image.
JOB_IMAGE_PINS=(
  "server-go/internal/pkgupdates/apply.go applyImage"
  "server-go/internal/deps/job.go RenovateImage"
  "server-go/internal/http/handlers/backup.go restoreImage"
  "server-go/internal/registryauth/probe.go probeImage"
  "server-go/internal/releaserun/releaserun.go waitForAddonsImage"
  "server-go/internal/addons/s3_rotate.go s3AdminImage"
)
for pin in "${JOB_IMAGE_PINS[@]}"; do
  pin_go="${pin% *}"
  pin_const="${pin#* }"
  pin_tag="$(sed -nE 's|^const '"$pin_const"' = "([^"@]+)(@sha256:[0-9a-f]{64})?"$|\1|p' "$pin_go")"
  [[ -n "$pin_tag" ]] || fail "could not read ${pin_const} from ${pin_go}"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "pin ${pin_tag} to its registry digest in ${pin_go}"
    continue
  fi
  pin_digest="$(docker buildx imagetools inspect "$pin_tag" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
  [[ "$pin_digest" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${pin_tag} (got '${pin_digest}')"
  sed -i.bak -E "s|^(const ${pin_const} = )\"[^\"]+\"|\\1\"${pin_tag}@${pin_digest}\"|" "$pin_go"
  rm "${pin_go}.bak"
  grep -q "^const ${pin_const} = \"${pin_tag}@${pin_digest}\"" "$pin_go" || fail "${pin_const} pin did not land in ${pin_go}"
  log "pinned: ${pin_tag}@${pin_digest}"
done

# The Jobs rendered from YAML: every image there that already has a digest.
JOB_IMAGE_YAML=(
  deploy/postgres-backup.yaml
  operator/helm-charts/kusocron/templates/cronjob.yaml
  operator/helm-charts/kusoaddon/templates/s3.yaml
)
for pin_yaml in "${JOB_IMAGE_YAML[@]}"; do
  pin_tags="$(sed -nE 's|^[[:space:]]*image: "?([^"@[:space:]]+)@sha256:[0-9a-f]{64}"?$|\1|p' "$pin_yaml" | sort -u)"
  [[ -n "$pin_tags" ]] || fail "could not read a pinned image from ${pin_yaml}"
  while IFS= read -r pin_tag; do
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "pin ${pin_tag} to its registry digest in ${pin_yaml}"
      continue
    fi
    pin_digest="$(docker buildx imagetools inspect "$pin_tag" --format '{{json .Manifest}}' 2>/dev/null \
      | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
    [[ "$pin_digest" =~ ^sha256:[0-9a-f]{64}$ ]] \
      || fail "could not resolve the registry digest of ${pin_tag} (got '${pin_digest}')"
    sed -i.bak -E "s#(image: \"?${pin_tag//./\\.})@sha256:[0-9a-f]{64}#\\1@${pin_digest}#" "$pin_yaml"
    rm "${pin_yaml}.bak"
    grep -qF "${pin_tag}@${pin_digest}" "$pin_yaml" || fail "${pin_tag} pin did not land in ${pin_yaml}"
    log "pinned: ${pin_tag}@${pin_digest}"
  done <<<"$pin_tags"
done

# ---- 2a'. pin the incident-agent image by digest -------------------
#
# The incident agent runs with the operator's Claude credentials and
# reads cluster state; its default image must not follow a mutable tag.
# Same scheme as the clone image: the tag stays in the source, the
# digest is re-resolved and baked in on every ship.
AGENT_IMAGE_GO=server-go/internal/incidents/jobs.go
AGENT_IMAGE_REFRESHER=deploy/incident-agent-refresher.yaml
AGENT_IMAGE_TAG="$(sed -nE 's|^const DefaultAgentImage = "([^"@]+)(@sha256:[0-9a-f]{64})?"|\1|p' "$AGENT_IMAGE_GO")"
[[ -n "$AGENT_IMAGE_TAG" ]] || fail "could not read DefaultAgentImage from ${AGENT_IMAGE_GO}"
# The server's Job spec and the image's entrypoint share a contract (how
# the per-Job credentials arrive), so a change under build/incident-agent
# must ship its image in the same release, before the pin resolves :latest.
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]] \
    && { [[ "${KUSO_RELEASE_FORCE_AGENT:-0}" == "1" ]] || [[ -z "${CRD_GUARD_PREV_TAG:-}" ]] \
         || ! git diff --quiet "$CRD_GUARD_PREV_TAG" -- build/incident-agent; }; then
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "make incident-agent-image INCIDENT_AGENT_VERSION=${VERSION} (build/incident-agent changed)"
  else
    log "build/incident-agent changed since ${CRD_GUARD_PREV_TAG:-<none>}: building the incident-agent image"
    make incident-agent-image INCIDENT_AGENT_VERSION="${VERSION}" >/dev/null \
      || fail "incident-agent image build failed"
  fi
fi
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin ${AGENT_IMAGE_TAG} to its registry digest in ${AGENT_IMAGE_GO} + ${AGENT_IMAGE_REFRESHER}"
else
  AGENT_IMAGE_DIGEST="$(docker buildx imagetools inspect "$AGENT_IMAGE_TAG" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
  [[ "$AGENT_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${AGENT_IMAGE_TAG} (got '${AGENT_IMAGE_DIGEST}')"
  AGENT_IMAGE_PINNED="${AGENT_IMAGE_TAG}@${AGENT_IMAGE_DIGEST}"
  sed -i.bak -E "s|^(const DefaultAgentImage = )\"[^\"]+\"|\\1\"${AGENT_IMAGE_PINNED}\"|" "$AGENT_IMAGE_GO"
  rm "${AGENT_IMAGE_GO}.bak"
  sed -i.bak -E "s|image: ghcr.io/sislelabs/kuso-incident-agent:[^[:space:]]+|image: ${AGENT_IMAGE_PINNED}|" "$AGENT_IMAGE_REFRESHER"
  rm "${AGENT_IMAGE_REFRESHER}.bak"
  grep -q "\"${AGENT_IMAGE_PINNED}\"" "$AGENT_IMAGE_GO" || fail "incident-agent image pin did not land in ${AGENT_IMAGE_GO}"
  log "incident-agent image pinned: ${AGENT_IMAGE_PINNED}"
fi

# ---- 2a''. incident-bot image ---------------------------------------
#
# Optional Discord bridge. Nothing rolls it on upgrade, but its manifest
# must name an image built from this source, so it is rebuilt when
# build/incident-bot changed and pinned by digest either way.
BOT_IMAGE=ghcr.io/sislelabs/kuso-incident-bot
BOT_MANIFEST=deploy/incident-bot.yaml
BOT_TAG="$(sed -nE "s|^[[:space:]]*image: ${BOT_IMAGE}:([^@[:space:]]+).*|\1|p" "$BOT_MANIFEST")"
[[ -n "$BOT_TAG" ]] || fail "could not read the incident-bot image tag from ${BOT_MANIFEST}"
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]] \
    && { [[ "${KUSO_RELEASE_FORCE_BOT:-0}" == "1" ]] || [[ -z "${CRD_GUARD_PREV_TAG:-}" ]] \
         || ! git diff --quiet "$CRD_GUARD_PREV_TAG" -- build/incident-bot; }; then
  BOT_TAG="$VERSION"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "make incident-bot-image INCIDENT_BOT_VERSION=${VERSION} (build/incident-bot changed)"
  else
    log "build/incident-bot changed since ${CRD_GUARD_PREV_TAG:-<none>}: building the incident-bot image"
    make incident-bot-image INCIDENT_BOT_VERSION="${VERSION}" >/dev/null \
      || fail "incident-bot image build failed"
  fi
fi
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin ${BOT_IMAGE}:${BOT_TAG} to its registry digest in ${BOT_MANIFEST}"
else
  BOT_IMAGE_DIGEST="$(docker buildx imagetools inspect "${BOT_IMAGE}:${BOT_TAG}" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
  [[ "$BOT_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${BOT_IMAGE}:${BOT_TAG} (got '${BOT_IMAGE_DIGEST}')"
  sed -i.bak -E "s|image: ${BOT_IMAGE}:[^[:space:]]+|image: ${BOT_IMAGE}:${BOT_TAG}@${BOT_IMAGE_DIGEST}|" "$BOT_MANIFEST"
  rm "${BOT_MANIFEST}.bak"
  grep -q "image: ${BOT_IMAGE}:${BOT_TAG}@${BOT_IMAGE_DIGEST}" "$BOT_MANIFEST" || fail "incident-bot image pin did not land in ${BOT_MANIFEST}"
  log "incident-bot image pinned: ${BOT_IMAGE}:${BOT_TAG}@${BOT_IMAGE_DIGEST}"
fi

# ---- 2b. CHANGELOG -------------------------------------------------
#
# git-cliff regenerates the full release history from commit messages.
# We then split it at the 50-release line: the most recent 50 stay in
# CHANGELOG.md (the file shipped + rendered on GitHub); older entries
# get pushed to CHANGELOG.archive.md. Without the cap CHANGELOG.md
# grows unboundedly — every release adds another section, and after
# 150+ releases the file is 80+ KB of mostly-irrelevant history that
# slows PR diffs + SPA loads.
#
# Skipped silently if git-cliff isn't on PATH — the release still
# ships, just without an updated changelog.

CHANGELOG_KEEP_RELEASES=50

if [[ -f cliff.toml ]] && command -v git-cliff >/dev/null 2>&1; then
  log "regenerating CHANGELOG.md (git-cliff, keep last $CHANGELOG_KEEP_RELEASES releases)"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "git-cliff -c cliff.toml --tag $VERSION -o /tmp/changelog-full.md && split at release #$CHANGELOG_KEEP_RELEASES"
  else
    git-cliff -c cliff.toml --tag "$VERSION" -o /tmp/kuso-changelog-full.md >/dev/null
    # Find the line number where release #(KEEP+1) begins. awk counts
    # `## [vX.Y.Z]` headers; when the count crosses the threshold we
    # capture the line number and stop.
    cutoff_line=$(awk -v k="$CHANGELOG_KEEP_RELEASES" '
      /^## \[/ { count++; if (count == k+1) { print NR; exit } }
    ' /tmp/kuso-changelog-full.md)
    if [[ -z "$cutoff_line" ]]; then
      # Fewer than KEEP+1 releases — nothing to archive yet, just
      # publish the full history.
      cp /tmp/kuso-changelog-full.md CHANGELOG.md
    else
      head_lines=$((cutoff_line - 1))
      head -n "$head_lines" /tmp/kuso-changelog-full.md > /tmp/kuso-changelog-recent.md
      tail -n +"$cutoff_line" /tmp/kuso-changelog-full.md > /tmp/kuso-changelog-older.md
      # Recent file + archive-link footer.
      {
        cat /tmp/kuso-changelog-recent.md
        printf '\n---\n\nOlder releases archived in [CHANGELOG.archive.md](./CHANGELOG.archive.md).\n\n<!-- generated by git-cliff -->\n'
      } > CHANGELOG.md
      # Archive: stable header + the older slice. Append-only is wrong
      # here (one cliff regeneration emits the whole history); we
      # rebuild the archive from the older slice every release so the
      # exact same content always lands in the same file.
      {
        printf '# Changelog archive\n\nOlder release entries split out of the main CHANGELOG.md once it grew past %d releases. Promoted out of the main file release-by-release.\n\n' "$CHANGELOG_KEEP_RELEASES"
        cat /tmp/kuso-changelog-older.md
      } > CHANGELOG.archive.md
    fi
    rm -f /tmp/kuso-changelog-full.md /tmp/kuso-changelog-recent.md /tmp/kuso-changelog-older.md
  fi
elif [[ -f cliff.toml ]]; then
  warn "cliff.toml present but git-cliff not on PATH — skipping CHANGELOG regen (brew install git-cliff)"
fi

# ---- 3. web build (only when local-rolling) ------------------------
#
# The Dockerfile's first stage runs `npm ci && next build` itself, so
# the local web build was duplicated work for every `make ship` —
# 30-45s extra wall time, identical bytes. We only need a local build
# when KUSO_RELEASE_ROLL=1 wants to set the deploy/*.yaml's image tag
# AND something embeds web from local disk (it doesn't, but keeping
# the door open). For the standard ship path, skip entirely.

if [[ "${KUSO_RELEASE_ROLL:-0}" == "1" ]] && [[ -d web ]]; then
  log "building web (local-roll path)"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "(cd web && (pnpm build || npm run build)) → server-go/internal/web/dist/"
  elif command -v pnpm >/dev/null 2>&1; then
    (cd web && pnpm build >/dev/null) || fail "web build failed (pnpm)"
  elif command -v npm >/dev/null 2>&1; then
    (cd web && npm run build --silent >/dev/null) || fail "web build failed (npm)"
  else
    warn "neither pnpm nor npm on PATH — assuming web/dist is already current"
  fi
fi

# ---- 3-pre. platforms -------------------------------------------
#
# Every image kuso installs is one multi-arch index per tag. The digest
# pinned in release.json is the index's, so one signed reference serves
# both CPU types. release.json lists the platforms for the installer and
# the updater to check.
RELEASE_PLATFORMS=(linux/amd64 linux/arm64)
RELEASE_PLATFORM_LIST="$(IFS=,; echo "${RELEASE_PLATFORMS[*]}")"

# image_has_platforms REF PLATFORM... succeeds when REF is a multi-arch
# index that carries every PLATFORM. A single-arch tag fails, which is
# what makes the build steps below re-push an amd64-only tag as multi-arch.
image_has_platforms() {
  local ref="$1" plats
  shift
  plats="$(docker buildx imagetools inspect "$ref" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys
m = json.load(sys.stdin)
print(" ".join(d["platform"]["os"] + "/" + d["platform"]["architecture"] for d in m.get("manifests", []) if d.get("platform")))' 2>/dev/null)" || return 1
  local p
  for p in "$@"; do
    [[ " $plats " == *" $p "* ]] || return 1
  done
}

# ---- 3a. operator image tag -------------------------------------
#
# Decide what operator image to bake into release.json. Two paths:
#
#   - operator/ changed since last tag → build + push at $VERSION
#     (so the new server has a matching operator).
#   - operator/ unchanged → reuse the last operator tag actually
#     present on ghcr (queried at release time so we don't chase
#     phantom tags). KUSO_RELEASE_OPERATOR_VERSION overrides both.

operator_should_build() {
  if [[ "${KUSO_RELEASE_OPERATOR:-auto}" == "1" ]]; then
    return 0
  fi
  if [[ "${KUSO_RELEASE_OPERATOR:-auto}" == "0" ]]; then
    return 1
  fi
  local last="$CRD_GUARD_PREV_TAG"
  if [[ -z "$last" ]]; then
    # No previous tag → can't diff. Build to be safe.
    return 0
  fi
  # build/backup/ counts: the kusoaddon chart inside the operator image is
  # the only thing that names the backup image.
  if ! git diff --quiet "$last"..HEAD -- operator/ build/backup/; then
    return 0
  fi
  # A reused tag has to run on every platform this release claims.
  local reuse
  reuse="$(latest_ghcr_tag sislelabs/kuso-operator)"
  if [[ -n "$reuse" ]] && ! image_has_platforms "${OPERATOR_IMAGE}:${reuse}" "${RELEASE_PLATFORMS[@]}"; then
    return 0
  fi
  return 1
}

if [[ -n "${KUSO_RELEASE_OPERATOR_VERSION:-}" ]]; then
  OPERATOR_VERSION="$KUSO_RELEASE_OPERATOR_VERSION"
elif operator_should_build; then
  OPERATOR_VERSION="$VERSION"
else
  OPERATOR_VERSION="$(latest_ghcr_tag sislelabs/kuso-operator)"
  if [[ -z "$OPERATOR_VERSION" ]]; then
    warn "couldn't query ghcr for operator tags; falling back to ${VERSION}"
    OPERATOR_VERSION="$VERSION"
  else
    log "operator/ unchanged — release.json will pin operator to last built tag ${OPERATOR_VERSION}"
  fi
fi

# Correct the eager operator pin from step 2. The version-bump block
# rewrote deploy/operator.yaml + install.sh's KUSO_VERSION default to
# ${VERSION} unconditionally — BUT when operator/ is unchanged we do NOT
# build+push an operator image at ${VERSION}, so that pin dangles. Fresh
# installs (`kubectl apply -f deploy/operator.yaml`, or install.sh which
# fetches the same file) then pull a 404 tag → ImagePullBackOff → the
# install's `kubectl wait` times out. This bit v0.18.69: server shipped
# at v0.18.69 but the operator image only existed up to v0.18.68, so the
# deploy yaml pointed at a phantom kuso-operator:v0.18.69.
#
# release.json was always correct (it pins OPERATOR_VERSION via the
# query above), so auto-updating clusters were fine — only the
# kubectl-apply / fresh-install path broke. Re-stamp the two install
# sources to the tag we actually pinned so all three paths agree.
if [[ "$OPERATOR_VERSION" != "$VERSION" && "$CURRENT" != "$VERSION" ]]; then
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "re-stamp deploy/operator.yaml + install.sh KUSO_VERSION default: ${VERSION} → ${OPERATOR_VERSION} (operator not rebuilt this release)"
  else
    log "operator not rebuilt — re-stamping install sources to real operator tag ${OPERATOR_VERSION} (was ${VERSION})"
    sed -i.bak \
      -E "s|kuso-operator:v[0-9]+\\.[0-9]+\\.[0-9]+([-A-Za-z0-9.]*)?|kuso-operator:${OPERATOR_VERSION}|g" \
      deploy/operator.yaml
    rm deploy/operator.yaml.bak
    sed -i.bak \
      -e "s|KUSO_VERSION=\"\${KUSO_VERSION:-v[0-9][0-9.]*[a-zA-Z0-9.-]*}\"|KUSO_VERSION=\"\${KUSO_VERSION:-${OPERATOR_VERSION}}\"|g" \
      hack/install.sh
    rm hack/install.sh.bak
  fi
fi

# The re-stamp above MUST run before 3b: the server image embeds a copy
# of hack/install.sh, and syncing it earlier baked the eager
# KUSO_VERSION=${VERSION} pin into every instance's /install.sh (an
# operator tag that was never built → ImagePullBackOff on fresh installs).

# ---- 3b. sync install scripts into the server-go embed -------------
#
# server-go embeds hack/install.sh and hack/install-cli.sh so a running
# instance can serve them at /install.sh and /install-cli.sh — bypassing
# the 5-minute raw.githubusercontent.com cache. Go's go:embed can't
# reach into ../../hack/, so we copy them into the embed dir first.
log "syncing install scripts into server-go embed"
if [[ "$DRY_RUN" == "1" ]]; then
  dry "cp hack/install{,-cli}.sh server-go/internal/installscripts/scripts/"
else
  cp hack/install.sh server-go/internal/installscripts/scripts/install.sh
  cp hack/install-cli.sh server-go/internal/installscripts/scripts/install-cli.sh
fi

# ---- 3c. third-party notices ----------------------------------------
#
# The licences of the Go modules and npm packages in what we ship ask for
# their text to go along. In the build context for the server image, and a
# release asset for the binaries.
NOTICES=licenses/THIRD_PARTY_NOTICES
if [[ "$DRY_RUN" == "1" ]]; then
  dry "python3 hack/third-party-notices.py ${NOTICES}"
else
  python3 hack/third-party-notices.py "$NOTICES" || fail "could not collect the third-party licence notices"
fi

# ---- 4-pre. nixpacks builder image ----------------------------------
#
# Init-container image used by build Jobs when strategy=nixpacks.
# Bakes the nixpacks binary so each build doesn't curl|tar 30 MB from
# GitHub Releases. Tagged with the *nixpacks version* (not the kuso
# version) so the chart can pin to a specific nixpacks release; the
# :latest tag is pushed in parallel so a fresh install picks the
# current one.

NIXPACKS_VERSION="${KUSO_RELEASE_NIXPACKS_VERSION:-1.41.0}"
NIXPACKS_IMAGE="${KUSO_RELEASE_NIXPACKS_IMAGE:-ghcr.io/sislelabs/kuso-nixpacks}"
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  # The nixpacks image is tagged by the *nixpacks* version, not the
  # kuso release version — so it's stable across kuso ships unless
  # NIXPACKS_VERSION bumps. Cheap probe via docker buildx imagetools
  # against the registry tag; on hit we skip the whole 30 MB push.
  # That makes flaky-ghcr re-shipping idempotent (the previous push
  # of v0.9.5 timed out at this step after 10000s on layer push).
  # A change under build/nixpacks since the previous release rebuilds it
  # under the same tag; KUSO_RELEASE_FORCE_NIXPACKS=1 rebuilds regardless.
  if [[ "${KUSO_RELEASE_FORCE_NIXPACKS:-0}" != "1" ]] \
      && [[ -n "${CRD_GUARD_PREV_TAG:-}" ]] && git diff --quiet "$CRD_GUARD_PREV_TAG" -- build/nixpacks \
      && image_has_platforms "${NIXPACKS_IMAGE}:${NIXPACKS_VERSION}" linux/amd64 linux/arm64; then
    log "nixpacks image ${NIXPACKS_IMAGE}:${NIXPACKS_VERSION} already on ghcr — skipping rebuild"
  else
    log "docker buildx → ${NIXPACKS_IMAGE}:${NIXPACKS_VERSION} (+ :latest)"
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "docker buildx build --platform linux/amd64,linux/arm64 --push --build-arg NIXPACKS_VERSION=${NIXPACKS_VERSION} -t ${NIXPACKS_IMAGE}:${NIXPACKS_VERSION} -t ${NIXPACKS_IMAGE}:latest -f build/nixpacks/Dockerfile build/nixpacks"
    else
      docker buildx build \
        --platform linux/amd64,linux/arm64 \
        --push \
        --build-arg "NIXPACKS_VERSION=${NIXPACKS_VERSION}" \
        -t "${NIXPACKS_IMAGE}:${NIXPACKS_VERSION}" \
        -t "${NIXPACKS_IMAGE}:latest" \
        -f build/nixpacks/Dockerfile \
        build/nixpacks >/dev/null
      log "nixpacks image pushed: ${NIXPACKS_IMAGE}:${NIXPACKS_VERSION}"
    fi
  fi
fi

# ---- 4-pre. env-detect image ----------------------------------------
#
# Bakes ripgrep + jq into a small alpine image so the env-detect
# init container runs as runAsUser:1000 instead of `apk add`-as-root
# at runtime. Tagged with KUSO_RELEASE_ENV_DETECT_TAG (default "v1"
# — bump on Dockerfile changes) so the chart can pin a known good
# image even when its own version stays put. Same idempotent
# inspect-before-build dance as the nixpacks image.

ENV_DETECT_TAG="${KUSO_RELEASE_ENV_DETECT_TAG:-v2}"
ENV_DETECT_IMAGE="${KUSO_RELEASE_ENV_DETECT_IMAGE:-ghcr.io/sislelabs/kuso-env-detect}"
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  if [[ "${KUSO_RELEASE_FORCE_ENV_DETECT:-0}" != "1" ]] \
      && [[ -n "${CRD_GUARD_PREV_TAG:-}" ]] && git diff --quiet "$CRD_GUARD_PREV_TAG" -- build/env-detect \
      && image_has_platforms "${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG}" linux/amd64 linux/arm64; then
    log "env-detect image ${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG} already on ghcr — skipping rebuild"
  else
    log "docker buildx → ${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG} (+ :latest)"
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "docker buildx build --platform linux/amd64,linux/arm64 --push -t ${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG} -t ${ENV_DETECT_IMAGE}:latest -f build/env-detect/Dockerfile build/env-detect"
    else
      docker buildx build \
        --platform linux/amd64,linux/arm64 \
        --push \
        -t "${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG}" \
        -t "${ENV_DETECT_IMAGE}:latest" \
        -f build/env-detect/Dockerfile \
        build/env-detect >/dev/null
      log "env-detect image pushed: ${ENV_DETECT_IMAGE}:${ENV_DETECT_TAG}"
    fi
  fi
fi

# ---- 4-pre. backup image + digest pin -------------------------------
#
# ghcr.io/sislelabs/kuso-backup runs every addon backup CronJob and every
# restore, drill, snapshot and preview-seed Job, which follow the addon's
# placement onto any node, so it must exist for arm64 as well as amd64.
# Those Jobs get every addon's DB password, the S3 credentials and the
# backup keys, so they must not follow a mutable tag: the image is built
# here (before the server image, so the pin is compiled in), its digest is
# resolved, and kuso-backup:${VERSION}@sha256 is baked into
# server-go/internal/backup/image.go, the kusoaddon chart default and the
# control-plane backup CronJob. The chart pin reaches clusters with the next
# operator image built from it.
BACKUP_IMAGE="${KUSO_RELEASE_BACKUP_IMAGE:-ghcr.io/sislelabs/kuso-backup}"
BACKUP_IMAGE_GO=server-go/internal/backup/image.go
BACKUP_IMAGE_CHART=operator/helm-charts/kusoaddon/templates/_helpers.tpl
BACKUP_IMAGE_CP=deploy/postgres-backup.yaml
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  log "docker buildx linux/amd64,linux/arm64 → ${BACKUP_IMAGE}:${VERSION} (+ :latest)"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "docker buildx build --platform linux/amd64,linux/arm64 --push -t ${BACKUP_IMAGE}:${VERSION} -t ${BACKUP_IMAGE}:latest -f build/backup/Dockerfile build/backup"
  else
    latest_tag=()
    [[ "$RELEASE_LATEST" != "true" ]] || latest_tag=(-t "${BACKUP_IMAGE}:latest")
    docker buildx build \
      --platform linux/amd64,linux/arm64 \
      --push \
      -t "${BACKUP_IMAGE}:${VERSION}" \
      ${latest_tag[@]+"${latest_tag[@]}"} \
      -f build/backup/Dockerfile \
      build/backup >/dev/null
    # Capture first: grep -q exits on the first match, and under pipefail
    # the SIGPIPE it sends imagetools failed the check on a good image.
    backup_manifest="$(docker buildx imagetools inspect "${BACKUP_IMAGE}:${VERSION}" 2>/dev/null)" \
      || fail "cannot inspect ${BACKUP_IMAGE}:${VERSION}"
    for arch in amd64 arm64; do
      grep -q "linux/${arch}" <<<"$backup_manifest" \
        || fail "${BACKUP_IMAGE}:${VERSION} has no linux/${arch} variant"
    done
    log "backup image pushed: ${BACKUP_IMAGE}:${VERSION} (amd64+arm64)"
  fi
fi
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin ${BACKUP_IMAGE}:${VERSION} to its registry digest in ${BACKUP_IMAGE_GO} + ${BACKUP_IMAGE_CHART} + ${BACKUP_IMAGE_CP}"
else
  BACKUP_IMAGE_DIGEST="$(docker buildx imagetools inspect "${BACKUP_IMAGE}:${VERSION}" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
  [[ "$BACKUP_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${BACKUP_IMAGE}:${VERSION} (got '${BACKUP_IMAGE_DIGEST}')"
  BACKUP_IMAGE_PINNED="${BACKUP_IMAGE}:${VERSION}@${BACKUP_IMAGE_DIGEST}"
  sed -i.bak -E "s|^(const DefaultImage = )\"[^\"]+\"|\\1\"${BACKUP_IMAGE_PINNED}\"|" "$BACKUP_IMAGE_GO"
  rm "${BACKUP_IMAGE_GO}.bak"
  sed -i.bak -E "s|^ghcr\.io/sislelabs/kuso-backup:[^[:space:]]+$|${BACKUP_IMAGE_PINNED}|" "$BACKUP_IMAGE_CHART"
  rm "${BACKUP_IMAGE_CHART}.bak"
  sed -i.bak -E "s|^([[:space:]]*image: )ghcr\.io/sislelabs/kuso-backup:[^[:space:]]+$|\\1${BACKUP_IMAGE_PINNED}|" "$BACKUP_IMAGE_CP"
  rm "${BACKUP_IMAGE_CP}.bak"
  grep -q "\"${BACKUP_IMAGE_PINNED}\"" "$BACKUP_IMAGE_GO" || fail "backup image pin did not land in ${BACKUP_IMAGE_GO}"
  grep -qx "${BACKUP_IMAGE_PINNED}" "$BACKUP_IMAGE_CHART" || fail "backup image pin did not land in ${BACKUP_IMAGE_CHART}"
  grep -q "image: ${BACKUP_IMAGE_PINNED}\$" "$BACKUP_IMAGE_CP" || fail "backup image pin did not land in ${BACKUP_IMAGE_CP}"
  log "backup image pinned: ${BACKUP_IMAGE_PINNED}"
fi

# ---- 4-pre. pin build-Job images by digest -------------------------
#
# The build Job's buildkit client holds the registry-wide push
# credential; env-detect, nixpacks and the static builder run with the
# source tree and build env. Same scheme as the clone image: the tags
# stay in imagepins.go, the digests are re-resolved on every ship (after
# the env-detect/nixpacks pushes above) and baked into the server binary.
IMAGE_PINS_GO=server-go/internal/buildcontroller/imagepins.go
PIN_REFS="$(sed -nE 's|^[[:space:]]*"([^"]+)":[[:space:]]*"(sha256:[0-9a-f]{64})?",[[:space:]]*$|\1|p' "$IMAGE_PINS_GO")"
[[ -n "$PIN_REFS" ]] || fail "could not read the build image pins from ${IMAGE_PINS_GO}"
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin $(echo "$PIN_REFS" | wc -l | tr -d ' ') build images to their registry digests in ${IMAGE_PINS_GO}"
else
  while IFS= read -r ref; do
    dg="$(docker buildx imagetools inspect "$ref" --format '{{json .Manifest}}' 2>/dev/null \
      | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
    [[ "$dg" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "could not resolve the registry digest of ${ref} (got '${dg}')"
    docker buildx imagetools inspect "${ref}@${dg}" >/dev/null 2>&1 \
      || fail "${ref}@${dg} does not resolve; refusing to pin it"
    ref_re="${ref//./\\.}"
    sed -i.bak -E "s|^([[:space:]]*\"${ref_re}\":[[:space:]]*)\"[^\"]*\"|\\1\"${dg}\"|" "$IMAGE_PINS_GO"
    rm "${IMAGE_PINS_GO}.bak"
    grep -qF "\"${ref}\":" "$IMAGE_PINS_GO" && grep -qF "\"${dg}\"" "$IMAGE_PINS_GO" \
      || fail "build image pin for ${ref} did not land in ${IMAGE_PINS_GO}"
    log "build image pinned: ${ref}@${dg}"
  done <<<"$PIN_REFS"
fi

# ---- 4-pre. the release commit's tree -------------------------------
#
# CI runs on the release commit only after it is published, and that commit
# holds rewrites no earlier run saw. Finish them here and run the cheap checks
# on the result before anything that carries VERSION goes out to servers.
COMMIT_FILES=(
  server-go/internal/version/VERSION
  deploy/server-go.yaml
  deploy/operator.yaml
  # kuso-activator.yaml's image tag is rewritten in the version-bump
  # step (it runs the kuso-server-go image); it MUST be committed too,
  # else the released tag ships an activator pinned to the PREVIOUS
  # version. v0.18.74 shipped that bug — the sed bumped it but it was
  # never staged, so the tag's activator pointed at v0.18.73.
  deploy/kuso-activator.yaml
  hack/install.sh
  server-go/internal/installscripts/scripts/install.sh
  cli/cmd/kusoCli/version/CLI_VERSION
  cli/pkg/kusoApi/VERSION
  skills/kuso/SKILL.md
  # The clone-image digest pin from step 2a.
  server-go/internal/buildcontroller/buildcontroller.go
  # The platform Job digest pins from step 2a+.
  "${JOB_IMAGE_PINS[@]% *}"
  "${JOB_IMAGE_YAML[@]}"
  # The incident-agent digest pin from step 2a'.
  server-go/internal/incidents/jobs.go
  deploy/incident-agent-refresher.yaml
  deploy/incident-bot.yaml
  # The build-image digest pins from step 4-pre.
  server-go/internal/buildcontroller/imagepins.go
  # The backup-image digest pin from step 4-pre.
  server-go/internal/backup/image.go
  operator/helm-charts/kusoaddon/templates/_helpers.tpl
  # Every manifest published so far, from the tree step below.
  server-go/internal/platformdrift/released.json
  # The release's schema, from the tree step below.
  server-go/internal/http/handlers/backup_cp_generations_test.go
  server-go/internal/http/handlers/testdata/schema_generations
)
# Include CHANGELOG.md if git-cliff regenerated it (see step 4d).
[[ -f CHANGELOG.md ]] && COMMIT_FILES+=(CHANGELOG.md)
# The archive rotation rewrites CHANGELOG.archive.md in the same step;
# leaving it unstaged strands a dirty tree that fails the NEXT ship's
# clean-tree gate (bit v0.18.124 and v0.18.125).
[[ -f CHANGELOG.archive.md ]] && COMMIT_FILES+=(CHANGELOG.archive.md)

finish_release_tree() {
  local f go_files=()
  python3 hack/schema-generation.py "$VERSION" || fail "could not record the schema of ${VERSION}"
  for f in "${COMMIT_FILES[@]}"; do
    [[ "$f" != *.go ]] || go_files+=("$f")
  done
  gofmt -w "${go_files[@]}" || fail "gofmt failed on the rewritten Go files"
  # The manifests of every release up to this one: an install that applied
  # one of them unedited gets the next release's without being asked. After
  # the last pin into deploy/, before the image build, which embeds the file.
  (cd server-go && KUSO_UPDATE_RELEASED=1 go test -count=1 ./internal/platformdrift -run '^TestReleasedManifestsAreKnown$' >/dev/null) \
    || fail "could not list the released manifests (server-go/internal/platformdrift/released.json)"
}

check_release_tree() {
  local f p listed stray=""
  while IFS= read -r f; do
    listed=0
    for p in "${COMMIT_FILES[@]}"; do
      [[ "$f" != "$p" && "$f" != "$p"/* ]] || listed=1
    done
    [[ "$listed" == "1" ]] || stray+=" $f"
  done < <(git diff --name-only HEAD)
  if [[ -n "$stray" ]]; then
    # An allowed dirty tree has changes of its own.
    [[ ",$GATE_FORCED," == *,dirty,* ]] \
      || fail "rewritten, but not part of the release commit (add to COMMIT_FILES):${stray}"
    warn "not part of the release commit:${stray}"
  fi
  BASE=HEAD hack/ci/audit.sh fast || fail "the release commit would fail CI's checks (above); nothing is published yet"
}

if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" || "${KUSO_RELEASE_COMMIT:-0}" == "1" ]]; then
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "record the schema of ${VERSION} (hack/schema-generation.py), gofmt the rewritten files, list the released manifests, hack/ci/audit.sh fast"
  else
    finish_release_tree
    check_release_tree
    log "release tree checked: gofmt, scripts, sandbox manifests, schema generation"
  fi
fi

# ---- 4. cross-build + push ------------------------------------------
#
# Skipped when KUSO_RELEASE_SKIP_BUILD=1 — used by `make roll` when CI
# already built + pushed the image and we just need to flip the live
# cluster to it.

if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  log "docker buildx --platform ${RELEASE_PLATFORM_LIST} → ${KUSO_RELEASE_IMAGE}:${VERSION}"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "docker buildx build --platform ${RELEASE_PLATFORM_LIST} --push -t ${KUSO_RELEASE_IMAGE}:${VERSION} -f server-go/Dockerfile ."
  else
    docker buildx build \
      --platform "$RELEASE_PLATFORM_LIST" \
      --push \
      -t "${KUSO_RELEASE_IMAGE}:${VERSION}" \
      -f server-go/Dockerfile \
      . >/dev/null
  fi
else
  log "skipping docker build (KUSO_RELEASE_SKIP_BUILD=1) — assuming ${KUSO_RELEASE_IMAGE}:${VERSION} already on registry"
fi

if [[ "$DRY_RUN" != "1" ]]; then log "image pushed: ${KUSO_RELEASE_IMAGE}:${VERSION}"; fi

# ---- 4a2. updater image --------------------------------------------
#
# The in-cluster updater Job pulls
# `ghcr.io/sislelabs/kuso-updater:${VERSION}`. Without a versioned tag
# matching this release, every `kuso upgrade` from this version
# forward fails with ImagePullBackOff. We rebuild + retag both
# :${VERSION} and :latest on every release. The image rarely changes
# (alpine + kubectl + a small entrypoint script), but tagging cheaply
# keeps the path predictable.

UPDATER_IMAGE="${KUSO_RELEASE_UPDATER_IMAGE:-ghcr.io/sislelabs/kuso-updater}"
if [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  log "docker buildx → ${UPDATER_IMAGE}:${VERSION} (+ :latest)"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "docker buildx build --platform ${RELEASE_PLATFORM_LIST} --push -t ${UPDATER_IMAGE}:${VERSION} -t ${UPDATER_IMAGE}:latest -f build/updater/Dockerfile build/updater"
  else
    latest_tag=()
    [[ "$RELEASE_LATEST" != "true" ]] || latest_tag=(-t "${UPDATER_IMAGE}:latest")
    docker buildx build \
      --platform "$RELEASE_PLATFORM_LIST" \
      --push \
      -t "${UPDATER_IMAGE}:${VERSION}" \
      ${latest_tag[@]+"${latest_tag[@]}"} \
      -f build/updater/Dockerfile \
      build/updater >/dev/null
    log "updater image pushed: ${UPDATER_IMAGE}:${VERSION}"
  fi
fi

# ---- 4a3b. operator image build ----------------------------------
#
# OPERATOR_VERSION and the install-source re-stamp were resolved in
# step 3a (before the embed sync); only the build+push happens here.

if operator_should_build && [[ "${KUSO_RELEASE_SKIP_BUILD:-0}" != "1" ]]; then
  log "building operator image ${OPERATOR_IMAGE}:${OPERATOR_VERSION}"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "docker buildx build --platform ${RELEASE_PLATFORM_LIST} --push -t ${OPERATOR_IMAGE}:${OPERATOR_VERSION} -f operator/Dockerfile operator"
  else
    docker buildx build \
      --platform "$RELEASE_PLATFORM_LIST" \
      --push \
      -t "${OPERATOR_IMAGE}:${OPERATOR_VERSION}" \
      -f operator/Dockerfile \
      operator >/dev/null
    log "operator image pushed: ${OPERATOR_IMAGE}:${OPERATOR_VERSION}"
  fi
fi

# ---- 4a4. ghcr visibility precheck ---------------------------------
#
# Brand-new container packages on ghcr default to private even when
# the org's other packages are public. Symptom: the GitHub release
# publishes successfully, the kube updater Job pulls the new image,
# gets a 401 from the ghcr token endpoint, and crashloops in
# ImagePullBackOff. Discovered the hard way on v0.11.1 when the
# kuso-updater image (added in a recent release) had never been
# flipped to public — the cluster stayed on the prior version while
# the updater Job re-tried forever and the notifications channel
# flooded with "Pod crashed" alerts.
#
# GitHub's REST API does NOT expose a container-package-visibility-
# change endpoint (only the web UI does), so we can't auto-fix.
# What we CAN do is detect the condition and fail loudly before we
# publish the GH release — if a release.json points at unpullable
# images, every cluster on auto-update would try, fail, and alert.
#
# Runs AFTER the operator block so OPERATOR_VERSION is bound — when
# operator/ is unchanged since the last tag, that variable is set
# by the latest_ghcr_tag query above, not by the build path.
#
# Skip via KUSO_RELEASE_SKIP_VISIBILITY_CHECK=1 (e.g. for a release
# of a not-yet-public image when the dev cluster has a pull-secret
# wired up — rare).
if [[ "${KUSO_RELEASE_SKIP_VISIBILITY_CHECK:-0}" != "1" && "$DRY_RUN" != "1" ]]; then
  log "checking ghcr image visibility (anonymous pull)"
  visibility_failures=()
  # Belt-and-suspenders: also check the operator tag actually baked into
  # the INSTALL sources, not just OPERATOR_VERSION (release.json's pin).
  # release.json was always correct in the v0.18.69 incident — what
  # broke was deploy/operator.yaml pointing at a phantom tag the
  # fresh-install path pulls directly. Reading the tag back out of the
  # file (rather than trusting a variable) catches the whole class of
  # "install source points at an unpushed image" bugs, however it got
  # there. The set collapses to one entry when everything agrees.
  declare -a OPERATOR_PIN_CHECKS=("${OPERATOR_IMAGE}:${OPERATOR_VERSION}")
  deploy_op_tag="$(sed -nE 's|.*image:[[:space:]]*ghcr.io/sislelabs/kuso-operator:([A-Za-z0-9._-]+).*|\1|p' deploy/operator.yaml | head -1)"
  if [[ -n "$deploy_op_tag" ]]; then
    OPERATOR_PIN_CHECKS+=("${OPERATOR_IMAGE}:${deploy_op_tag}")
  fi
  install_op_tag="$(sed -nE 's|^KUSO_VERSION="\$\{KUSO_VERSION:-([^}]+)\}".*|\1|p' hack/install.sh | head -1)"
  if [[ -n "$install_op_tag" ]]; then
    OPERATOR_PIN_CHECKS+=("${OPERATOR_IMAGE}:${install_op_tag}")
  fi
  # Dedupe so we don't HEAD the same manifest three times.
  mapfile -t OPERATOR_PIN_CHECKS < <(printf '%s\n' "${OPERATOR_PIN_CHECKS[@]}" | sort -u)
  for img in "${KUSO_RELEASE_IMAGE}:${VERSION}" "${OPERATOR_PIN_CHECKS[@]}" "${UPDATER_IMAGE}:${VERSION}"; do
    repo_part="${img%:*}"     # strip :tag
    ref_part="${img##*:}"     # tag only
    path="${repo_part#ghcr.io/}"
    # ghcr's anonymous-pull flow: GET /token first to mint an anon
    # bearer, then HEAD /manifests with that bearer. A public package
    # returns 200; a private one returns 401 on the manifest step
    # (the token endpoint itself returns 200 for both).
    token=$(curl -sSL "https://ghcr.io/token?scope=repository:${path}:pull&service=ghcr.io" 2>/dev/null \
      | sed -nE 's/.*"token"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' || true)
    if [[ -z "$token" ]]; then
      visibility_failures+=("${img} (token mint failed)")
      continue
    fi
    code=$(curl -sSL -o /dev/null -w "%{http_code}" \
      -H "Authorization: Bearer ${token}" \
      -H "Accept: application/vnd.oci.image.index.v1+json" \
      "https://ghcr.io/v2/${path}/manifests/${ref_part}" 2>/dev/null || echo "000")
    if [[ "$code" == "200" ]]; then
      log "  ${img} ✓ public"
    else
      visibility_failures+=("${img} (HTTP $code)")
    fi
  done
  if [[ ${#visibility_failures[@]} -gt 0 ]]; then
    msg="the following images are not publicly pullable from ghcr (kube nodes won't be able to fetch them without imagePullSecrets):"
    for f in "${visibility_failures[@]}"; do
      msg="${msg}
       - ${f}"
    done
    msg="${msg}
       Fix: open each package's settings page on GitHub and flip
       visibility to Public. For sislelabs packages:
         https://github.com/orgs/sislelabs/packages/container/<name>/settings
       Then re-run \`make ship VERSION=${VERSION}\` (or skip the
       check with KUSO_RELEASE_SKIP_VISIBILITY_CHECK=1 if you know
       the cluster has a pull-secret for them)."
    fail "${msg}"
  fi
fi

# ---- 4b. release.json + crds.yaml + GH release ---------------------
#
# The kuso self-updater (server-go/internal/updater) reads release.json
# from the latest GitHub release to figure out what to upgrade to and
# whether the CRD changes are auto-applyable. We emit the manifest +
# bundle the CRD YAMLs here so a `gh release create` later (manual or
# CI) attaches both files alongside the docker images.
#
# Migration classification is intentionally trivial today: all changes
# in v0.x are "additive" (preserve-unknown-fields on every CRD).
# When we tighten schemas the manifest can declare specific
# migrations and pre-rewrite scripts.

DIST_DIR="${REPO_ROOT}/dist"
mkdir -p "$DIST_DIR"

# OPERATOR_IMAGE is defined at the top with the other defaults so both
# the GitHub-release writer below + the rollout step in §5b share the
# same value.

log "writing dist/release.json + dist/crds.yaml for GitHub release"

# Bundle every CRD into a single applyable file. The updater Job's
# entrypoint runs `kubectl apply -f /tmp/crds.yaml` and trusts that
# all of these are safe to re-apply (additive only, today). If you
# ship a destructive schema change (rename, removal, type narrow),
# this is the wrong tool — apply the manual migration over ssh
# before cutting the release.
{
  for f in operator/config/crd/bases/*.yaml; do
    if [[ -f "$f" ]]; then
      printf -- '---\n'
      cat "$f"
    fi
  done
} > "$DIST_DIR/crds.yaml"

# upgrade-manifests.yaml: the non-workload platform resources
# (RBAC, ServiceAccounts, PriorityClasses, NetworkPolicies, PDBs)
# extracted from deploy/*.yaml. The updater Job applies this bundle
# before rolling images so self-updating installs pick up RBAC and
# policy changes — previously they drifted forever (new server code
# needing new RBAC verbs broke only on self-updated clusters).
# Workload kinds (Deployments, Services, ConfigMaps) are deliberately
# excluded: operators customize env vars / resources on those, and
# the updater's kubectl-set-image path owns their rollout.
log "writing dist/upgrade-manifests.yaml (RBAC/policy bundle for self-upgrades)"
python3 - "$DIST_DIR/upgrade-manifests.yaml" <<'PYMANIFESTS'
import glob, sys, yaml

SAFE_KINDS = {
    "ServiceAccount", "Role", "RoleBinding", "ClusterRole",
    "ClusterRoleBinding", "PriorityClass", "NetworkPolicy",
    "PodDisruptionBudget",
}
# Every doc must live in a namespace guaranteed to exist on a kuso
# install (or be cluster-scoped) — an apply into a missing namespace
# would fail the whole updater Job.
KNOWN_NS = {"kuso", "kuso-operator-system"}

# RBAC the updater can NEVER apply, so shipping it only produces noisy
# Forbidden errors that mask real ones. Kubernetes' privilege-escalation
# prevention lets a subject create RBAC only for permissions it already
# holds, and the operator's ClusterRole deliberately grants writes
# kuso-server withholds from itself — cluster-wide secrets
# create/update/delete above all, which the ClusterRole comment in
# deploy/server-go.yaml explicitly reserves so an RCE on kuso-server
# cannot mutate Secrets outside managed namespaces.
#
# Granting kuso-server those verbs just to make the apply succeed would
# dissolve that boundary for the sake of tidier logs. The operator's
# RBAC is installed once at bootstrap (hack/install.sh) and changes to
# it need a deliberate `kubectl apply` by a cluster admin.
#
# kuso-activator's ClusterRole grants cluster-wide deployments patch
# (narrowed by the ValidatingAdmissionPolicy in
# deploy/kuso-admission-policy.yaml), which kuso-server only holds per
# managed namespace — same escalation refusal. The helper roles below
# grant pods/eviction (pkg-probe), pods/log watch + events.k8s.io
# (incident-agent), deployments/scale (registry-gc) and the managed-ns
# secret/exec/SA writes kuso-server deliberately lacks cluster-wide, so
# any change to them can only come back Forbidden.
#
# kuso-server's own ClusterRole is excluded too: additions to it are
# refused as escalation, and the only edits that WOULD apply are
# narrowings — applied mid-upgrade, before a matching managed-ns grant
# that can't apply, they would strip the updater's own permissions.
# hack/release-impact.py lists every changed excluded role in the
# release notes as a manual cluster-admin apply.
ESCALATION_EXCLUDED = {
    ("ClusterRole", "kuso-operator"),
    ("ClusterRoleBinding", "kuso-operator"),
    ("ClusterRole", "kuso-activator"),
    ("ClusterRoleBinding", "kuso-activator"),
    ("ClusterRole", "kuso-server"),
    ("ClusterRole", "kuso-server-managed-ns"),
    ("ClusterRole", "kuso-pkg-probe"),
    ("ClusterRoleBinding", "kuso-pkg-probe"),
    ("ClusterRole", "kuso-incident-agent"),
    ("ClusterRoleBinding", "kuso-incident-agent"),
    ("Role", "kuso-registry-gc"),
    ("RoleBinding", "kuso-registry-gc"),
}

out, skipped, excluded = [], [], []
for f in sorted(glob.glob("deploy/*.yaml")):
    for doc in yaml.safe_load_all(open(f)):
        if not doc or doc.get("kind") not in SAFE_KINDS:
            continue
        name = doc.get("metadata", {}).get("name")
        if (doc["kind"], name) in ESCALATION_EXCLUDED:
            excluded.append(f"{doc['kind']}/{name}")
            continue
        ns = doc.get("metadata", {}).get("namespace")
        if ns is not None and ns not in KNOWN_NS:
            skipped.append(f"{f}:{doc['kind']}/{doc['metadata'].get('name')}")
            continue
        out.append(doc)

if excluded:
    print(f"upgrade-manifests: excluded {len(excluded)} docs the updater cannot apply "
          f"without a privilege escalation: {excluded}", file=sys.stderr)

if skipped:
    print(f"upgrade-manifests: skipped {len(skipped)} docs in unknown namespaces: {skipped}",
          file=sys.stderr)
if not out:
    print("upgrade-manifests: no safe-kind docs found under deploy/ — refusing to write an empty bundle",
          file=sys.stderr)
    sys.exit(1)
with open(sys.argv[1], "w") as fh:
    yaml.safe_dump_all(out, fh, sort_keys=False)
print(f"upgrade-manifests: bundled {len(out)} docs")
PYMANIFESTS

# Changed objects nothing can check on the live cluster go into the bundle
# as comment lines, so the (signed) bundle itself tells the updater what to
# put in its final status.
if [[ -n "$CRD_GUARD_PREV_TAG" ]]; then
  MANUAL_APPLY_HEADER="$(python3 hack/release-impact.py --bundle-header "$CRD_GUARD_PREV_TAG")" \
    || fail "release-impact --bundle-header failed"
  if [[ -n "$MANUAL_APPLY_HEADER" ]]; then
    { printf '%s\n' "$MANUAL_APPLY_HEADER"; cat "$DIST_DIR/upgrade-manifests.yaml"; } > "$DIST_DIR/upgrade-manifests.yaml.new"
    mv "$DIST_DIR/upgrade-manifests.yaml.new" "$DIST_DIR/upgrade-manifests.yaml"
  fi
fi

# sha256 of the two applied payloads goes INTO release.json, so the
# Ed25519 signature below covers them too. The updater Job verifies
# the downloaded bytes against these before any kubectl apply — without
# them a re-uploaded (--clobber) crds.yaml would be applied verbatim
# while the signature check still passed.
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}
CRDS_SHA256="$(sha256_of "$DIST_DIR/crds.yaml")"
MANIFESTS_SHA256="$(sha256_of "$DIST_DIR/upgrade-manifests.yaml")"
[[ "$CRDS_SHA256" =~ ^[0-9a-f]{64}$ ]] || fail "could not hash dist/crds.yaml (got '${CRDS_SHA256}')"
[[ "$MANIFESTS_SHA256" =~ ^[0-9a-f]{64}$ ]] || fail "could not hash dist/upgrade-manifests.yaml (got '${MANIFESTS_SHA256}')"

# install-manifests.tar.gz: every manifest hack/install.sh applies (deploy/
# and the CRD bases) as of this release. install.sh fetches it as a
# release asset, checks it against this signed sha256 and applies from it,
# instead of trusting raw files under a git tag anyone with push can move.
INSTALL_TAR_FLAGS=()
[[ "$(uname -s)" == "Darwin" ]] && INSTALL_TAR_FLAGS+=(--no-mac-metadata)
# Third-party images in the bundle are rewritten to tag@digest in a staged
# copy, so the signature covers the bytes a fresh install runs. kuso's own
# images stay tags here: install.sh rewrites them from the signed
# release.json's tag@digest. The repo's deploy/ is left untouched.
INSTALL_STAGE="$(mktemp -d)"
mkdir -p "$INSTALL_STAGE/operator/config/crd"
cp -R deploy "$INSTALL_STAGE/deploy"
cp -R operator/config/crd/bases "$INSTALL_STAGE/operator/config/crd/bases"
if [[ "$DRY_RUN" == "1" ]]; then
  dry "pin third-party images in the install bundle to their registry digests"
else
  while IFS= read -r img; do
    [[ -n "$img" ]] || continue
    dg="$(docker buildx imagetools inspect "$img" --format '{{json .Manifest}}' 2>/dev/null \
      | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true)"
    [[ "$dg" =~ ^sha256:[0-9a-f]{64}$ ]] \
      || fail "could not resolve the registry digest of ${img} for the install bundle (got '${dg}')"
    grep -rlF "image: ${img}" "$INSTALL_STAGE/deploy" | while IFS= read -r f; do
      IMG="$img" PIN="${img}@${dg}" python3 -c '
import os, re, sys
p = sys.argv[1]
s = open(p).read()
s = re.sub(r"(image:\s*)" + re.escape(os.environ["IMG"]) + r"(?=\s|$)", lambda m: m.group(1) + os.environ["PIN"], s)
open(p, "w").write(s)' "$f"
    done
    log "install bundle: ${img} -> @${dg}"
  done < <(grep -rhoE '^[[:space:]]*(- )?image:[[:space:]]*[^[:space:]#"]+' "$INSTALL_STAGE/deploy" \
    | sed -E 's/^[[:space:]]*(- )?image:[[:space:]]*//' \
    | grep -v '^ghcr\.io/sislelabs/' | grep -v '@sha256:' | sort -u)
fi
COPYFILE_DISABLE=1 tar -czf "$DIST_DIR/install-manifests.tar.gz" "${INSTALL_TAR_FLAGS[@]}" \
  -C "$INSTALL_STAGE" deploy operator/config/crd/bases
rm -rf "$INSTALL_STAGE"
INSTALL_MANIFESTS_SHA256="$(sha256_of "$DIST_DIR/install-manifests.tar.gz")"
[[ "$INSTALL_MANIFESTS_SHA256" =~ ^[0-9a-f]{64}$ ]] || fail "could not hash dist/install-manifests.tar.gz (got '${INSTALL_MANIFESTS_SHA256}')"

# Image references in release.json carry the registry digest, so the
# Ed25519 signature covers the image bytes too. Tags are mutable: a
# re-push of :${VERSION} (a re-run ship, a leaked ghcr token) would
# otherwise give clusters different binaries under one signed version.
# Resolved from the registry AFTER every push, which also covers the
# reused-operator and KUSO_RELEASE_SKIP_BUILD paths.
image_digest() {
  docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' 2>/dev/null \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])' 2>/dev/null || true
}
pin_image() {
  local ref="$1" digest
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "$ref"
    return
  fi
  digest="$(image_digest "$ref")"
  [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || fail "could not resolve the registry digest of ${ref} (got '${digest}') — refusing to publish a tag-only release.json"
  echo "${ref}@${digest}"
}
if [[ "$DRY_RUN" != "1" ]]; then
  for ref in "${KUSO_RELEASE_IMAGE}:${VERSION}" "${OPERATOR_IMAGE}:${OPERATOR_VERSION}" "${UPDATER_IMAGE:-ghcr.io/sislelabs/kuso-updater}:${VERSION}"; do
    image_has_platforms "$ref" "${RELEASE_PLATFORMS[@]}" \
      || fail "${ref} doesn't carry ${RELEASE_PLATFORM_LIST}: nodes of the missing CPU type couldn't start it. Rebuild it without KUSO_RELEASE_SKIP_BUILD."
  done
fi
SERVER_IMAGE_REF="$(pin_image "${KUSO_RELEASE_IMAGE}:${VERSION}")"
OPERATOR_IMAGE_REF="$(pin_image "${OPERATOR_IMAGE}:${OPERATOR_VERSION}")"
UPDATER_IMAGE_REF="$(pin_image "${UPDATER_IMAGE:-ghcr.io/sislelabs/kuso-updater}:${VERSION}")"
log "release.json images: ${SERVER_IMAGE_REF}, ${OPERATOR_IMAGE_REF}, ${UPDATER_IMAGE_REF}"

# release.json: stable wire shape consumed by internal/updater.Manifest.
# Keep "additive" as the default migration kind; the moment we ship
# something destructive, this script grows a CRD-diff step.
PUBLISHED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

# A release that skipped the CRD guard must not auto-apply anywhere: the
# manual migration it relies on was applied to the maintainer's cluster
# only. Force breaking (blocks the "Update" button), record a destructive
# migration, and require the previous release as the starting point.
# Deliberately not overridable by BREAKING=no.
MIGRATIONS_JSON="[]"
if [[ "$ALLOW_BREAKING_CRDS" == "1" ]]; then
  BREAKING=true
  MIGRATIONS_JSON='[{ "id": "crd-guard-override-'"${VERSION}"'", "kind": "*", "kind_of_change": "destructive" }]'
  if [[ -n "$CRD_GUARD_PREV_TAG" ]]; then
    MIN_SERVER="$CRD_GUARD_PREV_TAG"
  fi
  warn "--allow-breaking-crds: release.json marked breaking, destructive CRD migration, minServer=${MIN_SERVER}"
fi

PLATFORMS_JSON="$(printf '"%s",' "${RELEASE_PLATFORMS[@]}")"
PLATFORMS_JSON="[${PLATFORMS_JSON%,}]"

cat > "$DIST_DIR/release.json" <<EOF
{
  "version": "${VERSION}",
  "publishedAt": "${PUBLISHED_AT}",
  "components": {
    "server":   { "image": "${SERVER_IMAGE_REF}" },
    "operator": { "image": "${OPERATOR_IMAGE_REF}" },
    "updater":  { "image": "${UPDATER_IMAGE_REF}" }
  },
  "platforms": ${PLATFORMS_JSON},
  "crds": {
    "url": "https://github.com/${KUSO_RELEASE_REPO:-sislelabs/kuso}/releases/download/${VERSION}/crds.yaml",
    "sha256": "${CRDS_SHA256}",
    "minServer": "${MIN_SERVER:-v0.4.0}",
    "migrations": ${MIGRATIONS_JSON}
  },
  "manifests": {
    "url": "https://github.com/${KUSO_RELEASE_REPO:-sislelabs/kuso}/releases/download/${VERSION}/upgrade-manifests.yaml",
    "sha256": "${MANIFESTS_SHA256}"
  },
  "installManifests": {
    "url": "https://github.com/${KUSO_RELEASE_REPO:-sislelabs/kuso}/releases/download/${VERSION}/install-manifests.tar.gz",
    "sha256": "${INSTALL_MANIFESTS_SHA256}"
  },
  "ci": {
    "commit": "${SOURCE_COMMIT}",
    "state": "${CI_STATE}",
    "run": "${CI_URL}",
    "forced": "${GATE_FORCED}"
  },
  "breaking": ${BREAKING}
}
EOF
log "wrote ${DIST_DIR}/release.json (breaking=${BREAKING}, minServer=${MIN_SERVER:-v0.4.0})"

# sign_release_file writes <file>.sig (base64 Ed25519) and verifies it the
# way the updater and the installers will, before anything is published.
sign_release_file() {
  local file="$1" sig="$1.sig" raw pub
  log "signing $(basename "$file") with ${KUSO_RELEASE_PRIVATE_KEY}"
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "openssl pkeyutl -sign -inkey \"$KUSO_RELEASE_PRIVATE_KEY\" -rawin -in \"$file\" | base64 > \"$sig\""
    return 0
  fi
  release_key_sign "$KUSO_RELEASE_PRIVATE_KEY" "$file" > "$sig"
  if [[ "$(uname)" == "Darwin" ]]; then
    printf '\n' >> "$sig"
  fi
  log "wrote ${sig} ($(wc -c < "$sig") bytes)"
  raw="$(mktemp)"
  pub="$(mktemp)"
  tr -d '[:space:]' < "$sig" | openssl base64 -d -A > "$raw"
  release_key_openssl pkey -in "$KUSO_RELEASE_PRIVATE_KEY" -pubout -out "$pub" 2>/dev/null
  if ! openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in "$file" -sigfile "$raw" >/dev/null 2>&1; then
    rm -f "$raw" "$pub"
    fail "$(basename "$sig") does not verify against ${KUSO_RELEASE_PRIVATE_KEY}'s public key"
  fi
  rm -f "$raw" "$pub"
  log "$(basename "$sig") verified"
}

# ---- 4b2. release.json signature -----------------------------------
#
# Ed25519 signature over the raw release.json bytes. The kuso updater
# REQUIRES this by default (server-go/internal/updater/updater.go::
# requireSignatures defaults to true since v0.9.77). Without a valid
# signature, installs refuse to auto-update — which is the whole point
# of the supply-chain defence.
#
# First-run UX: if KUSO_RELEASE_PRIVATE_KEY isn't set AND a keypair
# doesn't yet exist at the conventional path, we generate one,
# print the public key, and prompt the user to bake it into their
# install (env var KUSO_RELEASE_PUBLIC_KEY on kuso-server).
#
# To explicitly ship unsigned (almost never the right answer, but
# useful for first install before a keypair is wired): pass
# KUSO_RELEASE_UNSIGNED=1.

# The public keys every shipped server accepts. When there are any, the
# private key must match one: a freshly generated (or wrong) key signs a
# release that every instance rejects while the ship "succeeds".
EMBEDDED_RELEASE_PUB="$(release_keys_trusted server-go/internal/updater/releasekey.pub 2>/dev/null || true)"
# install.sh verifies release.json with its own inline copy of the key.
if [[ -n "$EMBEDDED_RELEASE_PUB" ]] && ! grep -qF "KUSO_RELEASE_PUBKEY=\"${EMBEDDED_RELEASE_PUB}\"" hack/install.sh; then
  fail "hack/install.sh KUSO_RELEASE_PUBKEY does not match server-go/internal/updater/releasekey.pub; fresh installs would reject this release"
fi
# So do install-cli.sh and the CLI ('kuso mcp').
if [[ -n "$EMBEDDED_RELEASE_PUB" ]]; then
  grep -qF "RELEASE_PUBKEY=\"${EMBEDDED_RELEASE_PUB}\"" hack/install-cli.sh \
    || fail "hack/install-cli.sh RELEASE_PUBKEY does not match server-go/internal/updater/releasekey.pub"
  [[ "$(release_keys_trusted cli/cmd/kusoCli/releasekey.pub)" == "$EMBEDDED_RELEASE_PUB" ]] \
    || fail "cli/cmd/kusoCli/releasekey.pub does not match server-go/internal/updater/releasekey.pub"
fi

if [[ "${KUSO_RELEASE_UNSIGNED:-0}" == "1" ]]; then
  warn "KUSO_RELEASE_UNSIGNED=1 set — shipping release.json without a signature"
  warn "Installs with KUSO_REQUIRE_SIGNATURES=true (the default) will REFUSE to auto-update from this release"
else
  if [[ ! -f "$KUSO_RELEASE_PRIVATE_KEY" && -n "$EMBEDDED_RELEASE_PUB" ]]; then
    fail "release signing key not found at ${KUSO_RELEASE_PRIVATE_KEY}, but server-go/internal/updater/releasekey.pub is set.
       A new key would sign a release every install rejects. Point KUSO_RELEASE_PRIVATE_KEY at the real key."
  fi
  if [[ ! -f "$KUSO_RELEASE_PRIVATE_KEY" ]]; then
    log "no release keypair at ${KUSO_RELEASE_PRIVATE_KEY} — generating one"
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "openssl genpkey -algorithm ed25519 -out ${KUSO_RELEASE_PRIVATE_KEY}"
    else
      mkdir -p "$KUSO_KEYS_DIR"
      chmod 0700 "$KUSO_KEYS_DIR"
      openssl genpkey -algorithm ed25519 -out "$KUSO_RELEASE_PRIVATE_KEY"
      chmod 0600 "$KUSO_RELEASE_PRIVATE_KEY"
    fi
    PUB_B64=""
    if [[ "$DRY_RUN" != "1" ]]; then
      PUB_B64=$(release_key_pub "$KUSO_RELEASE_PRIVATE_KEY" || true)
    fi
    cat <<NEXT

==> generated a fresh Ed25519 release keypair.

Private key: ${KUSO_RELEASE_PRIVATE_KEY}   (keep this secret + backed up)
Public key (base64): ${PUB_B64}

To enable signature verification on your kuso install, set this on
the kuso-server Deployment:

    kubectl -n kuso set env deployment/kuso-server \\
      KUSO_RELEASE_PUBLIC_KEY=${PUB_B64}
    kubectl -n kuso rollout restart deployment/kuso-server

Or, to opt out of verification (NOT RECOMMENDED), set
KUSO_REQUIRE_SIGNATURES=false on the install. Without either,
the install will fail to auto-update until you wire the key.

NEXT
  fi

  if [[ -n "$EMBEDDED_RELEASE_PUB" && -f "$KUSO_RELEASE_PRIVATE_KEY" ]]; then
    KEY_PUB_B64=$(release_key_pub "$KUSO_RELEASE_PRIVATE_KEY" || true)
    if ! release_key_is_trusted "$KEY_PUB_B64" "$EMBEDDED_RELEASE_PUB"; then
      fail "release signing key ${KUSO_RELEASE_PRIVATE_KEY} (public ${KEY_PUB_B64:-<unreadable>}) does not match server-go/internal/updater/releasekey.pub (${EMBEDDED_RELEASE_PUB})"
    fi
  fi

  sign_release_file "$DIST_DIR/release.json"
fi

# ---- 4c. CLI binaries ----------------------------------------------
#
# install-cli.sh tries to download these from the GitHub release. Build
# them now (cross-compile, no docker) so they're ready for the
# `gh release create` upload below. Skipped silently when go isn't on
# PATH — the install-cli.sh fallback will go-install from source.

KUSO_RELEASE_CLI="${KUSO_RELEASE_CLI:-1}"
if [[ "${KUSO_RELEASE_CLI}" == "1" ]] && command -v go >/dev/null 2>&1; then
  log "cross-building kuso and kuso-mcp (darwin/linux/windows × amd64/arm64) in parallel"
  CLI_LDFLAGS="-s -w -X kuso/cmd/kusoCli/version.ldflagsVersion=${VERSION}"
  MCP_LDFLAGS="-s -w -X main.serverVersion=${VERSION}"
  if [[ "$DRY_RUN" == "1" ]]; then
    for target in darwin-arm64 darwin-amd64 linux-amd64 linux-arm64 windows-amd64 windows-arm64; do
      dry "(cd cli && GOOS=${target%-*} GOARCH=${target#*-} go build -ldflags='$CLI_LDFLAGS' -o ${DIST_DIR}/kuso-${target}$([[ $target == windows-* ]] && echo .exe) ./cmd)"
      dry "(cd mcp && GOOS=${target%-*} GOARCH=${target#*-} CGO_ENABLED=0 go build -ldflags='$MCP_LDFLAGS' -o ${DIST_DIR}/kuso-mcp-${target}$([[ $target == windows-* ]] && echo .exe) .)"
    done
  else
    # Fan out the four targets concurrently. They have no shared
    # state and Go's build cache is per-target (different GOOS+
    # GOARCH key into different cache subtrees), so on a multi-core
    # box wall-clock drops from ~4× to ~1.1×. PIDs collected so we
    # can fail loudly if any single target errored.
    declare -a build_pids=()
    for target in darwin-arm64 darwin-amd64 linux-amd64 linux-arm64 windows-amd64 windows-arm64; do
      GOOS="${target%-*}"
      GOARCH="${target#*-}"
      ext=""
      [[ "$GOOS" == "windows" ]] && ext=".exe"
      (
        cd cli && GOOS="$GOOS" GOARCH="$GOARCH" \
          go build -ldflags="$CLI_LDFLAGS" -o "${DIST_DIR}/kuso-${target}${ext}" ./cmd
      ) &
      build_pids+=("$!:kuso-$target")
      (
        cd mcp && GOOS="$GOOS" GOARCH="$GOARCH" CGO_ENABLED=0 \
          go build -ldflags="$MCP_LDFLAGS" -o "${DIST_DIR}/kuso-mcp-${target}${ext}" .
      ) &
      build_pids+=("$!:kuso-mcp-$target")
    done
    fail_targets=()
    for entry in "${build_pids[@]}"; do
      pid="${entry%%:*}"
      tgt="${entry##*:}"
      if ! wait "$pid"; then
        fail_targets+=("$tgt")
      fi
    done
    if [[ ${#fail_targets[@]} -gt 0 ]]; then
      fail "CLI build failed for: ${fail_targets[*]}"
    fi
    ls -lh "$DIST_DIR"/kuso-* | awk '{print "    " $5 "  " $9}'
    # install-cli.sh and 'kuso mcp' verify what they download against this.
    (
      cd "$DIST_DIR"
      for f in kuso-*; do
        printf '%s  %s\n' "$(sha256_of "$f")" "$f"
      done
    ) > "$DIST_DIR/SHA256SUMS"
    log "wrote ${DIST_DIR}/SHA256SUMS"
  fi
  [[ "$DRY_RUN" == "1" ]] || rm -f "$DIST_DIR/SHA256SUMS.sig"
  if [[ "${KUSO_RELEASE_UNSIGNED:-0}" != "1" ]]; then
    sign_release_file "$DIST_DIR/SHA256SUMS"
  fi
else
  warn "go not on PATH (or KUSO_RELEASE_CLI=0) — skipping CLI binaries; install-cli.sh will fall back to source"
fi

# publish_gh_release flips the draft release to published (+ latest).
# Called as the FINAL step of the ship: after every asset is uploaded
# AND verified, and (on the commit+push path) after the git tag is
# confirmed on origin. Hard-fails when it can't publish — a draft
# release is invisible to the updater endpoint, so silently leaving it
# draft means the ship didn't actually ship.
publish_gh_release() {
  local ok=0
  for try in 1 2 3; do
    # A pre-release must not become the "latest" every install polls.
    local channel=(--latest)
    [[ "$RELEASE_LATEST" == "true" ]] || channel=(--latest=false)
    [[ "$VERSION" == *-* ]] && channel=(--prerelease --latest=false)
    if gh release edit "${VERSION}" --draft=false "${channel[@]}" >/dev/null 2>&1; then
      ok=1; break
    fi
    warn "gh release edit ${VERSION} --draft=false attempt ${try}/3 failed; retrying"
    sleep $((try * 3))
  done
  if [[ "$ok" != "1" ]]; then
    fail "couldn't publish GH release ${VERSION} — it is still a DRAFT (updaters can't see it).
       Publish manually once GH recovers: gh release edit ${VERSION} --draft=false ${channel[*]}"
  fi
  log "GH release ${VERSION} published (${channel[*]})"
}

# Optionally cut the GH release. Off by default so iteration doesn't
# spam tags; turn on with KUSO_RELEASE_GH=1 once a tag is real.
if [[ "${KUSO_RELEASE_GH:-0}" == "1" ]]; then
  if ! command -v gh >/dev/null 2>&1; then
    warn "gh not installed — skipping GitHub release; upload dist/* manually"
  else
    log "creating GitHub release ${VERSION}"
    NOTES_FILE="$(mktemp)"
    # Prefer git-cliff's per-version slice if available (matches what
    # CHANGELOG.md will show); fall back to a flat `git log` between
    # tags. Either way the body is markdown gh accepts.
    if command -v git-cliff >/dev/null 2>&1 && [[ -f cliff.toml ]]; then
      # --unreleased prints commits since the most recent tag,
      # annotated as if they're $VERSION via --tag. Works regardless
      # of whether $VERSION's tag has been created yet (it usually
      # hasn't at this point in the script — gh release create makes
      # it).
      if ! git-cliff -c cliff.toml --unreleased --strip header --tag "$VERSION" > "$NOTES_FILE" 2>/dev/null; then
        git log --pretty=format:'- %s' "${CRD_GUARD_PREV_TAG:-HEAD}..HEAD" > "$NOTES_FILE" || true
      fi
    else
      git log --pretty=format:'- %s' "${CRD_GUARD_PREV_TAG:-HEAD}..HEAD" > "$NOTES_FILE" || true
    fi
    # GitHub rejects a release body over 125000 characters, and gh's
    # error is swallowed below; leave room for the upgrade notes.
    if [[ $(wc -c < "$NOTES_FILE") -gt 100000 ]]; then
      head -c 100000 "$NOTES_FILE" | sed '$d' > "${NOTES_FILE}.cut"
      printf '\n\n…list cut to fit GitHub; the full list is in CHANGELOG.md.\n' >> "${NOTES_FILE}.cut"
      mv "${NOTES_FILE}.cut" "$NOTES_FILE"
    fi
    if [[ -s "${RELEASE_IMPACT_FILE:-}" ]]; then
      printf '\n\n## Upgrade notes\n\n' >> "$NOTES_FILE"
      cat "$RELEASE_IMPACT_FILE" >> "$NOTES_FILE"
    fi
    if [[ -n "$MIN_SERVER" && "$MIN_SERVER" != "v0.4.0" && "$ALLOW_BREAKING_CRDS" != "1" ]]; then
      printf '\n\n## Updating from before %s\n\nInstall %s first (`kuso upgrade --version %s`) and read its release notes: it has breaking changes. Older servers refuse to update straight to this release.\n' \
        "$MIN_SERVER" "$MIN_SERVER" "$MIN_SERVER" >> "$NOTES_FILE"
    fi
    {
      printf '\n\n## CI\n\n%s for %s' "$CI_STATE" "$SOURCE_COMMIT"
      [[ -z "$CI_URL" ]] || printf ': %s' "$CI_URL"
      printf '\n'
      [[ -z "$GATE_FORCED" ]] || printf '\nShipped past refused checks: %s.\n' "$GATE_FORCED"
      [[ ",$GATE_FORCED," != *,dirty,* ]] || printf '\nBuilt from a working tree with uncommitted changes (KUSO_RELEASE_ALLOW_DIRTY=1).\n'
    } >> "$NOTES_FILE"
    # Collect CLI assets if they exist; the * glob would fail-fast under
    # `set -e` if dist/kuso-* is empty, so check first.
    CLI_ASSETS=()
    for f in "$DIST_DIR"/kuso-{darwin-arm64,darwin-amd64,linux-amd64,linux-arm64,windows-amd64.exe,windows-arm64.exe} \
             "$DIST_DIR"/kuso-mcp-{darwin-arm64,darwin-amd64,linux-amd64,linux-arm64,windows-amd64.exe,windows-arm64.exe}; do
      [[ -f "$f" ]] && CLI_ASSETS+=("$f")
    done
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "gh release create $VERSION --draft --title $VERSION --notes-file <…>; gh release upload $DIST_DIR/release.json $DIST_DIR/crds.yaml ${CLI_ASSETS[*]}; verify assets; publish (gh release edit --draft=false) after the tag push"
    else
      # Three-phase, DRAFT-first: create the release as an explicit
      # draft, upload each asset with retries, verify every asset
      # landed, and only publish (gh release edit --draft=false) as
      # the very last step of the ship — after the git tag is pushed
      # + verified in step 6. Why:
      #   - the bundled-create form (everything in one call) was
      #     rolling back the entire release on a single asset's
      #     transient 404/422 from the GH upload API; incremental
      #     uploads retry independently.
      #   - a NON-draft release is visible to every auto-updating
      #     cluster the moment it exists, i.e. before release.json/
      #     crds.yaml finish uploading and long before the tag is
      #     pushed. (GitHub does NOT default to draft for a missing
      #     tag — an earlier version of this script assumed it did.)
      #     --draft keeps the release invisible until it's whole.
      if ! gh release view "$VERSION" >/dev/null 2>&1; then
        # GitHub's release-create endpoint occasionally 502s; retry
        # a few times with backoff before giving up.
        ok=0
        for try in 1 2 3; do
          if gh release create "$VERSION" \
              --draft \
              --title "$VERSION" \
              --notes-file "$NOTES_FILE" >/dev/null 2>&1; then
            ok=1; break
          fi
          warn "gh release create attempt ${try}/3 failed; retrying"
          sleep $((try * 3))
        done
        if [[ "$ok" != "1" ]]; then
          fail "couldn't create GH release after 3 tries"
        fi
      fi
      ALL_ASSETS=( "$DIST_DIR/release.json" "$DIST_DIR/crds.yaml" "$DIST_DIR/upgrade-manifests.yaml" "$DIST_DIR/install-manifests.tar.gz" "$NOTICES" "${CLI_ASSETS[@]}" )
      # Upload the signature too when present.
      if [[ -f "$DIST_DIR/release.json.sig" ]]; then
        ALL_ASSETS+=( "$DIST_DIR/release.json.sig" )
      fi
      if [[ ${#CLI_ASSETS[@]} -gt 0 && -f "$DIST_DIR/SHA256SUMS" ]]; then
        ALL_ASSETS+=( "$DIST_DIR/SHA256SUMS" )
        [[ -f "$DIST_DIR/SHA256SUMS.sig" ]] && ALL_ASSETS+=( "$DIST_DIR/SHA256SUMS.sig" )
      fi
      for asset in "${ALL_ASSETS[@]}"; do
        ok=0
        for try in 1 2 3; do
          if gh release upload "$VERSION" "$asset" --clobber >/dev/null 2>&1; then
            ok=1; break
          fi
          warn "upload of $(basename "$asset") attempt ${try}/3 failed; retrying"
          sleep $((try * 2))
        done
        if [[ "$ok" != "1" ]]; then
          fail "couldn't upload $(basename "$asset") after 3 tries"
        fi
      done

      # Verify every asset is actually attached before anything can
      # publish this release — an "upload succeeded" exit code has
      # lied to us before, and a published release missing
      # release.json bricks the updater poll.
      have_assets="$(gh release view "$VERSION" --json assets --jq '.assets[].name' 2>/dev/null || true)"
      missing_assets=()
      for asset in "${ALL_ASSETS[@]}"; do
        base="$(basename "$asset")"
        if ! grep -qxF "$base" <<<"$have_assets"; then
          missing_assets+=("$base")
        fi
      done
      if [[ ${#missing_assets[@]} -gt 0 ]]; then
        fail "assets missing from GH release ${VERSION} after upload: ${missing_assets[*]} — release left as DRAFT; re-run to retry"
      fi

      if [[ "${KUSO_RELEASE_COMMIT:-0}" == "1" && "${KUSO_RELEASE_PUSH:-1}" == "1" ]]; then
        # Normal ship path: the tag is pushed + verified in step 6
        # below, and the draft is published right after it.
        log "GH release ${VERSION} staged as DRAFT (release.json + crds.yaml + ${#CLI_ASSETS[@]} CLI assets verified) — publishing after the tag push"
      else
        # No tag push will happen this run (COMMIT/PUSH disabled).
        # Publish now that all assets are verified; GitHub will mint
        # tag ${VERSION} from the default branch's current HEAD, which
        # may not contain the version bumps — same caveat as the old
        # flow, but at least the release is complete when it appears.
        warn "KUSO_RELEASE_COMMIT/KUSO_RELEASE_PUSH disabled — publishing now; GitHub will create tag ${VERSION} from the default branch HEAD"
        publish_gh_release
      fi
    fi
    rm -f "$NOTES_FILE"
  fi
fi

# ---- 5. optional rollout -------------------------------------------

# ---- 5-pre. CRDs FIRST (when operator/ changed) --------------------
#
# The new kuso-server refuses readiness until the CRD schemas it
# expects are applied (the stale-CRD gate). If we rolled the server
# first and applied CRDs afterwards, the server rollout would time out
# and abort the script BEFORE the CRD-apply step ever ran — a
# chicken-and-egg deadlock we actually hit in production. So scp +
# apply the CRDs BEFORE the server roll below. CRD apply is idempotent
# (`kubectl apply` of an unchanged CRD is a no-op), and only the CRD
# schemas — not the operator image — gate server readiness, so the
# operator IMAGE roll stays in section 5b where it belongs.
#
# Gated on operator_should_build: when nothing under operator/ changed,
# the CRDs didn't change either, so the server's schema expectation is
# already satisfied and there's nothing to apply.
if [[ "${KUSO_RELEASE_ROLL:-0}" == "1" ]] && operator_should_build; then
  log "operator/ changed — applying CRDs BEFORE server roll on ${KUSO_RELEASE_HOST}"
  log "scp + apply CRDs"
  CRD_FILES=( operator/config/crd/bases/*.yaml )
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "scp ${CRD_FILES[*]} ${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST}:/tmp/"
  else
    scp -i "$KUSO_RELEASE_KEY" \
      -o StrictHostKeyChecking=accept-new \
      "${CRD_FILES[@]}" \
      "${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST}:/tmp/" >/dev/null
  fi

  # Build the kubectl apply args list dynamically — one -f per CRD.
  REMOTE_FLAGS=""
  for f in "${CRD_FILES[@]}"; do
    REMOTE_FLAGS="${REMOTE_FLAGS} -f /tmp/$(basename "$f")"
  done

  if [[ "$DRY_RUN" == "1" ]]; then
    dry "ssh ${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST} 'kubectl apply${REMOTE_FLAGS}'"
  else
    ssh -i "$KUSO_RELEASE_KEY" \
      -o StrictHostKeyChecking=accept-new \
      "${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST}" \
      "kubectl apply ${REMOTE_FLAGS}"
  fi
  log "CRDs applied"
fi

if [[ "${KUSO_RELEASE_ROLL:-0}" == "1" ]]; then
  log "rolling deploy/${KUSO_RELEASE_DEPLOY} on ${KUSO_RELEASE_HOST}"
  # accept-new auto-trusts a previously-unknown host on first contact
  # so the script doesn't wedge waiting for an interactive yes/no.
  # The known_hosts file still gets the entry — second run is fully
  # verified. Don't disable host key checking entirely; that opens us
  # up to MITM on every subsequent run.
  # kuso-activator runs the SAME kuso-server-go image in --activator mode
  # (see deploy/kuso-activator.yaml), so it must roll in lockstep. It's a
  # separate Deployment the server-roll above doesn't touch — without this
  # an activator-code change (e.g. the scale-to-zero / stopped-page path)
  # silently never ships and the cluster keeps serving old behaviour.
  # Tolerate its absence (older installs may predate the split) with
  # `|| true` on the activator lines only.
  if [[ "$DRY_RUN" == "1" ]]; then
    dry "ssh ${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST} 'kubectl set image -n ${KUSO_RELEASE_NS} deploy/${KUSO_RELEASE_DEPLOY} server=${KUSO_RELEASE_IMAGE}:${VERSION} && kubectl set image -n ${KUSO_RELEASE_NS} deploy/kuso-activator activator=${KUSO_RELEASE_IMAGE}:${VERSION} && kubectl rollout status …'"
  else
    ssh -i "$KUSO_RELEASE_KEY" \
      -o StrictHostKeyChecking=accept-new \
      "${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST}" \
      "kubectl set image -n ${KUSO_RELEASE_NS} deploy/${KUSO_RELEASE_DEPLOY} server=${KUSO_RELEASE_IMAGE}:${VERSION} && \
       kubectl rollout status -n ${KUSO_RELEASE_NS} deploy/${KUSO_RELEASE_DEPLOY} --timeout=180s && \
       (kubectl set image -n ${KUSO_RELEASE_NS} deploy/kuso-activator activator=${KUSO_RELEASE_IMAGE}:${VERSION} && \
        kubectl rollout status -n ${KUSO_RELEASE_NS} deploy/kuso-activator --timeout=180s || echo 'kuso-activator not present — skipping (older install)')"
  fi

  # Verify /healthz reports the new version. Curl through the public
  # hostname so we exercise traefik + cert + the routed path. Skipped
  # in dry-run since no rollout actually fired.
  if [[ "$DRY_RUN" != "1" ]] && command -v curl >/dev/null 2>&1; then
    HEALTH="$(curl -s "https://${KUSO_RELEASE_HOST}/healthz" || true)"
    if [[ "$HEALTH" == *"\"version\":\"${VERSION}\""* ]]; then
      log "verified: /healthz reports ${VERSION}"
    else
      warn "/healthz returned: $HEALTH"
    fi
  fi
fi

# ---- 5b. operator image roll (auto when operator/ changed) -------
#
# Detects whether operator/ changed since the last git tag. When it
# did, rolls the operator deployment to the freshly-built image.
# Skipped when nothing under operator/ has changed.
#
# NOTE: the CRDs are scp'd + applied in section 5-pre ABOVE (before the
# server roll), NOT here — the new server's stale-CRD readiness gate
# needs the schemas in place before its rollout, so applying them after
# the server roll would deadlock. The operator IMAGE (which does NOT
# gate server readiness) rolls here.
#
# Override: KUSO_RELEASE_OPERATOR=1 forces the operator step even
# when git diff is empty (useful for explicit re-rolls, e.g. when
# you pulled the chart from another branch). KUSO_RELEASE_OPERATOR=0
# skips it explicitly.

if [[ "${KUSO_RELEASE_ROLL:-0}" == "1" ]] && operator_should_build; then
  log "operator/ changed — rolling operator on ${KUSO_RELEASE_HOST} (image already built above; CRDs already applied)"

  if [[ "$DRY_RUN" == "1" ]]; then
    dry "ssh ${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST} 'kubectl set image -n ${KUSO_OPERATOR_NS} deploy/${KUSO_OPERATOR_DEPLOY} ${KUSO_OPERATOR_CONTAINER}=${OPERATOR_IMAGE}:${OPERATOR_VERSION} && kubectl rollout status …'"
  else
    ssh -i "$KUSO_RELEASE_KEY" \
      -o StrictHostKeyChecking=accept-new \
      "${KUSO_RELEASE_USER}@${KUSO_RELEASE_HOST}" \
      "kubectl set image -n ${KUSO_OPERATOR_NS} deploy/${KUSO_OPERATOR_DEPLOY} ${KUSO_OPERATOR_CONTAINER}=${OPERATOR_IMAGE}:${OPERATOR_VERSION} && \
       kubectl rollout status -n ${KUSO_OPERATOR_NS} deploy/${KUSO_OPERATOR_DEPLOY} --timeout=180s"
  fi
  log "operator rolled to ${OPERATOR_VERSION}"
fi

# ---- 6. commit + tag + push ----------------------------------------
#
# install.sh on `main` pulls CRDs from KUSO_REF (default "main"), so the
# manifests must actually exist on `main` after a release. We also push
# a git tag so anyone wanting to pin can `KUSO_REF=v0.7.10` and have it
# resolve. Skipping these is what bricked the v0.7.x installs (CRDs
# 404'd because tags were never pushed).

if [[ "${KUSO_RELEASE_COMMIT:-0}" == "1" ]]; then
  if git diff --quiet -- "${COMMIT_FILES[@]}"; then
    warn "no version-file changes to commit"
  else
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "git add ${COMMIT_FILES[*]} && git commit -m 'release: ${VERSION}'"
    else
      git add "${COMMIT_FILES[@]}"
      git commit -m "release: ${VERSION}" >/dev/null
    fi
    log "committed: release: ${VERSION}"
  fi

  if git rev-parse "${VERSION}" >/dev/null 2>&1 && [[ "$(git rev-list -n1 "${VERSION}")" == "$(git rev-parse HEAD)" ]]; then
    warn "tag ${VERSION} already exists — skipping tag"
  elif git rev-parse "${VERSION}" >/dev/null 2>&1; then
    # Left by an earlier attempt whose push was refused (main moved on and
    # this branch was rebased): the artifacts are built from HEAD, so the
    # tag follows it. The push below repoints a stale tag on origin too.
    warn "tag ${VERSION} is on $(git rev-list -n1 "${VERSION}" | cut -c1-12), not HEAD — moving it to HEAD"
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "git tag -f -a ${VERSION} -m 'release ${VERSION}'"
    else
      git tag -f -a "${VERSION}" -m "release ${VERSION}" >/dev/null
    fi
  else
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "git tag -a ${VERSION} -m 'release ${VERSION}'"
    else
      git tag -a "${VERSION}" -m "release ${VERSION}"
    fi
    log "tagged: ${VERSION}"
  fi

  if [[ "${KUSO_RELEASE_PUSH:-1}" == "1" ]]; then
    if [[ "$DRY_RUN" == "1" ]]; then
      dry "git push origin HEAD && git push origin ${VERSION}"
    else
      git push origin HEAD

      # Tag-push needs an explicit collision check. Plain `git push
      # origin vX.Y.Z` rejects-and-warns when the remote tag exists
      # pointing at a different SHA — we used to swallow that with
      # `|| warn`, which left the remote tag pointing at whatever
      # came before (typically an aborted earlier run) while the
      # GitHub release + ghcr image were built from the new commit.
      # The artifacts and the tag would disagree, which is exactly
      # the trap that caught us shipping v0.11.0.
      local_sha="$(git rev-list -n1 "${VERSION}")"
      remote_sha="$(git ls-remote origin "refs/tags/${VERSION}" | awk '{print $1}')"
      # ls-remote returns the tag object's own SHA for annotated
      # tags; dereference both sides to the commit they point at.
      if [[ -n "$remote_sha" ]]; then
        remote_commit="$(git rev-list -n1 "$remote_sha" 2>/dev/null || echo "$remote_sha")"
      else
        remote_commit=""
      fi

      if [[ -z "$remote_commit" ]]; then
        # No remote tag yet — normal first-push path.
        git push origin "${VERSION}"
      elif [[ "$remote_commit" == "$local_sha" ]]; then
        # Identical pointer — re-running ship is idempotent. Don't
        # log this as failure.
        log "tag ${VERSION} already on origin at the right commit — skipping push"
      else
        # Divergent: remote tag points at a different commit than the
        # one we just built artifacts from. This happens when an
        # earlier ship attempt for the same VERSION partially failed
        # and left the tag stranded on the pre-release commit. Auto-
        # recover by force-replacing the remote tag — the GH release
        # + ghcr image are already at $local_sha, so making the tag
        # agree is the only consistent move. Force-pushing a tag is
        # safe in this workflow: live kuso instances follow
        # release.json (NOT git tags), and `KUSO_REF=vX.Y.Z` pinning
        # resolves to whatever the tag currently points at anyway.
        warn "tag ${VERSION} on origin points at ${remote_commit:0:12}, but we just built ${local_sha:0:12} — force-replacing the remote tag"
        git push --delete origin "${VERSION}" >/dev/null 2>&1 || true
        git push origin "${VERSION}"
        log "tag ${VERSION} force-repointed to ${local_sha:0:12}"
      fi

      # The GH release was created in step 4d as an EXPLICIT draft
      # (gh release create --draft — GitHub does NOT default to draft
      # for a missing tag, contrary to what this script once assumed)
      # and every asset has been uploaded + verified there. Publishing
      # is deliberately the FINAL step: verify the tag actually landed
      # on origin, then flip the draft public. Auto-updaters can
      # therefore never observe a release with missing assets or a
      # dangling tag.
      if [[ "${KUSO_RELEASE_GH:-0}" == "1" ]] && command -v gh >/dev/null 2>&1; then
        if ! git ls-remote --exit-code origin "refs/tags/${VERSION}" >/dev/null 2>&1; then
          fail "tag ${VERSION} not visible on origin after push — NOT publishing the draft release.
       Re-run the ship (or push the tag and run: gh release edit ${VERSION} --draft=false --latest)"
        fi
        publish_gh_release
      fi
    fi
    log "pushed commit + tag to origin"
  else
    warn "KUSO_RELEASE_PUSH=0 — commit + tag NOT pushed; install.sh on main will be stale"
  fi
fi

log "done — ${VERSION}"
