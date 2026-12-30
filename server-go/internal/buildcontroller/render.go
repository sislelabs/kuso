package buildcontroller

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"kuso/server/internal/buildkittls"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// renderServiceAccount mirrors the chart's per-build SA:
// `<build>-runner`, no bindings, automount=false. The SA's identity
// matters even with automount=false because admission webhooks
// (Kyverno / OPA / Pod Security) evaluate against it — a kaniko
// node-escape can't borrow the namespace's `default` SA grants if
// the build pod runs as a freshly-minted SA with no bindings.
func renderServiceAccount(buildName, ns string, owner metav1.OwnerReference) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:            buildName + "-runner",
			Namespace:       ns,
			OwnerReferences: []metav1.OwnerReference{owner},
			Labels:          map[string]string{"app.kubernetes.io/managed-by": "kuso"},
		},
		AutomountServiceAccountToken: ptrFalse(),
	}
}

// renderJob mirrors templates/job.yaml. The conditional branches on
// strategy match the chart's `{{- if eq .Values.strategy ... }}`
// gates: nixpacks-plan / static-plan are init containers, buildpacks
// creator is a primary container that replaces buildkit when the
// strategy is buildpacks. errors from resourceRequirements bubble up
// — but kuso-server already validates resource shapes before stamping
// the CR, so a parse failure here implies an external apply.
// buildkitHost is the daemon this build runs on (buildkit.HostFor).
func renderJob(buildName, ns string, b *kube.KusoBuild, owner metav1.OwnerReference, buildkitHost string) *batchv1.Job {
	strategy := strategyOf(b)
	labels := kusoBuildLabels(b, buildName)
	res, _ := resourceRequirements(b) // error already vetted server-side

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            buildName,
			Namespace:       ns,
			Labels:          labels,
			OwnerReferences: []metav1.OwnerReference{owner},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptrInt32(jobBackoffLimit),
			TTLSecondsAfterFinished: ptrInt32(jobTTLSecondsAfter),
			// ActiveDeadlineSeconds caps a stuck build at 1h. Without
			// it a nixpacks build with a broken Dockerfile can hold a
			// node for hours waiting for an apt mirror. Cancel still
			// works at any time; this is the kubelet-side timeout.
			ActiveDeadlineSeconds: ptrInt64(int64(jobActiveBudgetMins) * 60),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: renderPodSpec(buildName, b, strategy, res, buildkitHost),
			},
		},
	}
	return job
}

// renderPodSpec assembles the pod spec — init containers + primary
// container, volumes, tolerations, affinity, security context.
func renderPodSpec(buildName string, b *kube.KusoBuild, strategy string, res corev1.ResourceRequirements, buildkitHost string) corev1.PodSpec {
	spec := corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyNever,
		// Pod-level fsGroup=1000 makes the cache PVC's mount point
		// group-writable by GID 1000 (the cache-init / nixpacks-plan
		// runAsUser). runAsNonRoot intentionally NOT set at pod
		// level — env-detect baked in ripgrep/jq runs as 1000, but
		// clone (alpine/git) and nixpacks-plan need root for apk add.
		// Each long-running container drops to non-root via its own
		// securityContext.
		SecurityContext: &corev1.PodSecurityContext{
			FSGroup: ptrInt64(1000),
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		},
		ServiceAccountName:           buildName + "-runner",
		AutomountServiceAccountToken: ptrFalse(),
		// Build-pool steering: prefer nodes labelled
		// kuso.sislelabs.com/build=true. Soft preference so the Job
		// still schedules on a vanilla cluster with no build pool.
		// Toleration is unconditional so a tainted build node accepts
		// these Jobs.
		Tolerations: []corev1.Toleration{
			{
				Key:      "kuso.sislelabs.com/build",
				Operator: corev1.TolerationOpExists,
				Effect:   corev1.TaintEffectNoSchedule,
			},
		},
		Affinity: &corev1.Affinity{
			NodeAffinity: &corev1.NodeAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{
					{
						Weight: 100,
						Preference: corev1.NodeSelectorTerm{
							MatchExpressions: []corev1.NodeSelectorRequirement{
								{
									Key:      "kuso.sislelabs.com/build",
									Operator: corev1.NodeSelectorOpIn,
									Values:   []string{"true"},
								},
							},
						},
					},
				},
			},
		},
		Volumes: renderVolumes(b, strategy),
	}

	// Init containers in chart order:
	//   1. cache-init (only when a PVC is attached)
	//   2. clone (always)
	//   3. env-detect (always)
	//   4. nixpacks-plan (only when strategy=nixpacks)
	//   5. static-plan (only when strategy=static)
	var inits []corev1.Container
	if hasCache(b) {
		inits = append(inits, renderCacheInitContainer())
	}
	inits = append(inits, renderCloneContainer(buildName, b))
	inits = append(inits, renderEnvDetectContainer(b))
	if strategy == "nixpacks" {
		inits = append(inits, renderNixpacksPlanContainer(b))
	}
	if strategy == "static" {
		inits = append(inits, renderStaticPlanContainer(b))
	}
	spec.InitContainers = inits

	// Primary container: buildpacks creator OR buildkit client.
	if strategy == "buildpacks" {
		spec.Containers = []corev1.Container{renderBuildpacksContainer(buildName, b, res)}
	} else {
		spec.Containers = []corev1.Container{renderBuildkitContainer(b, strategy, res, buildkitHost)}
	}

	return spec
}

// preferBuildkitNode adds a soft preference for the node running the
// build's buildkitd daemon, so the build context upload stays on-node.
// Preferred only: a full or cordoned node never blocks the build.
// buildpacks never talks to buildkitd, so it gets no preference.
func preferBuildkitNode(spec *corev1.PodSpec, strategy, node string) {
	if node == "" || strategy == "buildpacks" || spec.Affinity == nil || spec.Affinity.NodeAffinity == nil {
		return
	}
	na := spec.Affinity.NodeAffinity
	na.PreferredDuringSchedulingIgnoredDuringExecution = append(na.PreferredDuringSchedulingIgnoredDuringExecution,
		corev1.PreferredSchedulingTerm{
			Weight: 100,
			Preference: corev1.NodeSelectorTerm{
				MatchFields: []corev1.NodeSelectorRequirement{{
					Key:      "metadata.name",
					Operator: corev1.NodeSelectorOpIn,
					Values:   []string{node},
				}},
			},
		})
}

// dropAllCapsNonRoot is the securityContext we apply to every
// container that doesn't need root. Pinned here so a future tighten
// (e.g. seccompProfile per container) lands in one place.
func dropAllCapsNonRoot(uid, gid int64) *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptrFalse(),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		RunAsUser:  ptrInt64(uid),
		RunAsGroup: ptrInt64(gid),
	}
}

// dropAllCapsRootAllowed is for containers that need root (apk add
// at runtime — clone, nixpacks-plan). allowPrivilegeEscalation is
// still false; we just don't pin runAsUser=1000.
func dropAllCapsRootAllowed() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptrFalse(),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
	}
}

// renderVolumes assembles the volumes array. Workspace is always
// present (emptyDir shared by every container). cache PVC, docker-
// config Secret, layers/cnb-cache (buildpacks) are conditional.
func renderVolumes(b *kube.KusoBuild, strategy string) []corev1.Volume {
	vols := []corev1.Volume{
		{
			Name:         "workspace",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
	if hasCache(b) {
		vols = append(vols, corev1.Volume{
			Name: "cache",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: b.Spec.Cache.PVCName,
				},
			},
		})
	}
	if hasAuthSecret(b) && strategy != "buildpacks" {
		// kaniko/buildkit reads /tmp/.docker/config.json from the
		// SA's docker-config Secret. Buildpacks reads creds inline
		// via the CNB_REGISTRY_AUTH env, so the Secret mount is
		// skipped for buildpacks.
		vols = append(vols, corev1.Volume{
			Name: "docker-config",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: b.Spec.Auth.SecretName,
					Items: []corev1.KeyToPath{
						{Key: ".dockerconfigjson", Path: "config.json"},
					},
				},
			},
		})
	}
	if strategy != "buildpacks" {
		// buildkitd client certificate (buildkittls). Optional: absent
		// until kuso-server mints it, and the script falls back to
		// plaintext without it.
		vols = append(vols, corev1.Volume{
			Name: "buildkit-tls",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: buildkittls.ClientSecretName,
					Optional:   ptrTrue(),
				},
			},
		})
	}
	if strategy == "buildpacks" {
		vols = append(vols, corev1.Volume{
			Name:         "layers",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		if hasCache(b) {
			vols = append(vols, corev1.Volume{
				Name: "cnb-cache",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
						ClaimName: b.Spec.Cache.PVCName,
					},
				},
			})
		} else {
			vols = append(vols, corev1.Volume{
				Name:         "cnb-cache",
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			})
		}
	}
	return vols
}

func hasAuthSecret(b *kube.KusoBuild) bool {
	return b != nil && b.Spec.Auth != nil && b.Spec.Auth.SecretName != ""
}

// renderCacheInitContainer mirrors the chart's `cache-init`. Idempotent
// mkdir + best-effort chmod. Runs as 1000:1000 so PSS-restricted
// namespaces accept it.
func renderCacheInitContainer() corev1.Container {
	return corev1.Container{
		Name:            "cache-init",
		Image:           pinnedImage(defaultCacheInitImage),
		SecurityContext: dropAllCapsNonRoot(1000, 1000),
		Command:         []string{"/bin/sh", "-c"},
		Args: []string{`
set -e
mkdir -p /cache/nix /cache/deps/npm /cache/deps/go-mod \
         /cache/deps/go-build /cache/deps/pip \
         /cache/deps/cargo /cache/deps/gradle /cache/deps/m2
chmod -R g+w /cache/nix /cache/deps 2>/dev/null || true
du -sh /cache/* 2>/dev/null || true
`},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "cache", MountPath: "/cache"},
		},
	}
}

