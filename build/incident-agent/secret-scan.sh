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

# secret_spellings VALUE prints VALUE and the encodings a hijacked agent
# could write it in with the tools it has: reversed, hex, and base64 or
# base64url at each of the three byte offsets it can start at in a longer
# encoded string (only the characters that depend on VALUE alone).
secret_spellings() {
  local LC_ALL=C v="$1" k b full rev="" i
  printf '%s\n' "$v"
  for ((i = ${#v} - 1; i >= 0; i--)); do rev+="${v:i:1}"; done
  printf '%s\n' "$rev"
  b="$(printf %s "$v" | od -An -tx1 | tr -d ' \n')" || return 1
  printf '%s\n' "$b" "$(printf %s "$b" | tr a-f A-F)"
  for k in 0 1 2; do
    b="$(printf '%s%s' "$(printf "%${k}s" "")" "$v" | base64 | tr -d '\n=')" || return 1
    full=$(( (k + ${#v}) / 3 * 4 ))
    b="${b:0:full}"
    [ "$k" -gt 0 ] && b="${b:4}"
    printf '%s\n' "$b" "$(printf %s "$b" | tr '+/' '-_')"
  done
}

# no_secrets_in FILE succeeds when FILE holds none of $SECRET_VALUES, in
# any of the spellings secret_spellings prints.
no_secrets_in() {
  local values patterns v rc=0
  # Very short values would match by accident, an empty one always.
  values="$(printf '%s\n' "$SECRET_VALUES" | grep -E '.{16,}')" || return 1
  patterns="$(while IFS= read -r v; do secret_spellings "$v" || exit 1; done <<<"$values")" || return 1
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
