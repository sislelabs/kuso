package buildcontroller

import (
	"encoding/json"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/registryauth"
)

// sourcePolicy is the BuildKit source policy of one build (ISO-01). The
// registry has one credential that reads every repository and buildkit
// forwards it for any image a Dockerfile names, so the policy limits the
// in-cluster registry to the project's own repositories and those the
// operator shares. buildkit evaluates it on the resolved ref, after ARG
// expansion. The build's own push and cache legs are not sources. Other
// spellings of the registry host need no rule: buildkit has plain HTTP and
// the credential configured for this one only. Last matching rule wins.
func sourcePolicy(project string) string {
	type selector struct {
		Identifier string `json:"identifier"`
	}
	type rule struct {
		Action   string   `json:"action"`
		Selector selector `json:"selector"`
	}
	rules := []rule{{"DENY", selector{"docker-image*://" + builds.RegistryHost + "/*"}}}
	for _, p := range append([]string{project}, registryauth.SharedImageProjects()...) {
		if p != "" {
			rules = append(rules, rule{"ALLOW", selector{"docker-image*://" + builds.RegistryHost + "/" + p + "/*"}})
		}
	}
	out, err := json.Marshal(map[string]any{"rules": rules})
	if err != nil {
		panic(err) // plain strings: can't fail
	}
	return string(out)
}

// foreignImageCheckScript names the offending line before buildkit refuses
// it (see sourcePolicy, the actual boundary). It scans the Dockerfile and
// the build-arg values for an in-cluster registry ref whose first path
// segment is not this project, and only warns: a mention in a comment or an
// unused stage builds fine.
//
// Shell builtins plus printenv only; it runs in moby/buildkit's busybox sh.
const foreignImageCheckScript = `
kuso_foreign_refs() {
  set -f
  while IFS= read -r _l || [ -n "$_l" ]; do
    for _t in $_l; do
      case "$_t" in *kuso-registry*) ;; *) continue ;; esac
      _pre=${_t%%kuso-registry*}
      case "$_pre" in ""|*=|*\"|*\'|*/) ;; *) continue ;; esac
      _rest=${_t#*kuso-registry}
      case "$_rest" in [:./]*/*) ;; *) continue ;; esac
      _path=${_rest#*/}
      case " $KUSO_BUILD_PROJECT ${KUSO_SHARED_IMAGE_PROJECTS:-} " in *" ${_path%%/*} "*) continue ;; esac
      printf '%s\n' "$_t"
    done
  done
  set +f
}
# Build-arg values can carry credentials: report the key, never the value.
KUSO_FOREIGN=$(
  if [ -f "$CTX/$DF" ]; then kuso_foreign_refs < "$CTX/$DF"; fi
  for _k in $KUSO_BUILDENV_KEYS; do
    if [ -n "$( (printenv "KUSO_BE_${_k}" || true) | kuso_foreign_refs)" ]; then echo "build env ${_k}"; fi
  done
  for _k in $KUSO_BUILDARG_KEYS; do
    if [ -n "$( (printenv "KUSO_BA_${_k}" || true) | kuso_foreign_refs)" ]; then echo "build arg ${_k}"; fi
  done
  true
)
if [ -n "$KUSO_FOREIGN" ] && [ -n "${KUSO_BUILD_PROJECT:-}" ]; then
  echo "WARNING: this build names images of another project on the in-cluster registry and will be denied by policy if it pulls them; a build may only use its own project's images (${KUSO_BUILD_PROJECT}/...). Build the base image in this project, push it to an external registry, or ask the operator to share the project (KUSO_SHARED_IMAGE_PROJECTS on kuso-server):"
  printf '%s\n' "$KUSO_FOREIGN" | while IFS= read -r _r; do echo "  $_r"; done
fi
`

func foreignImageCheckEnv(b *kube.KusoBuild) []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "KUSO_BUILD_PROJECT", Value: b.Spec.Project},
		{Name: "KUSO_SHARED_IMAGE_PROJECTS", Value: strings.Join(registryauth.SharedImageProjects(), " ")},
		{Name: "KUSO_SOURCE_POLICY", Value: sourcePolicy(b.Spec.Project)},
	}
}