// renderCloneContainer is the always-on git clone init. Private repos read
// a clone token (KUSO_GIT_TOKEN) from the chart-rendered <build>-token
// Secret. For GitHub the kuso-server build poller mints a short-lived App
// installation token; for GitLab it copies the service's stored deploy /
// project-access token. The HTTP userinfo differs per provider: GitHub uses
// "x-access-token:<tok>", GitLab uses "oauth2:<tok>".
func renderCloneContainer(buildName string, b *kube.KusoBuild) corev1.Container {
	repoURL := ""
	branch := "main"
	ref := ""
	var repoRef *kube.KusoRepoRef
	if b != nil {
		repoRef = b.Spec.Repo
		if repoRef != nil {
			// Builds created before Create normalised scp URLs still
			// carry git@host:org/repo, which neither clone path handles.
			repoURL = builds.NormalizeRepoURL(repoRef.URL)
		}
		if b.Spec.Branch != "" {
			branch = b.Spec.Branch
		}
		ref = b.Spec.Ref
	}
	// Private = a token is needed to clone: a GitHub App installation OR a
	// stored token secret.
	provider := kube.RepoProviderForRef(repoRef)
	private := buildNeedsCloneToken(b)

	// Build the clone script. Values are quoted via shellQuote so a
	// malicious repo URL or branch (validated upstream but defense-in-
	// depth) can't break out.
	cloneCmd, defaultUser := "", ""
	var submoduleRepos []string
	if private {
		// Auth userinfo by provider. GitHub: x-access-token:<tok>.
		// GitLab: oauth2:<tok> (works for deploy/project/personal tokens).
		userinfo := "x-access-token"
		if provider == kube.ProviderGitLab {
			userinfo = "oauth2"
		}
		defaultUser = userinfo
		if b.Spec.Repo != nil && b.Annotations[builds.AnnPreviewEnv] == "" && b.Annotations[builds.AnnPreviewPR] == "" {
			submoduleRepos = kube.SubmodulePaths(repoURL, b.Spec.Repo.PrivateSubmodules)
		}
		// A GitHub App token never travels in the clear. A token the user
		// stored for an http:// host goes where they pointed it.
		scheme := "https"
		if b.Spec.GithubInstallationID == 0 && strings.HasPrefix(strings.ToLower(repoURL), "http://") {
			scheme = "http"
		}
		cloneCmd = fmt.Sprintf(`
if [ -z "$KUSO_GIT_TOKEN" ]; then
  echo "ERROR: KUSO_GIT_TOKEN must be set for private repos"
  exit 1
fi
URL=%s
BRANCH=%s
SCHEME=%s
case "$KUSO_GIT_USER,$URL" in ?*,http://*) SCHEME=http ;; esac
AUTH_URL="$SCHEME://${KUSO_GIT_USER:-%s}:${KUSO_GIT_TOKEN}@$(echo "$URL" | sed -E 's|^https?://||')"
`, shellQuote(repoURL), shellQuote(branch), scheme, userinfo)
	} else {
		cloneCmd = fmt.Sprintf(`
BRANCH=%s
AUTH_URL=%s
`, shellQuote(branch), shellQuote(repoURL))
	}
	// A preview build's PR head may live in a fork: its branch and SHA are
	// absent from the base repo, which still serves them as
	// refs/pull/<N>/head. Fall back to that ref when the branch clone or
	// the SHA checkout fails.
	pr := ""
	if b != nil {
		if n, err := strconv.Atoi(b.Annotations[builds.AnnPreviewPR]); err == nil && n > 0 {
			pr = strconv.Itoa(n)
		}
	}
	cloneCmd += `PR=` + pr + `
if ! git clone --depth 1 --branch "$BRANCH" "$AUTH_URL" /workspace/src; then
  [ -n "$PR" ] || exit 1
  echo "branch $BRANCH not in this repo; fetching pull request #$PR head"
  rm -rf /workspace/src
  git init -q /workspace/src
  git -C /workspace/src remote add origin "$AUTH_URL"
  git -C /workspace/src fetch --depth 1 origin "refs/pull/$PR/head"
  git -C /workspace/src checkout -q FETCH_HEAD
fi
`

	refCheck := ""
	if b != nil && b.Annotations[builds.AnnRefOnBranch] != "" {
		refCheck = refOnBranchScript
	}
	// A host that accepts the connection and then sends nothing would hold
	// the build until the Job deadline (an hour) without a word.
	script := `set -e
export GIT_HTTP_LOW_SPEED_LIMIT=1 GIT_HTTP_LOW_SPEED_TIME=180 GIT_TERMINAL_PROMPT=0
cd /workspace
` + cloneCmd + `
cd /workspace/src
REF=` + shellQuote(ref) + `
` + refCheck + `if echo "$REF" | grep -Eq '^[0-9a-f]{40}$'; then
  if ! git checkout "$REF" 2>/dev/null; then
    if [ -n "$PR" ] && git fetch --depth 1 origin "refs/pull/$PR/head" && git checkout "$REF" 2>/dev/null; then
      :
    elif git fetch --depth 1 origin "$REF" && git checkout "$REF" 2>/dev/null; then
      echo "fetched $REF directly"
    else
      echo "checkout $REF failed; deepening clone"
      git fetch --unshallow
      git checkout "$REF"
    fi
  fi
else
  echo "ref $REF is not a SHA; using branch HEAD"
fi
echo "checked out: $(git rev-parse HEAD)"
# Drop clone credentials from .git/config: the workspace is the build context.
git remote set-url origin "$(printf '%s' ` + shellQuote(repoURL) + ` | sed -E 's|^(https?://)[^/]*@|\1|')"
` + submoduleScript(submoduleRepos, defaultUser)

	c := corev1.Container{
		Name:            "clone",
		Image:           defaultCloneImage,
		SecurityContext: dropAllCapsRootAllowed(),
		Command:         []string{"/bin/sh", "-c"},
		Args:            []string{script},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "workspace", MountPath: "/workspace"},
		},
	}
	if private {
		c.Env = []corev1.EnvVar{gitTokenEnvVar(buildName), gitUserEnvVar(buildName)}
	}
	return c
}

// submoduleScript fetches the checkout's submodules after origin lost its
// credentials, without them: the clone token can read other repos on the
// host, and .gitmodules is whatever the branch (or a fork's PR) says. SSH
// URLs are fetched over https, since the build has no key either. A
// submodule that can't be fetched anonymously is named in a warning
// rather than failing a build that never had it.
//
// private are the repos on the same host the service lets its builds fetch
// with the token: git gets it for exactly their addresses, whatever
// .gitmodules says. Git matches those addresses by case and git hosts
// don't, so a repo also gets it under the spelling .gitmodules uses.
func submoduleScript(private []string, defaultUser string) string {
	creds := ""
	if len(private) > 0 {
		quoted := make([]string, len(private))
		for i, r := range private {
			quoted[i] = shellQuote(r)
		}
		creds = `  case "$origin" in "$SCHEME"://*)
    auth="Authorization: Basic $(printf '%s:%s' "${KUSO_GIT_USER:-` + defaultUser + `}" "$KUSO_GIT_TOKEN" | base64 | tr -d '\n')"
    n=0
    git submodule init -q >/dev/null 2>&1 || true
    spelled="$(git config --get-regexp '^submodule\..*\.url$' |
      sed -nE 's#^[^ ]+ (ssh://git@[^/]+/|git@[^:/]+:|https?://[^/]+/)([A-Za-z0-9._/-]+)$#\2#p' | sed -E 's#(\.git)?/*$##')"
    for r in ` + strings.Join(quoted, " ") + `; do
      for p in $(printf '%s\n' "$r" $spelled | sort -u); do
        [ "$(printf '%s' "$p" | tr A-Z a-z)" = "$(printf '%s' "$r" | tr A-Z a-z)" ] || continue
        for s in "" .git; do
          export "GIT_CONFIG_KEY_$n=http.$origin$p$s.extraHeader" "GIT_CONFIG_VALUE_$n=$auth"
          n=$((n+1))
        done
      done
    done
    export GIT_CONFIG_COUNT=$n
    unset auth ;;
  esac
`
	}
	return strings.Replace(submoduleScriptBody, "#CREDS#\n", creds, 1)
}

const submoduleScriptBody = `if [ -f .gitmodules ]; then
  echo "fetching submodules"
  origin="$(git remote get-url origin | sed -nE 's|^(https?://[^/]+/).*|\1|p')"
#CREDS#
  unset KUSO_GIT_TOKEN AUTH_URL
  host="$(printf '%s' "$origin" | sed -E 's|^https?://([^/]+)/$|\1|')"
  set --
  for h in "$host" "${host%:*}" github.com gitlab.com bitbucket.org codeberg.org $(git config -f .gitmodules --get-regexp '^submodule\..*\.url$' |
      sed -nE 's#^[^ ]+ (ssh://)?git@([A-Za-z0-9.-]+)[:/].*#\2#p'); do
    [ -n "$h" ] || continue
    case "$h" in "$host"|"${host%:*}") base="$origin" ;; *) base="https://$h/" ;; esac
    set -- "$@" -c "url.$base.insteadOf=git@$h:" -c "url.$base.insteadOf=ssh://git@$h/"
  done
  git config -f .gitmodules --get-regexp '^submodule\..*\.path$' | while read -r _ p; do
    git "$@" submodule update --init --recursive --depth 1 -- "$p" ||
      echo "WARNING: submodule $p could not be fetched over https (only public submodules are, and the private ones the service names); the build continues without it"
  done
fi
`

// refOnBranchScript fails the clone unless REF is the cloned branch's head
// or an ancestor of it (builds.AnnRefOnBranch). Git hosts serve any commit
// of a repo's fork network by SHA, so being fetchable proves nothing. The
// main clone is shallow: history comes from a separate bare repo, commits
// only where the host supports filters. A branch wins over a same-named
// tag, as in clone --branch. For a preview the PR head counts too, since a
// fork PR's commits are on no branch of this repo.
const refOnBranchScript = `
kuso_ref_on() {
  rm -rf /workspace/.kuso-ref-check
  git init -q --bare /workspace/.kuso-ref-check
  git -C /workspace/.kuso-ref-check remote add origin "$AUTH_URL"
  git -C /workspace/.kuso-ref-check fetch -q --no-tags --filter=tree:0 origin "$1" 2>/dev/null &&
    git -C /workspace/.kuso-ref-check merge-base --is-ancestor "$REF" FETCH_HEAD 2>/dev/null
}
if [ "$REF" != "$(git rev-parse HEAD)" ]; then
  rc=0; git ls-remote --exit-code "$AUTH_URL" "refs/heads/$BRANCH" >/dev/null || rc=$?
  if [ "$rc" != 2 ] && kuso_ref_on "refs/heads/$BRANCH"; then :
  elif [ "$rc" = 2 ] && kuso_ref_on "refs/tags/$BRANCH"; then :
  elif [ -n "$PR" ] && kuso_ref_on "refs/pull/$PR/head"; then :
  else
    rm -rf /workspace/.kuso-ref-check
    echo "ERROR: commit $REF is not on branch $BRANCH, so it can't be built by someone without the project admin role" >&2
    exit 1
  fi
  rm -rf /workspace/.kuso-ref-check
fi
`

// buildNeedsCloneToken reports whether a build must clone with a token: a
// GitHub App installation OR a stored token secret (any provider).
func buildNeedsCloneToken(b *kube.KusoBuild) bool {
	if b == nil {
		return false
	}
	if b.Spec.GithubInstallationID > 0 {
		return true
	}
	return b.Spec.Repo != nil && b.Spec.Repo.TokenSecret != ""
}

// gitTokenEnvVar mounts the clone token from the <build>-token Secret as
// KUSO_GIT_TOKEN. Provider-agnostic: the poller writes the right token
// (GitHub App installation token or the GitLab stored token) under the
// same "token" key.
func gitTokenEnvVar(buildName string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: "KUSO_GIT_TOKEN",
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: buildName + "-token"},
				Key:                  "token",
			},
		},
	}
}

// gitUserEnvVar is the user name stored with the token, when there is one.
func gitUserEnvVar(buildName string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: "KUSO_GIT_USER",
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: buildName + "-token"},
				Key:                  "user",
				Optional:             new(true),
			},
		},
	}
}

