#!/usr/bin/env sh
# install-cli.sh — one-liner installer for the kuso CLI.
#
#   curl -fsSL https://kuso.sislelabs.com/install-cli.sh | sh
#
# Strategy (in order):
#   1. Try to download a published release binary from GitHub
#      (sislelabs/kuso releases). Binaries are named
#      kuso-${OS}-${ARCH} — produced by hack/release.sh on every
#      tagged version.
#      The binary is checked against the release's SHA256SUMS, and
#      SHA256SUMS against the kuso release key when OpenSSL 3 is on PATH.
#      A release without either (or a host without sha256sum/shasum) is
#      refused unless KUSO_CLI_ALLOW_UNVERIFIED=1.
#   2. Fall back to building the same tag from source if git + Go are
#      on PATH (the CLI module path is `kuso`, so `go install` from
#      GitHub can't resolve it).
#   3. Print a manual-build hint if neither works.
#
# Drops the binary into ~/.local/bin/kuso (or /usr/local/bin when run
# as root), and kuso-mcp (the MCP server for AI agents) next to it;
# KUSO_CLI_SKIP_MCP=1 leaves that out. Honors KUSO_CLI_VERSION=vX.Y.Z to
# pin a specific tag.
#
# Why no curl|sudo bash? sudo is only required if you want
# /usr/local/bin (i.e. you're already root). Otherwise ~/.local/bin
# is unprivileged and good enough — and avoids the all-too-common
# pattern of unauthenticated bash piped through sudo.

set -eu

REPO="${KUSO_CLI_REPO:-sislelabs/kuso}"
VERSION="${KUSO_CLI_VERSION:-latest}"
# server-go/internal/updater/releasekey.pub; release.sh refuses to ship
# when the two differ.
RELEASE_PUBKEY="PA/PGYRHPzk4HkFDek3poIQjFeOyMc+5Nq5zBLhnRks="
# The newest release whose SHA256SUMS has no signature.
LAST_UNSIGNED="0.53.1"

# --- helpers ---------------------------------------------------------

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m==>\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31m==>\033[0m %s\n' "$*" >&2; exit 1; }

uname_os() {
  case "$(uname -s)" in
    Darwin*) echo "darwin" ;;
    Linux*)  echo "linux" ;;
    MINGW*|MSYS*|CYGWIN*) echo "windows" ;;
    *) die "unsupported OS: $(uname -s)" ;;
  esac
}

uname_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *) die "unsupported arch: $(uname -m)" ;;
  esac
}

OS="$(uname_os)"
ARCH="$(uname_arch)"
EXT=""
[ "$OS" = "windows" ] && EXT=".exe"

if [ "$(id -u)" = "0" ]; then
  DEST="/usr/local/bin/kuso${EXT}"
else
  DEST="${HOME}/.local/bin/kuso${EXT}"
  mkdir -p "$(dirname "$DEST")"
fi

resolve_latest() {
  curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
    | grep -o '"tag_name": *"[^"]*"' \
    | head -n1 \
    | sed 's/.*: *"\(.*\)"/\1/' \
    || true
}

# --- step 1: prebuilt binary ----------------------------------------

if [ "$VERSION" = "latest" ]; then
  VERSION="$(resolve_latest)"
fi

ASSET="kuso-${OS}-${ARCH}${EXT}"
MCP_ASSET="kuso-mcp-${OS}-${ARCH}${EXT}"
MCP_DEST="$(dirname "$DEST")/kuso-mcp${EXT}"
URL=""
if [ -n "${VERSION:-}" ]; then
  URL="https://github.com/${REPO}/releases/download/${VERSION}/${ASSET}"
fi

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# unverified <reason>: refuses, unless KUSO_CLI_ALLOW_UNVERIFIED=1.
unverified() {
  if [ "${KUSO_CLI_ALLOW_UNVERIFIED:-0}" = "1" ]; then
    warn "$1 — installing it unverified (KUSO_CLI_ALLOW_UNVERIFIED=1)"
    return 0
  fi
  die "$1 — refusing to install an unverified binary. Set KUSO_CLI_ALLOW_UNVERIFIED=1 to accept it"
}

