#!/usr/bin/env bash
# Make and manage the Ed25519 keys kuso releases are signed with.
#
#   hack/release-keygen.sh                 make the first key, or trust the one there again
#   hack/release-keygen.sh --second        make a spare key and trust it too
#   hack/release-keygen.sh --protect       write a passphrase-protected copy of the key
#   hack/release-keygen.sh --revoke <pub>  stop trusting a public key
#
# Private keys live in ~/.kuso/release-keys (KUSO_KEYS_DIR): release.pem signs
# releases, release-2.pem is the spare. They are never committed and never
# overwritten. A new key gets a passphrase, from KUSO_RELEASE_KEY_PASSPHRASE,
# the macOS keychain (item kuso-release-key) or a prompt; --no-passphrase makes
# one without.
#
# Trusted public keys are the lines of server-go/internal/updater/releasekey.pub,
# copied into the CLI and both install scripts. When to do what:
# docs/RELEASE_KEYS.md.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck source=hack/release-key.sh
source "$REPO_ROOT/hack/release-key.sh"

PUB="$REPO_ROOT/server-go/internal/updater/releasekey.pub"
CLI_PUB="$REPO_ROOT/cli/cmd/kusoCli/releasekey.pub"
SCRIPTS_COPY="$REPO_ROOT/server-go/internal/installscripts/scripts"
KEY_DIR="${KUSO_KEYS_DIR:-$HOME/.kuso/release-keys}"

die() { echo "error: $*" >&2; exit 1; }

# trust <public key>...: writes the list to every place that verifies.
trust() {
  local line="$*" f
  printf '%s\n' "$@" > "$PUB"
  cp "$PUB" "$CLI_PUB"
  for f in install.sh install-cli.sh; do
    sed -E "s|^(KUSO_)?RELEASE_PUBKEY=\"[A-Za-z0-9+/= ]*\"\$|\1RELEASE_PUBKEY=\"${line}\"|" "$REPO_ROOT/hack/$f" > "$REPO_ROOT/hack/$f.new"
    cat "$REPO_ROOT/hack/$f.new" > "$REPO_ROOT/hack/$f"
    rm -f "$REPO_ROOT/hack/$f.new"
    grep -qF "RELEASE_PUBKEY=\"${line}\"" "$REPO_ROOT/hack/$f" || die "could not write the keys into hack/$f"
    cp "$REPO_ROOT/hack/$f" "$SCRIPTS_COPY/$f"
  done
  echo "trusted keys (commit the change): $line"
}

trust_key() {
  local pub trusted=()
  release_key_unlock "$1" || exit 1
  pub="$(release_key_pub "$1")"
  read -ra trusted <<< "$(release_keys_trusted "$PUB")"
  if release_key_is_trusted "$pub" "${trusted[*]:-}"; then
    trust "${trusted[@]}"
  else
    trust ${trusted[@]+"${trusted[@]}"} "$pub"
  fi
}

# new_key <file>
new_key() {
  local cipher=()
  mkdir -p "$KEY_DIR"
  chmod 700 "$KEY_DIR"
  if [[ "$NO_PASSPHRASE" != "1" ]]; then
    release_key_passphrase || die "no passphrase for the new key: set KUSO_RELEASE_KEY_PASSPHRASE or pass --no-passphrase"
    cipher=(-aes-256-cbc -pass env:RELEASE_KEY_PASS)
  fi
  (umask 077; RELEASE_KEY_PASS="$RELEASE_KEY_PASS" openssl genpkey -algorithm ed25519 ${cipher[@]+"${cipher[@]}"} -out "$1")
  echo "wrote private key: $1 (never commit it; keep a copy offline)"
}

MODE=first REVOKE="" NO_PASSPHRASE=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --second) MODE=second ;;
    --protect) MODE=protect ;;
    --revoke) MODE=revoke; REVOKE="${2:-}"; [[ -n "$REVOKE" ]] || die "--revoke needs a public key"; shift ;;
    --no-passphrase) NO_PASSPHRASE=1 ;;
    *) die "unknown argument: $1" ;;
  esac
  shift
done

case "$MODE" in
  first|second)
    key="$KEY_DIR/release.pem"
    [[ "$MODE" == first ]] || key="$KEY_DIR/release-2.pem"
    if [[ -s "$key" ]]; then
      echo "private key already there: $key"
    elif [[ "$MODE" == first && -s "$PUB" ]]; then
      # A new key here would sign releases every install refuses.
      die "releasekey.pub trusts a key, but $key is missing. Put it back, or use the spare (docs/RELEASE_KEYS.md)"
    else
      new_key "$key"
    fi
    trust_key "$key"
    ;;
  protect)
    key="$KEY_DIR/release.pem"
    out="$KEY_DIR/release.enc.pem"
    [[ -s "$key" ]] || die "no key at $key"
    ! release_key_encrypted "$key" || die "$key has a passphrase already"
    [[ ! -e "$out" ]] || die "$out is there already"
    release_key_passphrase || die "set KUSO_RELEASE_KEY_PASSPHRASE to the new passphrase"
    (umask 077; RELEASE_KEY_PASS="$RELEASE_KEY_PASS" openssl pkey -in "$key" -aes-256-cbc -passout env:RELEASE_KEY_PASS -out "$out")
    [[ "$(release_key_pub "$out")" == "$(release_key_pub "$key")" ]] || die "$out doesn't open to the same key; the original is unchanged"
    echo "wrote $out. The plain key is still there. Once a backup of the new file is safe:"
    echo "  mv '$out' '$key'"
    ;;
  revoke)
    read -ra trusted <<< "$(release_keys_trusted "$PUB")"
    release_key_is_trusted "$REVOKE" "${trusted[*]:-}" || die "$REVOKE is not a trusted key"
    [[ ${#trusted[@]} -gt 1 ]] || die "it is the only trusted key; add a spare first (--second), and ship that"
    keep=()
    for k in "${trusted[@]}"; do [[ "$k" == "$REVOKE" ]] || keep+=("$k"); done
    trust "${keep[@]}"
    ;;
esac
