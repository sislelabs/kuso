# shellcheck shell=bash
#
# Sourced by entrypoint.sh: checks what the agent produced for the
# credentials that live in its pod. Every function fails closed: an error
# while reading counts as a hit.

REAL_GIT="${REAL_GIT:-/usr/bin/git}"

# credential_values prints the secret strings held in the given files, one
# per line: the token fields of a JSON file, the whole content of any other.
# A file that does not exist is skipped.
credential_values() {
  local f
  for f in "$@"; do
    [ -f "$f" ] || continue
    if [[ "$f" == *.json ]]; then
      jq -r '.. | objects | to_entries[] | select(.key | test("token|secret|key"; "i")) | .value | strings' "$f" || return 1
    else
      cat "$f" || return 1
      echo
    fi
  done
}

# no_secrets_in FILE succeeds when FILE holds none of $SECRET_VALUES.
no_secrets_in() {
  local patterns rc=0
  # Very short values would match by accident, an empty one always.
  patterns="$(printf '%s\n' "$SECRET_VALUES" | grep -E '.{16,}')" || return 1
  LC_ALL=C grep -aF -f <(printf '%s\n' "$patterns") -- "$1" >/dev/null || rc=$?
  [ "$rc" -eq 1 ]
}

# no_secrets_in_commits BASE TIP does the same for every commit, tree and
# blob that pushing TIP would add on top of BASE.
no_secrets_in_commits() {
  local dir rc=0
  dir="$(mktemp -d)" || return 1
  {
    "$REAL_GIT" rev-list --objects --no-object-names "$2" --not "$1" >"$dir/ids" \
      && "$REAL_GIT" cat-file --batch <"$dir/ids" >"$dir/objects" \
      && no_secrets_in "$dir/objects"
  } || rc=1
  rm -rf "$dir"
  return "$rc"
}