# verify_signature <SHA256SUMS file>: dies when the release key did not sign
# it. No signature, or no OpenSSL 3 to check it with, is refused unless
# KUSO_CLI_ALLOW_UNVERIFIED=1. That includes releases up to LAST_UNSIGNED,
# which never had one: "latest" can be pointed at an old tag.
SIGNED=0
verify_signature() {
  sig="$(mktemp)"
  if ! curl -fsSL -o "$sig" "https://github.com/${REPO}/releases/download/${VERSION}/SHA256SUMS.sig" 2>/dev/null; then
    rm -f "$sig"
    unverified "release ${VERSION} has no SHA256SUMS.sig (releases up to v${LAST_UNSIGNED} never had one)"
    return 0
  fi
  # macOS's /usr/bin/openssl is LibreSSL, which can't verify Ed25519;
  # Homebrew's OpenSSL 3 lives outside PATH by default. KUSO_CLI_OPENSSL
  # names another one.
  ossl=""
  for c in ${KUSO_CLI_OPENSSL:-openssl /opt/homebrew/opt/openssl@3/bin/openssl /usr/local/opt/openssl@3/bin/openssl}; do
    case "$("$c" version 2>/dev/null)" in
      "OpenSSL 3"*|"OpenSSL 4"*) ossl="$c"; break ;;
    esac
  done
  if [ -z "$ossl" ]; then
    rm -f "$sig"
    unverified "can't check the release signature without OpenSSL 3 (brew install openssl@3, or point KUSO_CLI_OPENSSL at one)"
    return 0
  fi
  raw="$(mktemp)"; pub="$(mktemp)"
  tr -d '[:space:]' < "$sig" | "$ossl" base64 -d -A > "$raw" || true
  ok=0
  for key in $RELEASE_PUBKEY; do
    # The fixed DER prefix of an Ed25519 public key, then its 32 bytes.
    { printf '\060\052\060\005\006\003\053\145\160\003\041\000'; printf '%s' "$key" | "$ossl" base64 -d -A; } > "$pub"
    if "$ossl" pkeyutl -verify -pubin -keyform DER -inkey "$pub" -rawin -in "$1" -sigfile "$raw" >/dev/null 2>&1; then
      ok=1
      break
    fi
  done
  rm -f "$sig" "$raw" "$pub"
  [ "$ok" = "1" ] || die "SHA256SUMS of ${VERSION} is not signed by the kuso release key — refusing to install"
  SIGNED=1
  log "signature verified"
}

# fetch_sums: downloads and checks SHA256SUMS into $SUMS; $SUMS stays empty
# when there is none and that was accepted.
SUMS=""
fetch_sums() {
  SUMS="$(mktemp)"
  if ! curl -fsSL -o "$SUMS" "https://github.com/${REPO}/releases/download/${VERSION}/SHA256SUMS" 2>/dev/null; then
    rm -f "$SUMS"
    SUMS=""
    unverified "release ${VERSION} has no SHA256SUMS"
    return 0
  fi
  verify_signature "$SUMS"
}

# verify_checksum <file> <asset>: dies on a mismatch, and on a missing
# SHA256SUMS or hashing tool unless KUSO_CLI_ALLOW_UNVERIFIED=1.
verify_checksum() {
  [ -n "$SUMS" ] || return 0
  want="$(awk -v a="$2" '$2 == a || $2 == "*"a {print $1}' "$SUMS" | head -n1)"
  [ -n "$want" ] || die "SHA256SUMS for ${VERSION} has no entry for $2 — refusing to install"
  got="$(sha256_file "$1")"
  if [ -z "$got" ]; then
    unverified "no sha256sum/shasum on PATH"
    return 0
  fi
  [ "$got" = "$want" ] || die "checksum mismatch for $2: got ${got}, SHA256SUMS says ${want} — refusing to install"
  log "checksum of $2 verified (${got})"
}

