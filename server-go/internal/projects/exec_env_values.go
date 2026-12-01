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

// publicSentinel opens the placeholder an image swaps for a variable's
// value at startup (docs/FRONTEND_BUILD_TIME_ENVS.md).
const publicSentinel = "__KUSO_RUNTIME_"

// refersToCredential reports whether the variable references a Secret key
// that may hold a credential. Addon and shared Secrets also carry public
// values (a bucket name, a publishable key), which stay editor-writable;
// a key whose name doesn't say it is one counts as a credential.
func refersToCredential(value string, valueFrom map[string]any) bool {
	_, key := secretRefNameOf(valueFrom)
	if ref, ok, _ := ParseVarRef(value); ok {
		if IsServiceKey(ref.Key) {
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

// credentialTargets are variables that say where a password or API key
// stored apart from them is sent: an addon's host, and the base URLs SDKs
// read on their own. Pointing one elsewhere collects the credential there.
// A reference keeps it on a host the project owns.
var credentialTargets = map[string]bool{
	"POSTGRES_HOST": true, "PGHOST": true, "POOLER_HOST": true, "MYSQL_HOST": true, "MONGO_HOST": true,
	"REDIS_HOST": true, "REDIS_SENTINEL_HOST": true, "VALKEY_HOST": true, "RABBITMQ_HOST": true,
	"CLICKHOUSE_HOST": true, "NATS_HOST": true, "MEILI_HOST": true, "MEILI_URL": true,
	"OPENAI_BASE_URL": true, "OPENAI_API_BASE": true, "ANTHROPIC_BASE_URL": true,
}

func redirectsCredential(name, value string, valueFrom map[string]any) bool {
	if value == "" || valueFrom != nil || !credentialTargets[strings.ToUpper(strings.TrimSpace(name))] {
		return false
	}
	_, ref, _ := ParseVarRef(value)
	return !ref
}

// ExecSecretValueFields is the exec gate for a key written into a Secret
// the service mounts as env.
func ExecSecretValueFields(name, value string) []string {
	out := ExecEnvNameFields(name)
	// "$" is literal in a Secret.
	if f := ExecEnvValueField(name, strings.ReplaceAll(value, "$", "$$"), nil, nil); f != "" {
		out = append(out, f)
	}
	return out
}

// ExecEnvValueField returns the exec-field label for a literal or
// reference that would expose a secret, "" when it is fine.
func ExecEnvValueField(name, value string, valueFrom map[string]any, publicEnv []string) string {
	name = strings.TrimSpace(name)
	switch {
	case valueFrom == nil && HasEnvExpansion(value):
		return ExecEnvField(name) + ` (a $(NAME) reference can read secrets; write $$( for a plain "$(")`
	case strings.Contains(value, publicSentinel):
		return ExecEnvField(name) + " (a " + publicSentinel + " placeholder publishes the variable it names)"
	case redirectsCredential(name, value, valueFrom):
		return ExecEnvField(name) + " (a stored password or API key would be sent there)"
	case isPublicEnvName(name, publicEnv) && refersToCredential(value, valueFrom):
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
func ExecEnvAutoFields(cur *kube.KusoServiceSpec, sets []EnvVar) []string {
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
	return ExecEnvSetFields(spec.EnvVars, spec.PublicEnv, literal)
}

// ExecFields is the exec gate for an undo: the names it would write, and
// the values it would bring back.
func (u *VarUndo) ExecFields() []string {
	out := ExecEnvNameFields(u.Names()...)
	for _, name := range u.Names() {
		if spec := u.want[name].Spec; spec != nil {
			if f := ExecEnvValueField(name, spec.Value, spec.ValueFrom, u.publicEnv); f != "" {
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