// renderEnvDetectContainer runs the env-detect baked image. Output
// goes to stdout bracketed by KUSO_ENV_DETECT_BEGIN/END sentinels;
// the build poller parses that out of the pod logs.
func renderEnvDetectContainer(b *kube.KusoBuild) corev1.Container {
	image := pinnedImage(defaultEnvDetectImage + ":" + defaultEnvDetectTag)
	path := repoPath(b)

	// The script is unchanged from the chart — it's a self-contained
	// bash blob that runs ripgrep + jq from the baked image. We pass
	// the repo path via env so it's quote-isolated, defense-in-depth
	// over our server-side validateRepoPath.
	script := `set -e
SRC="/workspace/src/$REPO_PATH"
cd "$SRC"

FROM_DOTENV=""
for f in .env.example .env.template .env.sample .env.dist; do
  if [ -f "$f" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      case "$line" in
        \#*|"") continue ;;
      esac
      name="$(printf '%s' "${line%%=*}" | sed -E 's/^[[:space:]]*(export[[:space:]]+)?//; s/[[:space:]]+$//')"
      if echo "$name" | grep -qE '^[A-Z][A-Z0-9_]*$'; then
        FROM_DOTENV="${FROM_DOTENV}${name}\n"
      fi
    done < "$f"
    echo "env-detect: read $f"
  fi
done

GREP_GLOBS="-g !node_modules -g !vendor -g !.git -g !dist -g !build -g !.next -g !target -g !.venv -g !__pycache__"
{
  rg -oN --no-heading $GREP_GLOBS 'process\.env\.[A-Z][A-Z0-9_]*' 2>/dev/null | sed -E 's/.*process\.env\.([A-Z][A-Z0-9_]*).*/\1/'
  rg -oN --no-heading $GREP_GLOBS 'import\.meta\.env\.[A-Z][A-Z0-9_]*' 2>/dev/null | sed -E 's/.*import\.meta\.env\.([A-Z][A-Z0-9_]*).*/\1/'
  rg -oN --no-heading $GREP_GLOBS 'os\.getenv\(["A-Z_0-9]+' 2>/dev/null | grep -oE '[A-Z][A-Z0-9_]+'
  rg -oN --no-heading $GREP_GLOBS 'os\.environ\[' 2>/dev/null | grep -oE '[A-Z][A-Z0-9_]{2,}' | sort -u
  rg -oN --no-heading $GREP_GLOBS 'os\.Getenv\("[A-Z][A-Z0-9_]*"' 2>/dev/null | grep -oE '"[A-Z][A-Z0-9_]+"' | tr -d '"'
  rg -oN --no-heading $GREP_GLOBS 'ENV\[' 2>/dev/null | grep -oE '[A-Z][A-Z0-9_]{2,}' | sort -u
  rg -oN --no-heading $GREP_GLOBS 'System\.getenv\("[A-Z][A-Z0-9_]*"' 2>/dev/null | grep -oE '"[A-Z][A-Z0-9_]+"' | tr -d '"'
} > /tmp/grep-raw 2>/dev/null || true

RESERVED="PORT HOSTNAME HOME PATH USER PWD SHELL TERM LANG LC_ALL LC_CTYPE NODE_ENV NODE_OPTIONS NODE_VERSION NPM_CONFIG_LOGLEVEL DEBIAN_FRONTEND DEBUG CI VERCEL_ENV NEXT_RUNTIME RAILS_ENV"

{
  printf '%b' "$FROM_DOTENV"
  cat /tmp/grep-raw 2>/dev/null
} | sort -u | while read -r v; do
  [ -z "$v" ] && continue
  case " $RESERVED " in
    *" $v "*) continue ;;
  esac
  case "$v" in
    KUBERNETES_*) continue ;;
  esac
  echo "$v"
done > /tmp/detected.txt

mkdir -p /workspace/.kuso
jq -R -s -c 'split("\n") | map(select(length > 0))' < /tmp/detected.txt > /workspace/.kuso/detected-env.json

echo "KUSO_ENV_DETECT_BEGIN"
cat /workspace/.kuso/detected-env.json
echo
echo "KUSO_ENV_DETECT_END"
echo "env-detect: $(jq -r 'length' /workspace/.kuso/detected-env.json) candidate vars"
`

	return corev1.Container{
		Name:            "env-detect",
		Image:           image,
		SecurityContext: dropAllCapsNonRoot(1000, 1000),
		Command:         []string{"/bin/sh", "-c"},
		Args:            []string{script},
		Env: []corev1.EnvVar{
			{Name: "REPO_PATH", Value: path},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "workspace", MountPath: "/workspace"},
		},
	}
}

// renderNixpacksPlanContainer mirrors the chart's nixpacks-plan init.
// The script is preserved verbatim from the chart; we only template
// in the repo path via env. `nixpacks build --out .` only writes the
// plan and Dockerfile (the image carries no nix store), so it needs
// no cache volume.
func renderNixpacksPlanContainer(b *kube.KusoBuild) corev1.Container {
	image := pinnedImage(defaultNixpacksImage + ":" + defaultNixpacksVersion)
	path := repoPath(b)
	mounts := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
	}
	script := `set -e
SRC="/workspace/src/$REPO_PATH"
cd "$SRC"

# Runtime-only / kuso-managed keys that must never be injected into the
# build (NODE_ENV=production makes pnpm/npm skip devDeps → install fails).
# MUST mirror builds.reservedBuildEnvKeys (server) + the detect-script's
# RESERVED. Used by the KUSO_BUILDENV_KEYS guards below as defense-in-depth.
RESERVED="PORT HOSTNAME HOME PATH USER PWD SHELL TERM LANG LC_ALL LC_CTYPE NODE_ENV NODE_OPTIONS NODE_VERSION NPM_CONFIG_LOGLEVEL DEBIAN_FRONTEND DEBUG CI VERCEL_ENV NEXT_RUNTIME RAILS_ENV"

EXTRA_ENVS=""
add_env() {
  EXTRA_ENVS="${EXTRA_ENVS}${EXTRA_ENVS:+ }$1"
  echo "  + $1"
}

echo "detecting project toolchain hints"

if [ -f go.mod ]; then
  MOD_GO=$(awk '/^go [0-9]/ {print $2; exit}' go.mod)
  if [ -n "$MOD_GO" ]; then
    case "$MOD_GO" in
      *.*.*) add_env "GOTOOLCHAIN=go${MOD_GO}+auto" ;;
      *.*)   add_env "GOTOOLCHAIN=go${MOD_GO}.0+auto" ;;
    esac
  fi
  add_env "GOFLAGS=-mod=mod"
fi

if [ -f .nvmrc ]; then
  NODE_V=$(tr -d 'v[:space:]' < .nvmrc | head -c 16)
  [ -n "$NODE_V" ] && add_env "NODE_VERSION=${NODE_V}"
elif [ -f package.json ]; then
  NODE_V=$(grep -oE '"node"[[:space:]]*:[[:space:]]*"[^"]*"' package.json \
    | head -1 \
    | grep -oE '[0-9]+(\.[0-9]+)*' | head -1)
  [ -n "$NODE_V" ] && add_env "NODE_VERSION=${NODE_V}"
fi

if [ -f .python-version ]; then
  PY_V=$(head -1 .python-version | tr -d '[:space:]')
  [ -n "$PY_V" ] && add_env "PYTHON_VERSION=${PY_V}"
elif [ -f pyproject.toml ]; then
  PY_V=$(grep -oE 'requires-python[[:space:]]*=[[:space:]]*"[^"]*"' pyproject.toml \
    | grep -oE '[0-9]+\.[0-9]+(\.[0-9]+)?' | head -1)
  [ -n "$PY_V" ] && add_env "PYTHON_VERSION=${PY_V}"
fi

if [ -f .ruby-version ]; then
  RB_V=$(head -1 .ruby-version | tr -d '[:space:]')
  [ -n "$RB_V" ] && add_env "RUBY_VERSION=${RB_V}"
elif [ -f Gemfile ]; then
  RB_V=$(grep -oE "^[[:space:]]*ruby[[:space:]]*['\"][^'\"]*['\"]" Gemfile \
    | grep -oE '[0-9]+\.[0-9]+(\.[0-9]+)?' | head -1)
  [ -n "$RB_V" ] && add_env "RUBY_VERSION=${RB_V}"
fi

if [ -f .sdkmanrc ]; then
  JV=$(grep -oE 'java=[0-9]+(\.[0-9]+)*' .sdkmanrc | head -1 | cut -d= -f2)
  [ -n "$JV" ] && add_env "JDK_VERSION=${JV}"
fi

echo "running nixpacks build --out ."
# Accumulate the --env flags as POSITIONAL PARAMS (set --) rather than a
# space-joined string. A build-env VALUE containing spaces (e.g.
# RESEND_FROM="Name <addr>") would word-split out of an unquoted string and
# nixpacks would parse the trailing token as a stray argument (exit 2). With
# set -- / "$@", each --env KEY=VALUE stays exactly two argv tokens and the
# VALUE survives intact regardless of spaces/metachars.
set --
# Toolchain hints (EXTRA_ENVS) are kuso-generated KEY=VALUE pairs with no
# spaces, but route them through the same safe path for uniformity.
for env_pair in $EXTRA_ENVS; do
  set -- "$@" --env "$env_pair"
done
# Pass the service's build-time env to nixpacks two ways:
#  1. --env KEY=VALUE so the value is available to build commands, AND
#  2. for NIXPACKS_* keys, EXPORT the real var into nixpacks' own process
#     env — nixpacks reads NIXPACKS_NODE_VERSION/PYTHON_VERSION/etc. from
#     its environment to pick the toolchain at plan time; a --env flag
#     alone is not honored for toolchain selection in nixpacks v1.41.
for k in $KUSO_BUILDENV_KEYS; do
  # Defense-in-depth: never pass a runtime-only / kuso-managed key into the
  # build, even if one somehow reached spec.buildEnv (the server already
  # filters via builds.reservedBuildEnvKeys; keep the two in lockstep).
  # NODE_ENV=production here makes pnpm/npm skip devDeps and breaks installs.
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  kv="$(printenv "KUSO_BE_${k}")"
  set -- "$@" --env "${k}=${kv}"
  case "$k" in
    NIXPACKS_*) export "${k}=${kv}"; echo "  export ${k}" ;;
  esac
done
# BuildArgs: the explicit non-secret build-time value channel (KUSO_BA_<KEY>).
# Same --env forwarding + same RESERVED guard so a build-arg can't clobber a
# reserved KUSO_*/runtime-only var. Values are user-authored plain strings
# (never secretKeyRef-sourced), so baking them is intentional. Precedence:
# BuildArgs are appended AFTER buildEnv literals, so if a key exists in both,
# BuildArgs wins for nixpacks (last --env/ENV wins) — BuildArgs is the
# explicit build-arg channel, so it should override an incidental buildEnv
# collision.
for k in $KUSO_BUILDARG_KEYS; do
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  kv="$(printenv "KUSO_BA_${k}")"
  set -- "$@" --env "${k}=${kv}"
  case "$k" in
    NIXPACKS_*) export "${k}=${kv}"; echo "  export ${k}" ;;
  esac
done
nixpacks build . --out . "$@"
` + nixpacksEnvInjectScript + nixpacksSecretMountScript + nixpacksOSPatchScript

	env := []corev1.EnvVar{
		{Name: "REPO_PATH", Value: path},
	}
	// LITERAL build env only. Secret-sourced vars are deliberately absent
	// from this pod: everything handed to the nixpacks flow ends up as an
	// `ENV` line in the generated Dockerfile — a permanent, registry-
	// readable image layer — and the generated RUN steps can't opt into
	// buildkit secret mounts the way a user-authored Dockerfile can. A
	// build step that needs a secret at build time isn't supported under
	// nixpacks; runtime pods still get it via the deployment's envFrom.
	env = append(env, buildEnvContainerVars(b, false)...)
	// Credential-bearing literals reach the generated RUN steps as BuildKit
	// secret mounts (nixpacksSecretMountScript); the plan only needs names.
	if names := buildSecretLiteralKeyNames(b); names != "" {
		env = append(env, corev1.EnvVar{Name: "KUSO_BUILD_SECRET_KEYS", Value: names})
	}
	// BuildArgs are the EXPLICIT non-secret build-time value channel. They
	// bake into the generated Dockerfile as ENV lines just like literal
	// buildEnv — safe because BuildArgs values are user-authored plain
	// strings that can never be secretKeyRef-sourced (see
	// buildArgsContainerVars).
	env = append(env, buildArgsContainerVars(b)...)
	return corev1.Container{
		Name:            "nixpacks-plan",
		Image:           image,
		SecurityContext: dropAllCapsRootAllowed(),
		Command:         []string{"/bin/bash", "-c"},
		Args:            []string{script},
		Env:             env,
		VolumeMounts:    mounts,
	}
}