# install_binary <file> <dest> <version argument>: moves file into place. A
# signed one has to be the release asked for: SHA256SUMS doesn't name its
# release, so an old release's files under a new tag pass the other checks.
install_binary() {
  chmod +x "$1"
  mv "$1" "$2.new"
  if [ "$SIGNED" = "1" ]; then
    home="$(mktemp -d)"
    said="$(cd "$home" && env -u KUSO_TOKEN -u KUSO_URL -u KUSO_API_URL HOME="$home" KUSO_AUTO_UPDATE=0 "$2.new" "$3" 2>/dev/null | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+' | head -n1 || true)"
    rm -rf "$home"
    if [ "v${said}" != "v${VERSION#v}" ]; then
      rm -f "$2.new"
      die "the files of release ${VERSION} say they are ${said:-of no version} — refusing to install"
    fi
  fi
  mv "$2.new" "$2"
}

if [ -n "$URL" ]; then
  log "trying ${URL}"
  TMP="$(mktemp)"
  if curl -fsSL -o "$TMP" "$URL" 2>/dev/null && [ -s "$TMP" ]; then
    fetch_sums
    verify_checksum "$TMP" "$ASSET"
    install_binary "$TMP" "$DEST" version
    log "installed kuso ${VERSION} to ${DEST}"
    if [ "${KUSO_CLI_SKIP_MCP:-0}" != "1" ]; then
      TMP="$(mktemp)"
      # Releases up to LAST_UNSIGNED have no kuso-mcp.
      if curl -fsSL -o "$TMP" "https://github.com/${REPO}/releases/download/${VERSION}/${MCP_ASSET}" 2>/dev/null && [ -s "$TMP" ]; then
        verify_checksum "$TMP" "$MCP_ASSET"
        install_binary "$TMP" "$MCP_DEST" --version
        log "installed kuso-mcp ${VERSION} to ${MCP_DEST}"
      else
        rm -f "$TMP"
        warn "release ${VERSION} has no ${MCP_ASSET}; the CLI works without it"
      fi
    fi
    [ -n "$SUMS" ] && rm -f "$SUMS"
  else
    rm -f "$TMP"
    warn "no published binary at ${URL}"
    warn "(asset list: https://github.com/${REPO}/releases/${VERSION:-latest})"
    URL=""
  fi
fi

# --- step 2: build-from-source fallback -----------------------------

if [ -z "$URL" ]; then
  if command -v go >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
    REF="${VERSION:-main}"
    log "no prebuilt binary — building ${REF} from source"
    SRC="$(mktemp -d)"
    if git clone --quiet --depth 1 --branch "$REF" "https://github.com/${REPO}.git" "$SRC" \
        && (cd "$SRC/cli" && go build -ldflags "-X kuso/cmd/kusoCli/version.ldflagsVersion=${REF}" -o "$DEST" ./cmd); then
      if [ "${KUSO_CLI_SKIP_MCP:-0}" != "1" ]; then
        (cd "$SRC/mcp" && go build -ldflags "-X main.serverVersion=${REF}" -o "$MCP_DEST" .) || warn "building kuso-mcp failed; the CLI works without it"
      fi
      rm -rf "$SRC"
      log "installed kuso ${REF} (built from source) to ${DEST}"
    else
      rm -rf "$SRC"
      die "source build failed. Try: git clone https://github.com/${REPO} && cd kuso/cli && go build -o ${DEST} ./cmd"
    fi
  else
    die "no prebuilt binary, and no git + Go toolchain to build from source. Install Go (https://go.dev/dl/) or download a release manually."
  fi
fi

# --- step 3: PATH check ---------------------------------------------

case ":$PATH:" in
  *":$(dirname "$DEST"):"*) : ;;
  *) warn "$(dirname "$DEST") is not on PATH — add: export PATH=\"$(dirname "$DEST"):\$PATH\"" ;;
esac

echo
echo "Verify:    kuso version"
echo "Next:      kuso login --api https://your-kuso.example.com -u admin"
echo "Agents:    claude mcp add kuso -- kuso mcp --read-only"
echo
echo "If your instance was installed with --le-staging (an untrusted test"
echo "certificate), use KUSO_INSECURE=1 until it has a real one:"
echo "    KUSO_INSECURE=1 kuso login --api https://your-kuso.example.com -u admin"
