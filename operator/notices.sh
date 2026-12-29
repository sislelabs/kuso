#!/bin/sh
# Prints the licence notices of the helm-operator in this image. Run in its
# patched source tree by the Dockerfile.
set -eu
cat <<EOF
This image contains helm-operator ${HELM_OPERATOR_VERSION} from the operator-sdk
project (https://github.com/operator-framework/operator-sdk, commit
${HELM_OPERATOR_COMMIT}), under the Apache License 2.0.

It was modified by SisleLabs for kuso. The changes are the patches in
https://github.com/sislelabs/kuso/tree/main/operator/patches, which touch:
$(git status --short | awk '{print "  " $2}')

EOF
cat LICENSE
go list -deps -tags=containers_image_openpgp -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/helm-operator |
  sort -u > /tmp/modules
while read -r path version dir; do
  printf '\n\n---- %s %s ----\n\n' "$path" "$version"
  find "$dir" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' \) -exec cat {} + | grep . ||
    { echo "no licence found for $path $version" >&2; exit 1; }
done < /tmp/modules