// nixpacksEnvInjectScript inserts ENV lines after the first FROM of the
// generated .nixpacks/Dockerfile. It is a separate const so tests can run it.
//
// Toolchain hints (EXTRA_ENVS) come first, then literal buildEnv
// (KUSO_BE_<KEY>), then BuildArgs (KUSO_BA_<KEY>), so on a key collision the
// BuildArgs line is the later one and wins (matching the --env precedence).
// KUSO_BUILDENV_KEYS carries LITERAL vars only: these ENV lines are permanent
// image layers, so secret-sourced vars are never present here (see
// buildEnvSecretContainerVars). BuildArgs are user-authored plain strings
// (see buildArgsContainerVars), so baking them is the intent.
//
// awk reads each value from ENVIRON (never -v, which interprets backslash
// escapes) and emits ENV KEY="..." with \, " and $ escaped: the characters a
// Dockerfile double-quoted word treats specially. A value with a newline or CR
// can't be written on one Dockerfile line, so its ENV line is skipped with a
// warning; the build commands still see it through nixpacks --env.
const nixpacksEnvInjectScript = `
KUSO_ENV_SPEC=""
for env_pair in $EXTRA_ENVS; do
  k="${env_pair%%=*}"; v="${env_pair#*=}"
  export "KUSO_XE_${k}=${v}"
  KUSO_ENV_SPEC="${KUSO_ENV_SPEC} ${k}=KUSO_XE_${k}"
done
for k in $KUSO_BUILDENV_KEYS; do
  # Same RESERVED guard as the --env loop (defense-in-depth).
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  KUSO_ENV_SPEC="${KUSO_ENV_SPEC} ${k}=KUSO_BE_${k}"
done
for k in $KUSO_BUILDARG_KEYS; do
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  KUSO_ENV_SPEC="${KUSO_ENV_SPEC} ${k}=KUSO_BA_${k}"
done
if [ -n "$KUSO_ENV_SPEC" ]; then
  export KUSO_ENV_SPEC
  awk '
    function esc(s,    out, i, c) {
      out = ""
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c == "\\" || c == "\"" || c == "$") out = out "\\"
        out = out c
      }
      return out
    }
    BEGIN { n = split(ENVIRON["KUSO_ENV_SPEC"], spec, " ") }
    /^FROM / && !inserted {
      print
      for (i = 1; i <= n; i++) {
        eq = index(spec[i], "=")
        k = substr(spec[i], 1, eq - 1)
        v = ENVIRON[substr(spec[i], eq + 1)]
        if (v ~ /[\n\r]/) {
          printf "  ! ENV %s: value contains a newline, so kuso adds no ENV line for it. Build commands still get it via --env, and nixpacks may still write it into the image through its own ARG/ENV lines\n", k > "/dev/stderr"
          continue
        }
        printf "ENV %s=\"%s\"\n", k, esc(v)
      }
      inserted = 1
      next
    }
    { print }
  ' .nixpacks/Dockerfile > .nixpacks/Dockerfile.patched
  mv .nixpacks/Dockerfile.patched .nixpacks/Dockerfile
fi

# Print FROM + injected ENV KEYS only — never values (build-time env may
# carry secrets, and build logs are user-visible).
echo "--- Dockerfile FROM + injected ENV keys ---"
grep -E '^FROM ' .nixpacks/Dockerfile | head -3
grep -E '^ENV ' .nixpacks/Dockerfile | sed -E 's/^ENV[[:space:]]+([A-Za-z_][A-Za-z0-9_]*).*/ENV \1/' | head -80
`

// nixpacksSecretMountScript gives every RUN of the generated Dockerfile a
// BuildKit secret mount per KUSO_BUILD_SECRET_KEYS entry, exposed to the
// command as an env var of the same name. Those keys were kept out of
// nixpacks --env and the ENV injection above, so the value exists only while
// each RUN executes and never in a layer, ENV line or build-arg history.
// Missing secrets are fine: secret mounts default to required=false. Runs
// before the OS-patch RUN is inserted so that line stays mount-free.
const nixpacksSecretMountScript = `
if [ -n "${KUSO_BUILD_SECRET_KEYS:-}" ]; then
  KUSO_SECRET_MOUNTS=""
  for k in $KUSO_BUILD_SECRET_KEYS; do
    case "$k" in ''|[0-9]*|*[!A-Za-z0-9_]*) continue ;; esac
    case " $RESERVED " in *" $k "*) continue ;; esac
    KUSO_SECRET_MOUNTS="${KUSO_SECRET_MOUNTS}--mount=type=secret,id=${k},env=${k} "
  done
  export KUSO_SECRET_MOUNTS
  awk '
    /^RUN / { sub(/^RUN /, "RUN " ENVIRON["KUSO_SECRET_MOUNTS"]) }
    { print }
  ' .nixpacks/Dockerfile > .nixpacks/Dockerfile.patched
  mv .nixpacks/Dockerfile.patched .nixpacks/Dockerfile
  echo "--- build secrets mounted into RUN steps (not baked): ${KUSO_BUILD_SECRET_KEYS} ---"
fi
`

// nixpacksOSPatchScript inserts a RUN right after the first FROM of the
// generated .nixpacks/Dockerfile that applies the distro's pending updates.
// nixpacks is in maintenance mode and its Ubuntu base image is frozen, so
// without this every nixpacks image ships whatever sudo/openssl/git were
// current when that base was cut.
//
// The ISO week is part of the RUN line, so it is the layer's cache key: the
// upgrade layer (and the layers after it) is rebuilt once a week instead of on
// every build or never. Running before the injected ENV lines keeps a
// build-env change from re-running it. A failed upgrade (mirror outage) logs a
// warning and keeps the base image's packages rather than failing the deploy.
const nixpacksOSPatchScript = `
KUSO_OS_PATCH_WEEK="$(date -u +%G-W%V)"
export KUSO_OS_PATCH_LINE="RUN if command -v apt-get >/dev/null 2>&1; then echo 'kuso: applying OS security updates (${KUSO_OS_PATCH_WEEK})' && apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y -qq -o Dpkg::Options::=--force-confold && apt-get clean && rm -rf /var/lib/apt/lists/* || echo 'kuso: WARNING: OS package upgrade failed; keeping the base image packages'; fi"
awk '
  /^FROM / && !inserted { print; print ENVIRON["KUSO_OS_PATCH_LINE"]; inserted = 1; next }
  { print }
' .nixpacks/Dockerfile > .nixpacks/Dockerfile.patched
mv .nixpacks/Dockerfile.patched .nixpacks/Dockerfile
echo "--- OS security updates: on (cache week ${KUSO_OS_PATCH_WEEK}) ---"
`

// envKeyRE is the POSIX env-var identifier. buildEnv keys are interpolated
// into both a shell var name (KUSO_BE_<key>) and an `ENV <key>` Dockerfile
// line, so a non-identifier key would be a shell-injection / malformed-ENV
// vector. The server already validates keys (builds.buildEnvFromVars), but we
// re-validate here as defense-in-depth at the render boundary.
var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildEnvContainerVars turns b.Spec.BuildEnv's LITERAL entries into
// container env vars: KUSO_BUILDENV_KEYS (space-separated key list) + one
// KUSO_BE_<KEY> per entry. Values flow as kubelet-managed env (no shell
// escaping needed). Keys failing the identifier check are dropped.
//
// SECURITY: kuso-secret-ref:// values are EXCLUDED here — everything in
// KUSO_BUILDENV_KEYS ends up persisted in the published image (build-arg
// values are recoverable from the image config/history; nixpacks bakes ENV
// lines), so secret-sourced vars must only ever travel through
// buildEnvSecretContainerVars. A prefix-carrying value that fails to parse
// is dropped entirely, never demoted to a literal.
//
// keepBuildSecrets: credential-bearing literals (builds.IsBuildSecretLiteral,
// e.g. a DATABASE_URL with a password) stay in the list only for the static
// plan, whose build command runs in a throwaway pod and publishes files, not
// ENV. Every other caller routes them through buildEnvSecretContainerVars.
func buildEnvContainerVars(b *kube.KusoBuild, keepBuildSecrets bool) []corev1.EnvVar {
	if b == nil || len(b.Spec.BuildEnv) == 0 {
		return nil
	}
	var out []corev1.EnvVar
	var keys []string
	for _, k := range sortedBuildEnvKeys(b) {
		v := b.Spec.BuildEnv[k]
		if builds.IsBuildEnvSecretRef(v) {
			continue
		}
		// Defense-in-depth: the server drops credential-looking literals when
		// it stamps spec.buildEnv, but a CR written before that guard existed
		// (or by hand) can still carry one. Re-check at the render boundary —
		// this is the last point before the value becomes an image layer.
		if builds.IsSensitiveBuildEnvKey(k) {
			continue
		}
		if !keepBuildSecrets && builds.IsBuildSecretLiteral(k, v) {
			continue
		}
		keys = append(keys, k)
		out = append(out, corev1.EnvVar{Name: "KUSO_BE_" + k, Value: v})
	}
	if len(keys) == 0 {
		return nil
	}
	out = append(out, corev1.EnvVar{Name: "KUSO_BUILDENV_KEYS", Value: strings.Join(keys, " ")})
	return out
}

// buildArgsContainerVars turns b.Spec.BuildArgs into container env vars:
// KUSO_BUILDARG_KEYS (space-separated key list) + one KUSO_BA_<KEY> per entry.
// This is the EXPLICIT, non-secret build-time value channel — distinct from
// BuildEnv (the service's runtime env, filtered for build). BuildArgs is a
// plain map[string]string of values the user authored directly in the service
// spec; it CANNOT carry a secretKeyRef by construction (the API never writes a
// valueFrom into it), so its values are always safe to persist into the image
// as build-args / baked ENV — which is the whole point.
//
// SECURITY (belt-and-suspenders): even though BuildArgs is a plain map, we
// still defensively drop any value that builds.IsBuildEnvSecretRef reports
// true. Nothing routes a kuso-secret-ref:// through BuildArgs today, but if a
// future codepath ever did, that value would otherwise persist in the pushed
// image's config/history (build-arg) or as a permanent ENV layer (nixpacks) —
// exactly the leak the BuildEnv split closes. The guard keeps the two channels
// impossible to cross accidentally: a ref-shaped value here is dropped, never
// emitted as a literal build-arg.
//
// Keys are validated with envKeyRE (non-identifiers dropped, defense-in-depth
// at the render boundary — the server also validates on write) and sorted for
// deterministic output.
func buildArgsContainerVars(b *kube.KusoBuild) []corev1.EnvVar {
	if b == nil {
		return nil
	}
	args := buildArgsWithPublicEnv(b)
	if len(args) == 0 {
		return nil
	}
	var out []corev1.EnvVar
	var keys []string
	for _, k := range sortedBuildArgsKeys(args) {
		v := args[k]
		// Defensive: a plain BuildArgs value can't be a secret ref by
		// construction, but drop one if it ever is (see doc above).
		if builds.IsBuildEnvSecretRef(v) {
			continue
		}
		keys = append(keys, k)
		out = append(out, corev1.EnvVar{Name: "KUSO_BA_" + k, Value: v})
	}
	if len(keys) == 0 {
		return nil
	}
	out = append(out, corev1.EnvVar{Name: "KUSO_BUILDARG_KEYS", Value: strings.Join(keys, " ")})
	return out
}

