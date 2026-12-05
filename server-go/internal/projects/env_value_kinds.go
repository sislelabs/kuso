package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// envValueKindsAnnotation on <project>-<service>-secrets records, per key,
// whether the value was written as a secret or as a plain value that
// env list may show: {"GREETING":"plain:<hash>","API_KEY":"secret"}.
// A plain entry carries a hash of the value it was written with, so a
// writer that doesn't know about the annotation (kuso secret set) and
// changes the value turns the key back into a secret. Keys with no entry
// predate the annotation and read as unknown.
const envValueKindsAnnotation = "kuso.sislelabs.com/env-value-kinds"

const envValueSecret = "secret"

func plainValueMark(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "plain:" + hex.EncodeToString(sum[:8])
}

// plainUnlessCredential is the kind a write that didn't ask for --secret
// gets: plain, unless the name or value looks like a credential.
func plainUnlessCredential(name, value string) bool {
	return !builds.IsCredentialLiteral(name, value)
}

func envValueKinds(sec *corev1.Secret) map[string]string {
	out := map[string]string{}
	if sec != nil {
		_ = json.Unmarshal([]byte(sec.Annotations[envValueKindsAnnotation]), &out)
	}
	return out
}

// markEnvValueKind records key's kind on sec in place.
func markEnvValueKind(sec *corev1.Secret, key, value string, plain bool) {
	kinds := envValueKinds(sec)
	if plain {
		kinds[key] = plainValueMark(value)
	} else {
		kinds[key] = envValueSecret
	}
	b, _ := json.Marshal(kinds)
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	sec.Annotations[envValueKindsAnnotation] = string(b)
}

// plainState reports whether key's current value was written as plain:
// nil when the Secret has no record of the key.
func plainState(kinds map[string]string, key, value string) *bool {
	mark, ok := kinds[key]
	if !ok {
		return nil
	}
	plain := mark == plainValueMark(value)
	return &plain
}

// secretMark is what a revision summary adds for a value kept as a secret;
// a plain value is not labelled one.
func secretMark(secret bool) string {
	if secret {
		return " (secret)"
	}
	return ""
}

// managedKeyIsSecret reports whether key of the service's managed Secret
// holds a secret value: true unless it was written as plain, so a key from
// before the record, or one that can't be read, counts as a secret.
func (s *Service) managedKeyIsSecret(ctx context.Context, ns, project, service, key string) bool {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.ServiceSecretName(project, service), metav1.GetOptions{})
	if err != nil {
		return true
	}
	p := plainState(envValueKinds(sec), key, string(sec.Data[key]))
	return p == nil || !*p
}

// managedSecretKeys lists, sorted, the keys of the service's managed Secret
// that hold secret values; a variable written as plain is left out.
func (s *Service) managedSecretKeys(ctx context.Context, ns, project, service string) []string {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.ServiceSecretName(project, service), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	kinds := envValueKinds(sec)
	var out []string
	for k, v := range sec.Data {
		if p := plainState(kinds, k, string(v)); p == nil || !*p {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
