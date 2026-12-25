#!/usr/bin/env bash
# Install the kuso Claude-Code skill into the current project.
#
# Usage (from inside your project repo):
#
#   curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash
#
# What it does:
#   1. mkdir -p .claude/skills/kuso
#   2. download SKILL.md and the references/ it points at (listed in
#      FILES; a release from before the split has only SKILL.md)
#   3. print next-steps so the user can verify
#
# Which SKILL.md: KUSO_SKILL_REF if set; otherwise the release tag of
# the installed `kuso` CLI, so the docs match the commands and flags that
# CLI actually has; otherwise (no CLI, a dev build, or no such tag) main.
# Re-running replaces them all, so after upgrading the CLI, re-curl.

set -euo pipefail

cli_release_tag() {
  command -v kuso >/dev/null 2>&1 || return 0
  local v
  v="$(kuso version 2>/dev/null | sed -n 's/^Version: //p' | head -n1 || true)"
  if [[ "$v" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "$v"
  fi
}

REF="${KUSO_SKILL_REF:-}"
if [[ -z "$REF" ]]; then
  REF="$(cli_release_tag)"
  [[ -n "$REF" ]] && echo "==> matching the installed kuso CLI (${REF})"
fi
REF="${REF:-main}"
RAW_BASE="https://raw.githubusercontent.com/sislelabs/kuso/${REF}/skills/kuso"

# We install to .claude/skills/<name>/ — the path Claude Code
# looks for project-scoped skills. If the user runs this from a
# subdirectory that isn't a repo root, we still drop the skill in
# CWD/.claude/skills/kuso (warning printed). They can move the dir
# afterwards if needed.
TARGET_DIR="$(pwd)/.claude/skills/kuso"

if [[ ! -d "$(pwd)/.git" ]]; then
  echo "warning: $(pwd) is not a git repo root — installing to ${TARGET_DIR} anyway" >&2
fi

echo "==> installing kuso skill into ${TARGET_DIR}"
mkdir -p "${TARGET_DIR}"

STAGE="$(mktemp -d)"
trap 'rm -rf "${STAGE}"' EXIT

# -f = fail on HTTP error so we don't silently write a 404 page into the
# skill. -L follows redirects in case the repo ever moves.
fetch() { curl -fsSL "${RAW_BASE}/$1" -o "${STAGE}/$1"; }

# Everything lands in STAGE first, so a download that fails half way leaves
# the installed skill as it was.
fetch_all() {
  rm -rf "${STAGE:?}"/*
  fetch SKILL.md || return 1
  if ! fetch FILES 2>/dev/null; then
    ! grep -q 'references/' "${STAGE}/SKILL.md"
    return
  fi
  while IFS= read -r f; do
    case "$f" in
      ""|SKILL.md) continue ;;
      references/*..*|references/*/*) return 1 ;;
      references/*.md) ;;
      *) return 1 ;;
    esac
    mkdir -p "${STAGE}/references"
    fetch "$f" || return 1
  done < "${STAGE}/FILES"
}

if ! fetch_all; then
  # Only the auto-detected CLI tag falls back; an explicit ref is honoured.
  if [[ -n "${KUSO_SKILL_REF:-}" || "$REF" == "main" ]]; then
    echo "error: failed to download the skill from ${RAW_BASE}" >&2
    exit 1
  fi
  echo "warning: no skill at ${REF}; falling back to main" >&2
  REF=main
  RAW_BASE="https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso"
  fetch_all || { echo "error: failed to download the skill from ${RAW_BASE}" >&2; exit 1; }
fi
# A repo can carry links that lead out of it; replace them, never follow them.
[[ -L "${TARGET_DIR}/references" ]] && rm -f "${TARGET_DIR}/references"
# Only what the last install wrote: you may keep notes of your own there.
while IFS= read -r f; do
  case "$f" in
    references/*..*|references/*/*) ;;
    references/*.md) rm -f "${TARGET_DIR}/$f" ;;
  esac
done < <(sed -n 's/^files://p' "${TARGET_DIR}/.installed" 2>/dev/null | tr ' ' '\n')
rm -f "${TARGET_DIR}/SKILL.md"
cp "${STAGE}/SKILL.md" "${TARGET_DIR}/SKILL.md"
if [[ -d "${STAGE}/references" ]]; then
  mkdir -p "${TARGET_DIR}/references"
  for f in "${STAGE}/references/"*.md; do
    rm -f "${TARGET_DIR}/references/${f##*/}"
    cp "$f" "${TARGET_DIR}/references/"
  done
fi

# Track the version we installed so future runs of this script can
# detect drift / show a "newer version available" hint.
rm -f "${TARGET_DIR}/.installed"
{
  echo "ref: ${REF}"
  echo "installedAt: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "source: ${RAW_BASE}/SKILL.md"
  echo "files:$(cd "${STAGE}" && for f in references/*.md; do [[ -f "$f" ]] && printf ' %s' "$f"; done || true)"
} > "${TARGET_DIR}/.installed"

cat <<'NEXT'
==> done.

The skill is now active for Claude Code sessions in this project.
Verify with:

  /skills

You should see "kuso" listed. If you don't, restart your Claude
Code session — skills are loaded at session start.

To update later, re-run:

  curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash

To uninstall:

  rm -rf .claude/skills/kuso
NEXT
