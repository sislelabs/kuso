# shellcheck shell=bash
# Shared by release.sh and release-keygen.sh: reading the Ed25519 release key,
# which may be protected by a passphrase, and the list of trusted public keys.
# docs/RELEASE_KEYS.md has the runbook.

# Not exported: only the openssl calls below get to see it.
RELEASE_KEY_PASS=""

# release_key_openssl <args...>: openssl with the passphrase at hand.
release_key_openssl() { RELEASE_KEY_PASS="$RELEASE_KEY_PASS" openssl "$@" -passin env:RELEASE_KEY_PASS; }

release_key_encrypted() { grep -q "^-----BEGIN ENCRYPTED" "$1"; }

# release_key_passphrase: finds it in KUSO_RELEASE_KEY_PASSPHRASE, the macOS
# keychain (item KUSO_RELEASE_KEYCHAIN_ITEM, default kuso-release-key), or
# asks on a terminal.
release_key_passphrase() {
  [[ -z "$RELEASE_KEY_PASS" ]] || return 0
  RELEASE_KEY_PASS="${KUSO_RELEASE_KEY_PASSPHRASE:-}"
  unset KUSO_RELEASE_KEY_PASSPHRASE
  if [[ -z "$RELEASE_KEY_PASS" ]] && command -v security >/dev/null 2>&1; then
    RELEASE_KEY_PASS="$(security find-generic-password -s "${KUSO_RELEASE_KEYCHAIN_ITEM:-kuso-release-key}" -w 2>/dev/null || true)"
  fi
  if [[ -z "$RELEASE_KEY_PASS" && -t 0 ]]; then
    read -rsp "Passphrase of the release key: " RELEASE_KEY_PASS
    echo >&2
  fi
  [[ -n "$RELEASE_KEY_PASS" ]]
}

# release_key_pub <private key>: prints the raw public half in base64, as
# releasekey.pub holds it.
release_key_pub() {
  local pub
  pub="$(release_key_openssl pkey -in "$1" -pubout -outform DER 2>/dev/null | tail -c 32 | openssl base64 -A)" || return 1
  # 32 bytes are 44 characters.
  [[ ${#pub} -eq 44 ]] || return 1
  printf '%s' "$pub"
}

# release_key_unlock <private key>: makes sure the key can be used, so a wrong
# passphrase shows before anything is built.
release_key_unlock() {
  if release_key_encrypted "$1" && ! release_key_passphrase; then
    echo "error: $1 is protected by a passphrase: set KUSO_RELEASE_KEY_PASSPHRASE, or store it with: security add-generic-password -s kuso-release-key -a \"\$USER\" -w" >&2
    return 1
  fi
  release_key_pub "$1" >/dev/null || { echo "error: cannot read $1 (wrong passphrase?)" >&2; return 1; }
}

# release_key_sign <private key> <file>: prints the base64 signature.
release_key_sign() { release_key_openssl pkeyutl -sign -inkey "$1" -rawin -in "$2" | openssl base64 -A; }

# release_keys_trusted <releasekey.pub>: the trusted public keys on one line,
# the way the install scripts hold them.
release_keys_trusted() { local k; k="$(tr -s '[:space:]' ' ' < "$1")"; k="${k# }"; printf '%s' "${k% }"; }

# release_key_is_trusted <public key> <trusted keys on one line>
release_key_is_trusted() { [[ -n "$1" && " $2 " == *" $1 "* ]]; }
