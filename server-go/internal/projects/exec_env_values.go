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

// refersToCredential reports whether the variable references a Secret key
// that holds a credential. Addon and shared Secrets also carry public
// values (a bucket name, a publishable key), which stay editor-writable.
func refersToCredential(value string, valueFrom map[string]any) bool {
	_, key := secretRefNameOf(valueFrom)
	if ref, ok, _ := ParseVarRef(value); ok {
		if IsServiceKey(ref.Key) {
			return false
		}
		key = ref.Key
	}
	key = strings.ToUpper(key)
	for _, public := range []string{"PUBLIC", "PUBLISHABLE", "ANON", "ENDPOINT"} {
		if strings.Contains(key, public) {
			return false
		}
	}
	for _, s := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "PRIVATE", "CREDENTIAL"} {
		if strings.Contains(key, s) {
			return true
		}
	}
	for _, s := range []string{"_KEY", "_URL", "_URI", "_DSN"} {
		if strings.HasSuffix(key, s) {
			return true
		}
	}
	return false
}

// ExecEnvValueField returns the exec-field label for a literal or
// reference that would expose a secret, "" when it is fine.
func ExecEnvValueField(name, value string, valueFrom map[string]any, publicEnv []string) string {
	name = strings.TrimSpace(name)
	switch {
	case valueFrom == nil && HasEnvExpansion(value):
		return ExecEnvField(name) + ` (a $(NAME) reference can read secrets; write $$( for a plain "$(")`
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
			if f := ExecEnvValueField(name, spec.Value, spec.ValueFrom, nil); f != "" {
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
