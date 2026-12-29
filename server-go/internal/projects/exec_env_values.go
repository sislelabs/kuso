package projects

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

// Env values that move a secret somewhere the writer can see it (SEC-R2-5).
// An editor sets variables blind: they may wire ${{ db.DATABASE_URL }}, but
// not read it. Two values would let them:
//
//   - $(NAME), which the kubelet expands inside a literal, so a secret can
//     be spliced into a URL or a message. It only happens to literals on
//     spec.envVars; a value held in the managed Secret is never expanded.
//   - a reference to a credential on a variable that is baked into the
//     browser bundle.

// HasEnvExpansion reports whether the kubelet would expand a $(NAME) in v.
// It follows k8s.io/kubernetes/third_party/forked/golang/expansion: "$$"
// is a literal "$", and an unclosed "$(" stays as it is.
func HasEnvExpansion(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] != '$' || i+1 >= len(v) {
			continue
		}
		switch v[i+1] {
		case '$':
			i++
		case '(':
			if strings.IndexByte(v[i+2:], ')') >= 0 {
				return true
			}
		}
	}
	return false
}

var publicEnvPrefixes = []string{
	"NEXT_PUBLIC_", "NUXT_PUBLIC_", "VITE_", "REACT_APP_", "EXPO_PUBLIC_", "GATSBY_", "PUBLIC_",
}

