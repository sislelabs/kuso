package kube

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
)

// LabelPrefix is the user-visible kuso label namespace. Workload
// labels look like kuso.sislelabs.com/<key>; the labels editor
// strips/re-applies it so the user types `role` and the kube label
// becomes `kuso.sislelabs.com/role`.
const LabelPrefix = "kuso.sislelabs.com/"

// Standard label keys used across the codebase. Promoted here so the
// kube/projects/addons/builds/secrets packages all reach for one set
// of constants instead of re-typing the strings.
const (
	LabelProject = LabelPrefix + "project"
	LabelService = LabelPrefix + "service"
	LabelEnv     = LabelPrefix + "env"
	// LabelReleaseEnv names the env CR a release-hook pod runs for.
	LabelReleaseEnv = LabelPrefix + "release-env"
	// LabelRehearsal marks the throwaway addons and Jobs of one release
	// rehearsal; the value is the rehearsal's id.
	LabelRehearsal = LabelPrefix + "rehearsal"
	// LabelRestoreTest marks the throwaway addon of a scheduled restore
	// test; the value is the test's id.
	LabelRestoreTest = LabelPrefix + "restore-test"
	// RehearsalScope is the env scope of rehearsal pods and copies, so the
	// copies admit only the pod that mounts them.
	RehearsalScope = "kuso-rehearsal"
)

// LabelSelector builds a properly-formatted kube label selector
// string from pairs, escaping anything that could be interpreted as
// selector syntax. Going through labels.SelectorFromSet (which
// validates each value via labels.IsValidLabelValue under the hood)
// prevents the class of bug where a project name like "foo," would
// be appended into a selector string via string concatenation and
// re-shape the query at the apiserver.
//
// Pairs with empty values are dropped. An empty map returns "" —
// meaning "no selector" to ListOptions, which selects everything.
// Callers that need "everything" should pass an empty map
// deliberately; the more common case is to error out before reaching
// this function if any value is empty.
func LabelSelector(pairs map[string]string) string {
	clean := make(labels.Set, len(pairs))
	for k, v := range pairs {
		if v == "" {
			continue
		}
		clean[k] = v
	}
	return labels.SelectorFromSet(clean).String()
}

// SharedSecretNames returns the two always-present shared-secret
// entries every KusoEnvironment's spec.envFromSecrets must carry: the
// project-shared secret (<project>-shared) and the instance-shared
// secret (kuso-instance-shared). Both are marked optional:true by the
// kusoenvironment Helm chart, so a pod boots cleanly even when the
// Secret has not been created yet.
//
// Single source of truth: addons.RefreshEnvSecrets and the two env-CR
// creation paths in the projects package all build envFromSecrets by
// appending this — so the three sites cannot drift and silently drop
// shared secrets (which is exactly the bug this helper fixes).
func SharedSecretNames(project string) []string {
	return []string{project + "-shared", "kuso-instance-shared"}
}

// envSecretNameRE strips characters that aren't valid in a Kubernetes
// resource-name segment, so an env name can be interpolated into a
// Secret name safely. Matches secrets.Name's historical sanitization.
var envSecretNameRE = regexp.MustCompile(`[^a-z0-9-]`)

// ServiceSecretName returns the service-scoped shared secret name:
// <project>-<service>-secrets. This Secret holds keys set via
// `kuso secret set <project> <service> KEY VALUE` with no --env scope.
// Like the project-shared secret it is marked optional:true by the
// kusoenvironment Helm chart, so referencing it before it exists is safe.
func ServiceSecretName(project, service string) string {
	return project + "-" + service + "-secrets"
}

// VarHistorySecretName is the Secret holding the earlier values of a
// service's recently changed variables, so a revert can put them back. It
// is never mounted and its name isn't referenceable from an env var.
func VarHistorySecretName(project, service string) string {
	return project + "-" + service + "-var-history"
}

// EnvSecretName returns the env-scoped secret name:
// <project>-<service>-<sanitized-env>-secrets. The env name is
// lowercased and any character outside [a-z0-9-] becomes "-" so the
// result is a valid Kubernetes resource-name segment. Holds keys set
// at a specific env scope (e.g. preview-PR overrides).
func EnvSecretName(project, service, env string) string {
	safe := envSecretNameRE.ReplaceAllString(strings.ToLower(env), "-")
	return project + "-" + service + "-" + safe + "-secrets"
}

// EnvScopeSecretName is EnvSecretName keyed by an env's scope LABEL. A
// preview's label is "preview-pr-N" but the GitHub dispatcher creates and
// mounts its per-PR Secret as "...-pr-N-secrets", so the label must not be
// used verbatim for previews.
func EnvScopeSecretName(project, service, scope string) string {
	if suffix, ok := PreviewScopeSuffix(scope); ok {
		scope = suffix
	}
	return EnvSecretName(project, service, scope)
}

// IngressAuthSecretName is the Secret holding an env's own ingress
// password (htpasswd under key "users"). Keyed on the env CR name.
func IngressAuthSecretName(envCR string) string {
	return envCR + ingressAuthSuffix
}

// IsIngressAuthSecretName reports whether name is reserved for a managed
// ingress password.
func IsIngressAuthSecretName(name string) bool {
	return strings.HasSuffix(name, ingressAuthSuffix)
}

const ingressAuthSuffix = "-ingress-auth"

// NewIngressAuthMarker returns a fresh BasicAuthMarker. It must stay
// unguessable: a request carrying its header skips the password.
func NewIngressAuthMarker() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// IngressAuthHeader is the request header the env's basicAuth middleware
// sets once the password checked out. MUST match headerField in the
// kusoenvironment chart.
func IngressAuthHeader(marker string) string {
	return "X-Kuso-Access-" + marker
}