// buildArgsWithPublicEnv is BuildArgs plus one KEY=__KUSO_RUNTIME_KEY__ entry
// per PublicEnv name. The sentinel overrides a BuildArgs value for the same
// key: the image entrypoint swaps in the per-environment value at start, so baking
// a fixed value would defeat publicEnv. Riding the BuildArgs channel also puts
// the sentinel after the literal buildEnv copy of the key, which is usually
// the real runtime value.
func buildArgsWithPublicEnv(b *kube.KusoBuild) map[string]string {
	if len(b.Spec.PublicEnv) == 0 {
		return b.Spec.BuildArgs
	}
	out := make(map[string]string, len(b.Spec.BuildArgs)+len(b.Spec.PublicEnv))
	for k, v := range b.Spec.BuildArgs {
		out[k] = v
	}
	for _, k := range b.Spec.PublicEnv {
		out[k] = "__KUSO_RUNTIME_" + k + "__"
	}
	return out
}

// sortedBuildArgsKeys returns the identifier-valid BuildArgs keys in stable
// order. Mirrors sortedBuildEnvKeys — the identifier check is defense-in-depth
// at the render boundary (keys are interpolated into KUSO_BA_<key> shell var
// names and Dockerfile ENV lines / build-arg flags); the server validates on
// write via validateBuildArgs.
func sortedBuildArgsKeys(args map[string]string) []string {
	names := make([]string, 0, len(args))
	for k := range args {
		if envKeyRE.MatchString(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

// buildEnvSecretContainerVars turns b.Spec.BuildEnv's kuso-secret-ref://
// entries into secretKeyRef env mounts (KUSO_BE_<KEY>, value resolved by the
// kubelet at pod start — plaintext never touches the CR or the rendered Job)
// plus the KUSO_BUILDENV_SECRET_KEYS list the buildkit script forwards as
// `--secret id=<KEY>,env=KUSO_BE_<KEY>`. Malformed refs are dropped.
//
// Credential-bearing literals (builds.IsBuildSecretLiteral) join the same
// list with a plain value: the value is already on the KusoBuild CR, and the
// point is only to keep it out of build-args and ENV layers. includeRefs
// false (nixpacks) emits those literals alone.
func buildEnvSecretContainerVars(b *kube.KusoBuild, includeRefs bool) []corev1.EnvVar {
	if b == nil || len(b.Spec.BuildEnv) == 0 {
		return nil
	}
	var out []corev1.EnvVar
	var keys []string
	for _, k := range sortedBuildEnvKeys(b) {
		v := b.Spec.BuildEnv[k]
		if !builds.IsBuildEnvSecretRef(v) && !builds.IsSensitiveBuildEnvKey(k) && builds.IsBuildSecretLiteral(k, v) {
			keys = append(keys, k)
			out = append(out, corev1.EnvVar{Name: "KUSO_BE_" + k, Value: v})
			continue
		}
		if !includeRefs {
			continue
		}
		secret, key, ok := builds.ParseBuildEnvSecretRef(v)
		if !ok {
			continue
		}
		keys = append(keys, k)
		out = append(out, corev1.EnvVar{
			Name: "KUSO_BE_" + k,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secret},
					Key:                  key,
					// Optional: a secret deleted between trigger and Job
					// start (builds can queue) degrades to "var omitted" —
					// same as the trigger-time omit-on-unresolvable rule —
					// instead of wedging the pod in CreateContainerConfigError.
					Optional: ptrTrue(),
				},
			},
		})
	}
	if len(keys) == 0 {
		return nil
	}
	out = append(out, corev1.EnvVar{Name: "KUSO_BUILDENV_SECRET_KEYS", Value: strings.Join(keys, " ")})
	return out
}

// secretOnlyKeyNames lists the BuildKit-secret keys that are NOT also
// passed as build-args: the ones a Dockerfile `ARG <KEY>` now sees empty.
func secretOnlyKeyNames(envs []corev1.EnvVar) string {
	var secret, args []string
	for _, e := range envs {
		switch e.Name {
		case "KUSO_BUILDENV_SECRET_KEYS":
			secret = strings.Fields(e.Value)
		case "KUSO_BUILDENV_KEYS":
			args = strings.Fields(e.Value)
		}
	}
	var out []string
	for _, k := range secret {
		if !slices.Contains(args, k) {
			out = append(out, k)
		}
	}
	return strings.Join(out, " ")
}

// dedupeEnvByName keeps the first entry per name: a legacy build-arg
// literal and its BuildKit-secret twin both emit KUSO_BE_<KEY> with the
// same value.
func dedupeEnvByName(in []corev1.EnvVar) []corev1.EnvVar {
	seen := make(map[string]bool, len(in))
	out := in[:0]
	for _, e := range in {
		if seen[e.Name] {
			continue
		}
		seen[e.Name] = true
		out = append(out, e)
	}
	return out
}

// buildSecretLiteralKeyNames returns the space-joined, sorted names of
// credential-bearing literal buildEnv keys (see builds.IsBuildSecretLiteral).
func buildSecretLiteralKeyNames(b *kube.KusoBuild) string {
	if b == nil {
		return ""
	}
	var keys []string
	for _, k := range sortedBuildEnvKeys(b) {
		v := b.Spec.BuildEnv[k]
		if !builds.IsBuildEnvSecretRef(v) && !builds.IsSensitiveBuildEnvKey(k) && builds.IsBuildSecretLiteral(k, v) {
			keys = append(keys, k)
		}
	}
	return strings.Join(keys, " ")
}

// buildEnvWithheldKeyNames returns the space-joined NAMES of secret-sourced
// buildEnv keys (sorted; never values, never the refs themselves). Used to
// surface a WARNING in the build log for strategies that withhold secrets
// from the pod entirely (nixpacks/static) — the withholding itself is
// correct (see buildEnvSecretContainerVars), but silently building without
// a var the user configured is a debugging trap without the signal.
func buildEnvWithheldKeyNames(b *kube.KusoBuild) string {
	if b == nil || len(b.Spec.BuildEnv) == 0 {
		return ""
	}
	var keys []string
	for _, k := range sortedBuildEnvKeys(b) {
		if builds.IsBuildEnvSecretRef(b.Spec.BuildEnv[k]) {
			keys = append(keys, k)
		}
	}
	return strings.Join(keys, " ")
}

