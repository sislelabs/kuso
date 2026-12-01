package buildcontroller

// contextCheckScript keeps the build context and the Dockerfile inside the
// clone (ISO-R1). The repo, and for static builds its build script, decides
// what is at these paths. buildctl follows a linked context root, so a link
// to / would upload this container's registry credential and buildkit
// client key for a COPY to bake into the image, and the check after this
// one prints parts of the Dockerfile. Links inside the context are safe:
// buildkit resolves them against it.
//
// Runs in moby/buildkit's busybox sh.
const contextCheckScript = `
kuso_inside_clone() {
  KUSO_REAL=$(readlink -f "$1") || return 1
  case "$KUSO_REAL" in /workspace/src|/workspace/src/*) return 0 ;; esac
  return 1
}
if [ ! -d "$CTX" ]; then
  echo "ERROR: the repository has no directory $REPO_PATH" >&2
  exit 1
fi
if ! kuso_inside_clone "$CTX"; then
  echo "ERROR: $REPO_PATH is a link that leads outside the repository; refusing to build" >&2
  exit 1
fi
CTX=$KUSO_REAL
if [ -e "$CTX/$DF" ] && ! kuso_inside_clone "$CTX/$DF"; then
  echo "ERROR: $DF is a link that leads outside the repository; refusing to build" >&2
  exit 1
fi
`