func isPublicEnvName(name string, publicEnv []string) bool {
	if slices.Contains(publicEnv, name) {
		return true
	}
	return slices.ContainsFunc(publicEnvPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// IsServiceFunc reports whether a reference's name is a service of the
// project. nil means the caller only has already resolved values.
type IsServiceFunc func(name string) bool

// NamesService reports whether a reference to name resolves to one of
// services, by short or full name.
func NamesService(project string, services []kube.KusoService, name string) bool {
	return slices.ContainsFunc(services, func(s kube.KusoService) bool {
		return s.Name == name || s.Name == project+"-"+name
	})
}

// publicSentinel opens the placeholder an image swaps for a variable's
// value at startup (docs/FRONTEND_BUILD_TIME_ENVS.md).
const publicSentinel = "__KUSO_RUNTIME_"

// refersToCredential reports whether the variable references a Secret key
// that may hold a credential. Addon and shared Secrets also carry public
// values (a bucket name, a publishable key), which stay editor-writable;
// a key whose name doesn't say it is one counts as a credential. An
// external addon may hold a key called URL, so that is an address only when
// the reference names a service.
func refersToCredential(value string, valueFrom map[string]any, isService IsServiceFunc) bool {
	_, key := secretRefNameOf(valueFrom)
	if ref, ok, _ := ParseVarRef(value); ok {
		if IsServiceKey(ref.Key) && isService != nil && isService(ref.Name) {
			return false
		}
		key = ref.Key
	}
	if key == "" {
		return false
	}
	words := strings.FieldsFunc(strings.ToUpper(key), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	for _, w := range words {
		for _, s := range []string{"PASS", "SECRET", "PRIVATE", "CREDENTIAL"} {
			if strings.Contains(w, s) {
				return true
			}
		}
	}
	if slices.ContainsFunc(words, func(w string) bool { return publicKeyWords[w] }) {
		return false
	}
	return len(words) == 0 || !publicKeyEnds[words[len(words)-1]]
}

// Words that make a Secret key public wherever they stand in its name, and
// the ones that do as its last word.
var (
	publicKeyWords = map[string]bool{"PUBLIC": true, "PUBLISHABLE": true, "ANON": true, "ENDPOINT": true}
	publicKeyEnds  = map[string]bool{
		"HOST": true, "PORT": true, "BUCKET": true, "REGION": true, "NAME": true, "DB": true, "DATABASE": true,
		"USER": true, "USERNAME": true, "DOMAIN": true, "VERSION": true, "ID": true, "LOCALE": true, "ENV": true,
	}
)

func redirectsCredential(name, value string, valueFrom map[string]any) bool {
	if value == "" || valueFrom != nil || !IsCredentialTarget(name) {
		return false
	}
	_, ref, _ := ParseVarRef(value)
	return !ref
}

// HasPublicPlaceholder reports a value an image would swap for the variable
// it names when it starts.
func HasPublicPlaceholder(v string) bool { return strings.Contains(v, publicSentinel) }

// PublishesCredential reports whether a variable read from key of a Secret
// is baked into the browser bundle though it may hold a credential.
func PublishesCredential(name, secret, key string, publicEnv []string) bool {
	return isPublicEnvName(name, publicEnv) && refersToCredential("", map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": key}}, nil)
}

// SecretKeyRef is the Secret and key a valueFrom names, "" for other sources.
func SecretKeyRef(valueFrom map[string]any) (secret, key string) { return secretRefNameOf(valueFrom) }

// ExecSecretValueFields is the exec gate for a key written into a Secret
// the service mounts as env.
func ExecSecretValueFields(name, value string) []string {
	out := ExecEnvNameFields(name)
	// "$" is literal in a Secret.
	if f := ExecEnvValueField(name, strings.ReplaceAll(value, "$", "$$"), nil, nil, nil); f != "" {
		out = append(out, f)
	}
	return out
}

// ExecEnvValueField returns the exec-field label for a literal or
// reference that would expose a secret, "" when it is fine.
func ExecEnvValueField(name, value string, valueFrom map[string]any, publicEnv []string, isService IsServiceFunc) string {
	name = strings.TrimSpace(name)
	switch {
	case valueFrom == nil && HasEnvExpansion(value):
		return ExecEnvField(name) + ` (a $(NAME) reference can read secrets; write $$( for a plain "$(")`
	case HasPublicPlaceholder(value):
		return ExecEnvField(name) + " (a " + publicSentinel + " placeholder publishes the variable it names)"
	case redirectsCredential(name, value, valueFrom):
		return ExecEnvField(name) + " (a stored password or API key would be sent there)"
	case isPublicEnvName(name, publicEnv) && refersToCredential(value, valueFrom, isService):
		return ExecEnvField(name) + " (it would publish the secret it references)"
	}
	return ""
}

// sameEnvRef reports a ${{ addon.KEY }} that names the Secret key already
// stored, as a client re-sending the list it read does.
func sameEnvRef(value string, stored map[string]any) bool {
	ref, ok, _ := ParseVarRef(value)
	name, key := secretRefNameOf(stored)
	if !ok || name == "" || ref.Key != key {
		return false
	}
	name, want := strings.TrimSuffix(name, "-conn"), strings.TrimSuffix(ref.Name, "-conn")
	return name == want || strings.HasSuffix(name, "-"+want)
}

// ExecEnvAutoFields is ExecEnvSetFields for a write whose storage the
// server chooses (SetEnvValue): a value that lands in the managed Secret
// is never expanded.
func ExecEnvAutoFields(cur *kube.KusoServiceSpec, sets []EnvVar, isService IsServiceFunc) []string {
	var spec kube.KusoServiceSpec
	if cur != nil {
		spec = *cur
	}
	svc := &kube.KusoService{Spec: spec}
	literal := make([]EnvVar, len(sets))
	for i, e := range sets {
		literal[i] = e
		if e.ValueFrom == nil && chooseEnvStorage(strings.TrimSpace(e.Name), e.Value, svc) == StorageSecret {
			literal[i].Value = strings.ReplaceAll(e.Value, "$", "$$")
		}
	}
	return ExecEnvSetFields(spec.EnvVars, spec.PublicEnv, literal, isService)
}

// ExecFields is the exec gate for an undo: the names it would write, and
// the values it would bring back.
func (u *VarUndo) ExecFields() []string {
	out := ExecEnvNameFields(u.Names()...)
	for _, name := range u.Names() {
		if spec := u.want[name].Spec; spec != nil {
			if f := ExecEnvValueField(name, spec.Value, spec.ValueFrom, u.publicEnv, nil); f != "" {
				out = append(out, f)
			}
		}
	}
	return out
}

// WarnEnvExpansions logs each stored literal the kubelet would expand.
// They keep working, because an admin may have written them; before
// SEC-R2-5 any editor could too, so they deserve one look.
func (s *Service) WarnEnvExpansions(ctx context.Context, log *slog.Logger) {
	projs, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		log.Warn("env expansion check: list projects", "err", err)
		return
	}
	for i := range projs {
		ns, err := s.namespaceFor(ctx, projs[i].Name)
		if err != nil {
			log.Warn("env expansion check: resolve namespace", "project", projs[i].Name, "err", err)
			continue
		}
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: projs[i].Name})
		if err != nil {
			log.Warn("env expansion check: list environments", "project", projs[i].Name, "err", err)
			continue
		}
		for j := range envs {
			for _, v := range envs[j].Spec.EnvVars {
				if v.ValueFrom == nil && HasEnvExpansion(v.Value) {
					log.Warn("variable uses a $(NAME) reference; check that an admin set it, or write $$( for a plain $(",
						"project", projs[i].Name, "env", envs[j].Name, "var", v.Name)
				}
			}
		}
	}
}