// sortedBuildEnvKeys returns the identifier-valid buildEnv keys in stable
// order (deterministic rendering; tests). The identifier check is
// defense-in-depth at the render boundary — keys are interpolated into shell
// var names and Dockerfile ENV lines (server already validates via
// builds.buildEnvFromVars).
func sortedBuildEnvKeys(b *kube.KusoBuild) []string {
	names := make([]string, 0, len(b.Spec.BuildEnv))
	for k := range b.Spec.BuildEnv {
		if envKeyRE.MatchString(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

// staticServerDockerfile makes the stock nginx image serve the way a kuso
// env runs it: as an ordinary user, every capability dropped, on $PORT. The
// image's entrypoint renders the template at start, so a new port needs no
// rebuild. The writable directories take any uid. The server block has its
// own file name so that a conf.d/default.conf or nginx.conf mounted by the
// service still applies.
const staticServerDockerfile = `ENV PORT=8080 NGINX_ENVSUBST_FILTER=^PORT$
COPY <<'KUSO_CONF' /etc/nginx/templates/kuso.conf.template
server {
    listen ${PORT};
    root /usr/share/nginx/html;
    index index.html index.htm;
    # The proxy in front listens on another port.
    absolute_redirect off;
    error_page 500 502 503 504 /50x.html;
}
KUSO_CONF
COPY --chmod=755 <<'KUSO_IPV6' /docker-entrypoint.d/30-kuso-ipv6.sh
#!/bin/sh
[ ! -f /proc/net/if_inet6 ] || sed -i "s/listen $PORT;/& listen [::]:$PORT;/" /etc/nginx/conf.d/kuso.conf
KUSO_IPV6
RUN rm /etc/nginx/conf.d/default.conf && chmod 1777 /etc/nginx/conf.d /run /var/cache/nginx
USER 101
`

// renderStaticPlanContainer runs the optional buildCmd in a builder
// sandbox + synthesises a tiny nginx Dockerfile. The static spec is
// optional; defaults apply when nil. buildCmd is a free-form user
// shell, kept as-is (the user owns their own build container).
func renderStaticPlanContainer(b *kube.KusoBuild) corev1.Container {
	builder := defaultStaticBuilderImage
	runtime := defaultStaticRuntimeImage
	buildCmd := ""
	outputDir := "."
	if b != nil && b.Spec.Static != nil {
		if b.Spec.Static.BuilderImage != "" {
			builder = b.Spec.Static.BuilderImage
		}
		if b.Spec.Static.RuntimeImage != "" {
			runtime = b.Spec.Static.RuntimeImage
		}
		buildCmd = b.Spec.Static.BuildCmd
		if b.Spec.Static.OutputDir != "" {
			outputDir = b.Spec.Static.OutputDir
		}
	}

	// We pass buildCmd via env to avoid shell-injection via templated
	// substitution. The user is supposed to set it to a build command;
	// running it via `sh -c "$BUILD_CMD"` evaluates one shell context
	// regardless of the value's content.
	build := `set -e
# Same RESERVED list as the nixpacks plan: runtime-only keys never steer
# the build (NODE_ENV=production makes npm/pnpm skip devDeps).
RESERVED="PORT HOSTNAME HOME PATH USER PWD SHELL TERM LANG LC_ALL LC_CTYPE NODE_ENV NODE_OPTIONS NODE_VERSION NPM_CONFIG_LOGLEVEL DEBIAN_FRONTEND DEBUG CI VERCEL_ENV NEXT_RUNTIME RAILS_ENV"
# Literal buildEnv first, then BuildArgs, so BuildArgs wins on a collision.
# Keys are identifier-checked at render time; the case guard re-checks
# before eval. The eval'd text only names the source var, so the value
# itself is never re-parsed by the shell.
for src in BE BA; do
  if [ "$src" = BE ]; then keys="$KUSO_BUILDENV_KEYS"; else keys="$KUSO_BUILDARG_KEYS"; fi
  for k in $keys; do
    case "$k" in ''|[0-9]*|*[!A-Za-z0-9_]*) continue ;; esac
    case " $RESERVED " in *" $k "*) continue ;; esac
    eval "export $k=\"\${KUSO_${src}_$k}\""
    echo "  build env: $k"
  done
done
if [ -n "$BUILD_CMD" ]; then
  echo "running build: $BUILD_CMD"
  sh -c "$BUILD_CMD"
else
  echo "no buildCmd configured; using existing files in $OUTPUT_DIR"
fi
if [ ! -d "$OUTPUT_DIR" ]; then
  echo "ERROR: outputDir $OUTPUT_DIR does not exist after build"
  exit 1
fi
if [ -z "$(ls -A "$OUTPUT_DIR")" ]; then
  echo "ERROR: outputDir $OUTPUT_DIR is empty"
  exit 1
fi
# buildkit reads this file in place of the repo's .dockerignore. It keeps
# the repo's patterns except those matching OUTPUT_DIR or a folder above it
# (dist, **/dist, dist*, *): repos often ignore their own build output, which
# is exactly what the COPY ships. Patterns for files inside it still count.
{
  if [ -f .dockerignore ]; then
    awk -v out="$OUTPUT_DIR" '
      function norm(p) { sub(/^[ \t]+/, "", p); sub(/[ \t\r]+$/, "", p); sub(/^\.?\//, "", p); sub(/\/(\*\*?)?$/, "", p); return p }
      function regex(p,   i, c, r) {
        r = "^"
        for (i = 1; i <= length(p); i++) {
          c = substr(p, i, 1)
          if (substr(p, i, 3) == "**/") { r = r "(.*/)?"; i += 2 }
          else if (substr(p, i, 2) == "**") { r = r ".*"; i++ }
          else if (c == "*") r = r "[^/]*"
          else if (c == "?") r = r "[^/]"
          else if (index(".+(){}|$", c)) r = r "[" c "]"
          else if (c == "^") r = r "\\^"
          else r = r c
        }
        return r "$"
      }
      function covers(p,   i, r) {
        if (p == "" || p ~ /^[!#]/) return 0
        r = regex(p)
        for (i = 1; i <= length(out); i++) if (substr(out, i + 1, 1) ~ /^\/?$/ && substr(out, 1, i) ~ r) return 1
        return 0
      }
      BEGIN { out = norm(out) }
      { if (out != "." && covers(norm($0))) next; print }
    ' .dockerignore
  fi
  printf '.git\n'
} > .kuso-static.Dockerfile.dockerignore
cat > .kuso-static.Dockerfile <<EOF
FROM $RUNTIME_IMAGE
COPY $OUTPUT_DIR /usr/share/nginx/html
EOF
if [ -n "$KUSO_NGINX" ]; then
  cat >> .kuso-static.Dockerfile <<'EOF'
` + staticServerDockerfile + `EOF
fi
echo "--- generated Dockerfile ---"
cat .kuso-static.Dockerfile
`

	mounts := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
	}
	if hasCache(b) {
		mounts = append(mounts, corev1.VolumeMount{
			Name: "cache", MountPath: "/root/.npm", SubPath: "deps/npm",
		})
	}

	env := []corev1.EnvVar{
		{Name: "BUILD_CMD", Value: buildCmd},
		{Name: "OUTPUT_DIR", Value: outputDir},
		{Name: "RUNTIME_IMAGE", Value: pinnedImage(runtime)},
	}
	// Another image is the user's own server and runs as it is.
	if runtime == defaultStaticRuntimeImage {
		env = append(env, corev1.EnvVar{Name: "KUSO_NGINX", Value: "1"})
	}
	// Literal buildEnv + BuildArgs only, as for nixpacks: the build output is
	// published as files in the image, and a bundler inlines whatever it reads
	// (VITE_*, NEXT_PUBLIC_*), so secret-sourced vars stay out of this pod.
	env = append(env, buildEnvContainerVars(b, true)...)
	env = append(env, buildArgsContainerVars(b)...)

	return corev1.Container{
		Name:            "static-plan",
		Image:           pinnedImage(builder),
		SecurityContext: dropAllCapsRootAllowed(),
		WorkingDir:      "/workspace/src/" + repoPath(b),
		Command:         []string{"/bin/sh", "-c"},
		Args:            []string{build},
		Env:             env,
		VolumeMounts:    mounts,
	}
}

// renderBuildpacksContainer is the CNB lifecycle creator. Runs as
// 1000:1000 (lifecycle contract). The controller currently refuses
// buildpacks builds (buildpacksUnsupportedMessage), so this only renders
// in tests.
//
// It deliberately carries no registry credential and no clone token
// (OPS-2): creator runs buildpack and app dependency scripts as its own
// children, and those can read the creator's environment through
// /proc/1/environ. The clone already happened in the clone init
// container. Re-enabling buildpacks therefore needs the phased lifecycle:
// analyze/restore/export in the default lifecycle image with
// CNB_REGISTRY_AUTH, detect/build in the builder image without it.
func renderBuildpacksContainer(buildName string, b *kube.KusoBuild, res corev1.ResourceRequirements) corev1.Container {
	lifecycle := defaultBuildpacksImage
	builder := defaultBuildpacksBuilder
	if b != nil && b.Spec.Buildpacks != nil {
		if b.Spec.Buildpacks.LifecycleImage != "" {
			lifecycle = b.Spec.Buildpacks.LifecycleImage
		}
		if b.Spec.Buildpacks.BuilderImage != "" {
			builder = b.Spec.Buildpacks.BuilderImage
		}
	}
	imageRef := fmt.Sprintf("%s:%s", b.Spec.Image.Repository, b.Spec.Image.Tag)
	envs := []corev1.EnvVar{
		{Name: "CNB_BUILDER_IMAGE", Value: builder},
	}
	return corev1.Container{
		Name:            "buildpacks",
		Image:           pinnedImage(lifecycle),
		SecurityContext: dropAllCapsNonRoot(1000, 1000),
		Command: []string{
			"/cnb/lifecycle/creator",
			"-app=/workspace/src/" + repoPath(b),
			"-log-level=info",
			"-no-color",
			"-skip-restore",
			imageRef,
		},
		Env: envs,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "workspace", MountPath: "/workspace"},
			{Name: "layers", MountPath: "/layers"},
			{Name: "cnb-cache", MountPath: "/cache"},
		},
		Resources: res,
	}
}

// cacheExport is "0" for preview builds: they import the service's registry
// cache but must not export to it (ISO-8).
func cacheExport(b *kube.KusoBuild) string {
	if b.Annotations[builds.AnnPreviewEnv] != "" {
		return "0"
	}
	return "1"
}

// cacheMountNamespace scopes the Dockerfile frontend's RUN cache mounts
// (BUILDKIT_CACHE_MOUNT_NS) to the service, and to the preview env for
// preview builds, so PR code can't seed a cache production later reads
// (ISO-7, OPS-4). A frontend that would ignore it isn't used: the script
// picks the frontend, and the daemon allows only Docker's own. Hashed, so
// no choice of names joins into another scope's string and any length fits.
func cacheMountNamespace(b *kube.KusoBuild) string {
	sum := sha256.Sum256([]byte(b.Spec.Project + "\x00" + b.Spec.Service + "\x00" + b.Annotations[builds.AnnPreviewEnv]))
	return "kuso-" + hex.EncodeToString(sum[:16])
}

// secretMountScope names where this build's secrets come from. BuildKit
// caches a RUN by the ids of the secrets it mounts, not their values, and
// the daemon is shared by projects, environments and previews, so a RUN
// --mount=type=secret of another scope (same base, same command) would be
// served from the cache with the output its secret produced (ISO-1).
// secretScopeScript adds a mount of this id to every such RUN. Builds whose
// secrets come from the same env share it; no value is part of it.
func secretMountScope(b *kube.KusoBuild) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n", cacheMountNamespace(b), b.Annotations[builds.AnnTargetEnv], b.Spec.Branch)
	for _, k := range sortedBuildEnvKeys(b) {
		v := b.Spec.BuildEnv[k]
		if !builds.IsBuildEnvSecretRef(v) {
			v = "literal"
		}
		fmt.Fprintf(h, "%s=%s\n", k, v)
	}
	return "kuso-scope-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// secretScopeScript writes a copy of the Dockerfile in which every RUN that
// mounts a secret also mounts KUSO_SECRET_SCOPE (an optional secret nobody
// provides), which puts the scope into that step's cache key. Heredoc
// bodies are skipped. A RUN it doesn't recognise keeps its own mounts and
// builds as before. Sets DFDIR/DFNAME for buildctl.
const secretScopeScript = `
DFDIR="$CTX"
DFNAME="$DF"
if [ -n "${KUSO_SECRET_SCOPE:-}" ] && [ -f "$CTX/$DF" ] && grep -qi 'type=secret' "$CTX/$DF"; then
  mkdir -p /tmp/kuso-df
  if awk -v m="--mount=type=secret,id=${KUSO_SECRET_SCOPE},required=false,target=/run/secrets/${KUSO_SECRET_SCOPE}" '
    function flush(   i, t) {
      t = ""
      for (i = 1; i <= n; i++) t = t "\n" buf[i]
      if (tolower(t) ~ /type=secret/ && match(buf[1], /^[ \t]*[Rr][Uu][Nn]/)) {
        buf[1] = substr(buf[1], 1, RLENGTH) " " m substr(buf[1], RLENGTH + 1)
      }
      for (i = 1; i <= n; i++) print buf[i]
      hd = heredoc(t)
      n = 0; inrun = 0
    }
    # Only a word of its own opens one: not the << of $((1<<N)).
    function heredoc(s) {
      if (!match(s, /[ \t\n][0-9]*<<-?["'"'"']?[A-Za-z_][A-Za-z0-9_]*/)) return ""
      s = substr(s, RSTART, RLENGTH)
      sub(/^[ \t\n][0-9]*<<-?["'"'"']?/, "", s)
      return s
    }
    function continued(s) {
      sub(/[ \t]+$/, "", s)
      return substr(s, length(s), 1) == esc
    }
    BEGIN { esc = "\\"; hd = ""; n = 0; inrun = 0; top = 1 }
    {
      if (top && $0 ~ /^#[ \t]*[Ee][Ss][Cc][Aa][Pp][Ee][ \t]*=[ \t]*` + "`" + `/) esc = "` + "`" + `"
      if ($0 !~ /^#/) top = 0
      if (hd != "") {
        print
        line = $0; sub(/^[ \t]+/, "", line)
        if (line == hd) hd = ""
        next
      }
      if (inrun) {
        buf[++n] = $0
        if ($0 ~ /^[ \t]*#/ || $0 ~ /^[ \t]*$/ || continued($0)) next
        flush(); next
      }
      if ($0 ~ /^[ \t]*[Rr][Uu][Nn]([ \t]|$)/) {
        buf[++n] = $0; inrun = 1
        if (continued($0)) next
        flush(); next
      }
      print
      if (tolower($0) ~ /^[ \t]*(add|copy|onbuild)[ \t]/) hd = heredoc($0)
    }
    END { if (n) flush() }
  ' "$CTX/$DF" > /tmp/kuso-df/Dockerfile && [ -s /tmp/kuso-df/Dockerfile ]; then
    if [ -f "$CTX/$DF.dockerignore" ]; then
      cp "$CTX/$DF.dockerignore" /tmp/kuso-df/Dockerfile.dockerignore
    fi
    DFDIR=/tmp/kuso-df
    DFNAME=Dockerfile
  else
    echo "WARNING: could not scope this build's secret mounts; RUN steps that mount a secret may reuse another environment's cache"
  fi
fi
`

// renderBuildkitContainer is the buildkit thin-client. Talks to the
// project's kuso-buildkitd daemon (buildkitHost) over TCP. The actual build
// happens in the daemon; this container just uploads the workspace
// context and streams progress back.
func renderBuildkitContainer(b *kube.KusoBuild, strategy string, res corev1.ResourceRequirements, buildkitHost string) corev1.Container {
	path := repoPath(b)
	// dockerfile strategy honors the per-service override (monorepo
	// services building from e.g. "Dockerfile.dev"); nixpacks/static use
	// their generated Dockerfiles. Mirrors the helm-chart renderer, which
	// resolves `.Values.dockerfile | default "Dockerfile"`.
	dockerfile := "Dockerfile"
	switch strategy {
	case "nixpacks":
		dockerfile = ".nixpacks/Dockerfile"
	case "static":
		dockerfile = ".kuso-static.Dockerfile"
	default:
		if df := strings.TrimSpace(b.Spec.Dockerfile); df != "" {
			dockerfile = df
		}
	}
	image := fmt.Sprintf("%s:%s", b.Spec.Image.Repository, b.Spec.Image.Tag)
	cacheRepo := b.Spec.Image.Repository
	if b.Spec.Registry != nil && strings.TrimSpace(b.Spec.Registry.CacheRepo) != "" {
		cacheRepo = strings.TrimSpace(b.Spec.Registry.CacheRepo)
	}
	cache := fmt.Sprintf("%s:buildcache", cacheRepo)

	// DRY_RUN=1 flips buildkit to a parse + compile mode that doesn't
	// push to the registry and doesn't update the cache. The build
	// pod still goes through the full Dockerfile evaluation — base
	// image pull, every COPY/RUN/etc — so a broken stage surfaces
	// the same error as a real build. The poller checks spec.dryRun
	// on terminal transition and skips env promotion.
	script := `CTX="/workspace/src/$REPO_PATH"
DF=$DOCKERFILE
IMAGE=$IMAGE_REF
CACHE=$CACHE_REF
BUILDKIT_HOST=$BUILDKIT_ADDR
INSECURE=${REGISTRY_INSECURE:-true}
` + contextCheckScript + foreignImageCheckScript + `
# Runtime-only / kuso-managed keys never passed to the build (NODE_ENV=
# production makes the install skip devDeps). Mirrors builds.reservedBuildEnvKeys.
RESERVED="PORT HOSTNAME HOME PATH USER PWD SHELL TERM LANG LC_ALL LC_CTYPE NODE_ENV NODE_OPTIONS NODE_VERSION NPM_CONFIG_LOGLEVEL DEBIAN_FRONTEND DEBUG CI VERCEL_ENV NEXT_RUNTIME RAILS_ENV"

# Loud, up-front signal that secret-sourced build env no longer flows as
# build-args / baked ENV (the security fix that stops credentials persisting
# in registry-readable image layers). Without this, a Dockerfile still using
# 'ARG DATABASE_URL' builds "successfully" with an empty value and nothing in
# the log points at the cause. Key NAMES only — never values.
if [ -n "${KUSO_BUILDENV_NOARG_SECRET_KEYS:-}" ]; then
  echo "WARNING: secret-sourced build env vars are no longer passed as build-args: ${KUSO_BUILDENV_NOARG_SECRET_KEYS}"
  echo "WARNING: a Dockerfile 'ARG <KEY>' for any of these keys now receives an EMPTY value."
  echo "WARNING: migrate to a BuildKit secret mount instead: RUN --mount=type=secret,id=<KEY> ... (value readable at /run/secrets/<KEY> for that RUN only)."
fi
if [ -n "${KUSO_BUILDENV_LEGACY_ARG_KEYS:-}" ]; then
  echo "WARNING: these build env values carry credentials and are still passed as build-args, which buildkit records in the pushed image's history: ${KUSO_BUILDENV_LEGACY_ARG_KEYS}"
  echo "WARNING: read them with RUN --mount=type=secret,id=<KEY>,env=<KEY> (already offered), then run: kuso service set <project> <service> --strict-build-secrets on"
fi
if [ -n "${KUSO_BUILDENV_WITHHELD_KEYS:-}" ]; then
  echo "WARNING: secret-sourced build env vars are WITHHELD from this build: ${KUSO_BUILDENV_WITHHELD_KEYS}"
  echo "WARNING: nixpacks/static builds bake all build-time env into permanent image layers, so secret values are never available at build time."
  echo "WARNING: consume these vars at RUNTIME instead — the deployed pods still receive them via the environment's secret mounts."
fi

# Build-args from the service's build-time env (KUSO_BE_<KEY> container vars).
# Each becomes --opt build-arg:KEY=VALUE; the Dockerfile consumes the ones it
# declares ARG for, the rest are ignored by buildkit. Accumulate into the
# positional params via set -- so a VALUE containing spaces survives as one
# argument (a plain string + word-splitting would break it). Values come from
# the environment (printenv), never interpolated into the script, so no
# shell-injection regardless of value contents.
set --
for k in $KUSO_BUILDENV_KEYS; do
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  set -- "$@" --opt "build-arg:${k}=$(printenv "KUSO_BE_${k}")"
done

# BuildArgs (KUSO_BUILDARG_KEYS): the EXPLICIT non-secret build-time value
# channel. Forwarded as --opt build-arg exactly like the literal buildEnv loop
# above, and — unlike secret-sourced buildEnv — these ARE meant to persist in
# the image (they are non-secret build-time constants; a build-arg the
# Dockerfile doesn't declare ARG for is a harmless buildkit no-op). Values come
# from KUSO_BA_<KEY> via printenv (kubelet-escaped, never interpolated into the
# script), so no shell-injection regardless of value contents. Same RESERVED
# guard so a build-arg can't clobber a reserved KUSO_*/runtime-only var.
# Appended AFTER the buildEnv build-args, so on a key collision the BuildArgs
# value is the later --opt build-arg and wins (buildkit takes the last one) —
# BuildArgs is the explicit build-arg channel, so it should override an
# incidental buildEnv collision. Key NAMES only in the log (non-secret, but
# kept consistent with the buildEnv logging).
for k in $KUSO_BUILDARG_KEYS; do
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  set -- "$@" --opt "build-arg:${k}=$(printenv "KUSO_BA_${k}")"
done

# Secret-sourced build env (KUSO_BUILDENV_SECRET_KEYS) must NEVER flow as a
# build-arg — buildkit records consumed build-arg values in the pushed
# image's config/history, so registry read access would recover live addon
# credentials. Forwarded as buildkit secrets instead (value read client-side
# from the KUSO_BE_<KEY> env the kubelet mounted): the Dockerfile opts in
# with "RUN --mount=type=secret,id=<KEY>" (file at /run/secrets/<KEY>, or
# ",env=<KEY>" on frontends >= 1.10) and the value exists only for that RUN
# instruction — never in a layer. Unrequested secret ids are ignored.
for k in $KUSO_BUILDENV_SECRET_KEYS; do
  case " $RESERVED " in
    *" $k "*) continue ;;
  esac
  set -- "$@" --secret "id=${k},env=KUSO_BE_${k}"
done

# RUN --mount=type=cache ids are global to the shared daemon; namespace
# them per project/service (and per preview) so one project's build can't
# read or poison another's cache mounts. Appended after the user build-args
# so a BuildArgs key of the same name can't override it (last one wins).
if [ -n "${CACHE_MOUNT_NS:-}" ]; then
  set -- "$@" --opt "build-arg:BUILDKIT_CACHE_MOUNT_NS=${CACHE_MOUNT_NS}"
fi

# The first Dockerfile frontends (1.0-experimental ... 1.1.1-experimental,
# and any by digest) don't know that namespace, so the frontend is named here
# instead of being read from the "# syntax=" line: the one it asks for when
# that is 1.2 or newer, else the one built into buildkit, which looks at no
# syntax line when it is given a cmdline.
SYNTAX=""
if [ -f "$CTX/$DF" ]; then
  SYNTAX=$(sed -n '/^#/!q; s/^#[[:space:]]*[Ss][Yy][Nn][Tt][Aa][Xx][[:space:]]*=[[:space:]]*//p' "$CTX/$DF" | sed -n '1p' | tr -d '\r \t')
fi
if printf '%s\n' "${SYNTAX#docker.io/}" | grep -Eq '^docker/dockerfile:(1(\.([2-9]|[1-9][0-9])(\.[0-9]+)?)?(-labs)?|labs|latest)$'; then
  set -- "$@" --opt "build-arg:BUILDKIT_SYNTAX=$SYNTAX"
else
  if [ -n "$SYNTAX" ]; then
    echo "==> buildkit: syntax=$SYNTAX is not used; building with buildkit's own Dockerfile frontend"
  fi
  set -- "$@" --opt cmdline=dockerfile.v0
fi
` + secretScopeScript + `
printf '%s' "$KUSO_SOURCE_POLICY" > /tmp/kuso-source-policy.json
set -- "$@" --source-policy-file /tmp/kuso-source-policy.json

echo "==> buildkit: daemon=$BUILDKIT_HOST"
echo "==> buildkit: image=$IMAGE cache=$CACHE df=$DF ctx=$CTX dryRun=${DRY_RUN:-0}"
echo "==> buildkit: build-arg keys=${KUSO_BUILDENV_KEYS:-<none>}"
echo "==> buildkit: explicit build-arg keys=${KUSO_BUILDARG_KEYS:-<none>}"
echo "==> buildkit: secret ids=${KUSO_BUILDENV_SECRET_KEYS:-<none>}"

# Preview builds run PR code; they read the shared cache but never write it,
# or a PR could plant layers the next production build imports.
# mode=min: builds are project-sticky on one daemon, whose local store
# serves intermediate stages; the registry cache only needs the final
# image's layers (already pushed) for a cold daemon.
if [ "${CACHE_EXPORT:-1}" = "1" ] && [ "${DRY_RUN:-0}" != "1" ]; then
  set -- "$@" --export-cache type=registry,ref="$CACHE",mode=min,compression=zstd,registry.insecure=$INSECURE,ignore-error=true
elif [ "${CACHE_EXPORT:-1}" != "1" ]; then
  echo "==> buildkit: preview build, cache is read-only"
fi

# Mutual TLS when the daemon requires it (kuso-buildkitd-tls enabled=true).
# The client certificate is mounted into this container only. Try TLS
# first, then plaintext, so the Job works against either daemon mode.
BKTLS=""
TLSD=/tmp/buildkit-tls
TLSFLAGS="--tlsservername kuso-buildkitd --tlscacert $TLSD/ca.crt --tlscert $TLSD/tls.crt --tlskey $TLSD/tls.key"
for i in $(seq 1 30); do
  if [ -s "$TLSD/tls.crt" ] && buildctl --addr "$BUILDKIT_HOST" $TLSFLAGS debug workers >/dev/null 2>&1; then
    BKTLS=$TLSFLAGS
    echo "==> buildkit: connected with mutual TLS"
    break
  fi
  if buildctl --addr "$BUILDKIT_HOST" debug workers >/dev/null 2>&1; then
    break
  fi
  echo "==> waiting for buildkitd ($i/30)..."
  sleep 1
done

if [ "${DRY_RUN:-0}" = "1" ]; then
  # Dry-run: parse + compile, no push, no cache mutation. The image
  # is discarded after the buildkit run completes.
  exec buildctl \
    --addr "$BUILDKIT_HOST" $BKTLS \
    build \
    --frontend dockerfile.v0 \
    --local context="$CTX" \
    --local dockerfile="$DFDIR" \
    --opt filename="$DFNAME" \
    "$@" \
    --output type=image,name="$IMAGE",push=false,oci-mediatypes=false,registry.insecure=$INSECURE \
    --import-cache type=registry,ref="$CACHE",registry.insecure=$INSECURE \
    --progress plain
fi

# oci-mediatypes=false: buildkit >= v0.31 pushes OCI manifests by default, and
# registry 2.8 answers the docker-v2-only HEAD in builds/registry_client.go
# (image-retention sweep) with 404 for those, silently disabling the sweep.
{ buildctl \
  --addr "$BUILDKIT_HOST" $BKTLS \
  build \
  --frontend dockerfile.v0 \
  --local context="$CTX" \
  --local dockerfile="$DFDIR" \
  --opt filename="$DFNAME" \
  "$@" \
  --output type=image,name="$IMAGE",push=true,oci-mediatypes=false,registry.insecure=$INSECURE \
  --import-cache type=registry,ref="$CACHE",registry.insecure=$INSECURE \
  --progress plain; echo $? > /tmp/buildctl.rc; } 2>&1 | tee /tmp/buildctl.log
RC=$(cat /tmp/buildctl.rc 2>/dev/null || echo 1)
PUSHED=$(sed -n "s|.*pushing manifest for ${IMAGE}@\(sha256:[0-9a-f]\{64\}\).* done.*|\1|p" /tmp/buildctl.log | tail -n 1)
# The pushed digest goes to the termination message; kuso-server pins the
# promoted env to it so a later re-push of the tag can't swap the image.
record_digest() {
  if [ -n "$PUSHED" ]; then { printf 'digest=%s\n' "$PUSHED" > "${KUSO_TERMINATION_LOG:-/dev/termination-log}"; } 2>/dev/null || true; fi
}
if [ "$RC" = "0" ]; then
  record_digest
  exit 0
fi

# buildkitd can drop the session (an overloaded daemon misses its session
# healthcheck) after the image is already pushed, while it is still
# exporting the optional build cache. The build then fails although the
# image is complete. Accept it only when buildkit logged the manifest push
# as done AND the registry serves that exact digest for the tag.
if [ -n "$PUSHED" ]; then
  REG=${IMAGE%%/*}
  REST=${IMAGE#*/}
  REPO=${REST%:*}
  TAG=${REST##*:}
  SCHEME=https
  [ "$INSECURE" = "true" ] && SCHEME=http
  set -- --header "Accept: application/vnd.docker.distribution.manifest.v2+json" \
    --header "Accept: application/vnd.docker.distribution.manifest.list.v2+json"
  # With registry auth on, send the push credential (docker config "auth").
  AUTH=$(sed -n 's/.*"auth":"\([A-Za-z0-9+\/=]*\)".*/\1/p' "${DOCKER_CONFIG:-/nonexistent}/config.json" 2>/dev/null | head -n 1)
  if [ -n "$AUTH" ]; then set -- "$@" --header "Authorization: Basic $AUTH"; fi
  SERVED=$(wget -q -S -O /dev/null "$@" \
    "${SCHEME}://${REG}/v2/${REPO}/manifests/${TAG}" 2>&1 \
    | sed -n 's/.*[Dd]ocker-[Cc]ontent-[Dd]igest: *\(sha256:[0-9a-f]\{64\}\).*/\1/p' | tail -n 1)
  if [ "$SERVED" = "$PUSHED" ]; then
    echo "==> buildkit: WARNING build cache export failed after the image was pushed (${PUSHED}); the image is complete, continuing"
    record_digest
    exit 0
  fi
fi
exit "$RC"
`

	dryRun := "0"
	if b.Spec.DryRun {
		dryRun = "1"
	}
	envs := []corev1.EnvVar{
		{Name: "HOME", Value: "/tmp"},
		{Name: "REPO_PATH", Value: path},
		{Name: "DOCKERFILE", Value: dockerfile},
		{Name: "IMAGE_REF", Value: image},
		{Name: "CACHE_REF", Value: cache},
		{Name: "REGISTRY_INSECURE", Value: registryInsecure(b)},
		{Name: "BUILDKIT_ADDR", Value: buildkitHost},
		{Name: "DRY_RUN", Value: dryRun},
		{Name: "CACHE_EXPORT", Value: cacheExport(b)},
		{Name: "CACHE_MOUNT_NS", Value: cacheMountNamespace(b)},
		{Name: "KUSO_SECRET_SCOPE", Value: secretMountScope(b)},
	}
	envs = append(envs, foreignImageCheckEnv(b)...)
	if hasAuthSecret(b) {
		envs = append(envs, corev1.EnvVar{Name: "DOCKER_CONFIG", Value: "/tmp/.docker"})
	}
	// Build-time env for RAW Dockerfile builds. nixpacks/static generate a
	// Dockerfile kuso edits to inject ENV lines; a raw Dockerfile we don't
	// own, so we pass each LITERAL buildEnv key as a `--opt build-arg`
	// instead. The Dockerfile opts in by declaring `ARG <KEY>`. A build-arg
	// the Dockerfile doesn't declare is a harmless no-op in buildkit, so
	// passing all keys is safe. Values arrive as KUSO_BE_<KEY> container
	// env (kubelet-escaped; never shell-parsed) with the key list in
	// KUSO_BUILDENV_KEYS — same mechanism as the nixpacks-plan container.
	// Credential-bearing literals (builds.IsBuildSecretLiteral) stay on the
	// build-arg path for Dockerfile builds unless the service opted into
	// strictBuildSecrets: existing `ARG DATABASE_URL` Dockerfiles must keep
	// building after an upgrade. They are offered as BuildKit secrets too,
	// and the script logs a warning recommending the secret mount.
	legacyArgs := strategy == "dockerfile" && !b.Spec.StrictBuildSecrets
	envs = append(envs, buildEnvContainerVars(b, legacyArgs)...)
	if names := buildSecretLiteralKeyNames(b); legacyArgs && names != "" {
		envs = append(envs, corev1.EnvVar{Name: "KUSO_BUILDENV_LEGACY_ARG_KEYS", Value: names})
	}
	// BuildArgs (incl. publicEnv sentinels): the explicit non-secret
	// build-time value channel. The buildkit container only needs them for
	// dockerfile, where the script turns each KUSO_BA_<KEY> into a `--opt
	// build-arg`; nixpacks bakes them as ENV in the nixpacks-plan container
	// and static exports them in its own build container. BuildArgs values are user-authored plain strings that can never
	// be secret-sourced (see buildArgsContainerVars), so — unlike buildEnv —
	// there is no secret channel to split off. They ARE meant to persist in
	// the image (non-secret build-time constants); that's the whole point.
	if strategy == "dockerfile" {
		envs = append(envs, buildArgsContainerVars(b)...)
	}
	// Secret-sourced build env is forwarded ONLY for user-authored
	// Dockerfiles, and only as buildkit secret mounts — a consumed build-arg
	// persists in the pushed image's config/history, which is exactly the
	// credential leak this split exists to close. A Dockerfile that used to
	// read `ARG DATABASE_URL` must migrate to
	// `RUN --mount=type=secret,id=DATABASE_URL ...`. nixpacks/static build
	// kuso-generated Dockerfiles that can't opt into secret mounts, so for
	// those strategies the secret values are withheld from the pod entirely
	// (runtime env still arrives via the deployment's envFrom).
	switch strategy {
	case "dockerfile":
		envs = append(envs, buildEnvSecretContainerVars(b, true)...)
	case "nixpacks":
		// Only credential-bearing literals: the plan container rewrote the
		// generated RUN lines to mount them. Secret refs stay withheld.
		envs = append(envs, buildEnvSecretContainerVars(b, false)...)
	}
	envs = dedupeEnvByName(envs)
	if strategy == "dockerfile" {
		if names := secretOnlyKeyNames(envs); names != "" {
			envs = append(envs, corev1.EnvVar{Name: "KUSO_BUILDENV_NOARG_SECRET_KEYS", Value: names})
		}
	}
	if withheld := buildEnvWithheldKeyNames(b); strategy != "dockerfile" && withheld != "" {
		// nixpacks/static withhold secret-sourced vars from the pod
		// entirely; hand the script the key NAMES (never values or refs)
		// so the build log carries a visible WARNING explaining why a
		// build step that reads one of these sees nothing.
		envs = append(envs, corev1.EnvVar{Name: "KUSO_BUILDENV_WITHHELD_KEYS", Value: withheld})
	}

	mounts := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
		{Name: "buildkit-tls", MountPath: "/tmp/buildkit-tls", ReadOnly: true},
	}
	if hasAuthSecret(b) {
		mounts = append(mounts, corev1.VolumeMount{
			Name: "docker-config", MountPath: "/tmp/.docker", ReadOnly: true,
		})
	}
	// Legacy per-language subPaths still mount when a cache PVC is
	// attached (static only, see hasCache).
	if hasCache(b) {
		mounts = append(mounts,
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.npm", SubPath: "deps/npm"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/go/pkg/mod", SubPath: "deps/go-mod"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.cache/go-build", SubPath: "deps/go-build"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.cache/pip", SubPath: "deps/pip"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.cargo/registry", SubPath: "deps/cargo"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.gradle", SubPath: "deps/gradle"},
			corev1.VolumeMount{Name: "cache", MountPath: "/tmp/.m2", SubPath: "deps/m2"},
		)
	}

	return corev1.Container{
		Name:            "buildkit",
		Image:           pinnedImage(defaultBuildkitImage),
		SecurityContext: dropAllCapsNonRoot(1000, 1000),
		Command:         []string{"/bin/sh", "-ec"},
		Args:            []string{script},
		Env:             envs,
		VolumeMounts:    mounts,
		Resources:       res,
	}
}

// shellQuote single-quotes a string for safe embedding in a /bin/sh
// command line. Embedded single quotes get the standard '\” escape.
//
// The kuso-server boundary validates repo URLs and branches before
// stamping the CR (builds.ValidateRepoURL / builds.ValidateGitRef) —
// this is defense-in-depth so a malformed or hostile CR (kubectl apply
// by an admin, bypassing the API) can't break out of the argument
// quoting and run arbitrary commands as the clone init.
//
// NOTE: that first sentence was aspirational until those validators
// existed — for several releases this function was the ONLY barrier.
// If you add another interpolation site, quote it here AND validate at
// the boundary; neither layer is meant to stand alone.
func shellQuote(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `'\''`) + `'`
}

// inClusterRegistryHost is the plain-HTTP kuso-registry every build
// pushes to by default (builds.RegistryHost; trusted as http in
// deploy/buildkitd.yaml's buildkitd.toml).
const inClusterRegistryHost = "kuso-registry.kuso.svc.cluster.local:5000"

// registryInsecure is the buildkit registry.insecure value for the push
// and cache legs. spec.registry.allowInsecure=false (external registries)
// turns TLS verification on; CRs without spec.registry and pushes to the
// in-cluster registry keep the plain-HTTP transport they always used.
func registryInsecure(b *kube.KusoBuild) string {
	if b.Spec.Registry == nil || b.Spec.Registry.AllowInsecure {
		return "true"
	}
	if b.Spec.Image != nil && strings.HasPrefix(b.Spec.Image.Repository, inClusterRegistryHost+"/") {
		return "true"
	}
	return "false"
}
