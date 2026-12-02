package rehearsal

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// errRefused: the rehearsal can't be run safely or at all; the message is
// for the user.
var errRefused = errors.New("rehearsal refused")

// copyShort is the short name of the throwaway copy of source for
// rehearsal id. Base 36 keeps the suffix inside the room every addon name
// leaves for a preview clone's "-pr-99999".
func copyShort(sourceShort string, id int64) string {
	return sourceShort + "-rh" + strconv.FormatInt(id, 36)
}

// jobName is the rehearsal Job of env for rehearsal id.
func jobName(envName string, id int64) string {
	suffix := "-rehearse-" + strconv.FormatInt(id, 36)
	if len(envName)+len(suffix) > 63 {
		envName = strings.TrimRight(envName[:63-len(suffix)], "-")
	}
	return envName + suffix
}

// copyPlan is one production database the hook will see a copy of.
type copyPlan struct {
	Source *kube.KusoAddon
	// Short and FQN name the copy.
	Short, FQN string
}

// Conn is the copy's conn Secret.
func (c copyPlan) Conn() string { return addons.ConnSecretName(c.FQN) }

// plan is what a rehearsal mounts instead of what env mounts.
type plan struct {
	// Env is env with every database credential pointing at a copy and
	// every other addon credential removed.
	Env    *kube.KusoEnvironment
	Copies []copyPlan
	// NotMounted are the addons (short names) and unknown addon
	// credentials the hook runs without.
	NotMounted []string
}

// planFor rewrites env for rehearsal id. all is every addon in the
// project's namespace. Each Postgres addon env reaches gets a copy; any
// other database kind, or an external Postgres, refuses the rehearsal (it
// can't be copied, and the hook would write to it). Addons that hold no
// migrated data (redis, s3, ...) are dropped, so the hook can't touch
// production's copy of them either. The copies' conn Secrets go last in
// envFrom: for a key two Secrets share, the last one wins, so a service
// secret holding its own DATABASE_URL can't override the copy's.
func planFor(env *kube.KusoEnvironment, all []kube.KusoAddon, id int64) (*plan, error) {
	project := env.Spec.Project
	byConn := map[string]*kube.KusoAddon{}
	for i := range all {
		a := &all[i]
		if a.Labels[kube.LabelRehearsal] != "" || a.Spec.Project != project {
			continue
		}
		byConn[addons.ConnSecretName(a.Name)] = a
		byConn[a.Name+"-readonly"] = a
	}
	p := &plan{}
	copies := map[string]copyPlan{}
	notMounted := map[string]bool{}
	// swap says what secret replaces one env mounts: itself, a copy's
	// conn, or nothing ("").
	swap := func(secret string) (string, error) {
		a, ok := byConn[secret]
		if !ok {
			if strings.HasSuffix(secret, "-conn") || strings.HasSuffix(secret, "-readonly") {
				notMounted[secret] = true
				return "", nil
			}
			return secret, nil
		}
		short := addons.ShortName(project, a.Name)
		switch {
		case a.Spec.Kind == "postgres" && a.Spec.External != nil && a.Spec.External.SecretName != "":
			return "", fmt.Errorf("%w: %s is an external Postgres, which kuso can't copy; the rehearsal would run against the real database", errRefused, short)
		case a.Spec.Kind == "postgres":
			cp, ok := copies[a.Name]
			if !ok {
				cs := copyShort(short, id)
				cp = copyPlan{Source: a, Short: cs, FQN: addons.CRName(project, cs)}
				copies[a.Name] = cp
			}
			return cp.Conn(), nil
		case releaserun.IsDatabaseKind(a.Spec.Kind):
			return "", fmt.Errorf("%w: rehearsals copy Postgres only, and this service also uses the %s addon %s", errRefused, a.Spec.Kind, short)
		default:
			notMounted[short] = true
			return "", nil
		}
	}

	out := *env
	var envFrom, copyConns []string
	for _, sec := range env.Spec.EnvFromSecrets {
		to, err := swap(sec)
		if err != nil {
			return nil, err
		}
		switch {
		case to == "":
		case to != sec:
			if !slices.Contains(copyConns, to) {
				copyConns = append(copyConns, to)
			}
		case !slices.Contains(envFrom, to):
			envFrom = append(envFrom, to)
		}
	}
	out.Spec.EnvFromSecrets = append(envFrom, copyConns...)

	vars := make([]kube.KusoEnvVar, 0, len(env.Spec.EnvVars))
	for _, v := range env.Spec.EnvVars {
		skr, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			vars = append(vars, v)
			continue
		}
		name, _ := skr["name"].(string)
		to, err := swap(name)
		if err != nil {
			return nil, err
		}
		if to == "" {
			continue
		}
		if to != name {
			ref := maps.Clone(skr)
			ref["name"] = to
			from := maps.Clone(v.ValueFrom)
			from["secretKeyRef"] = ref
			v.ValueFrom = from
		}
		vars = append(vars, v)
	}
	out.Spec.EnvVars = vars
	if len(copies) == 0 {
		return nil, fmt.Errorf("%w: this environment uses no Postgres addon, so there is no database to rehearse against", errRefused)
	}
	for _, name := range slices.Sorted(maps.Keys(copies)) {
		p.Copies = append(p.Copies, copies[name])
	}
	p.NotMounted = slices.Sorted(maps.Keys(notMounted))
	p.Env = &out
	return p, nil
}

// credential is something that reaches a copied production database.
type credential struct {
	addon string
	// password and host are from its conn Secret.
	password, host string
}

// minCredentialLen keeps short values (a port, "kuso") from matching
// everywhere.
const minCredentialLen = 6

// leaks names the variables whose value still reaches a copied database:
// its password, or a connection string to its host. values maps a
// description of each variable the hook would see (inline or from a
// mounted Secret other than a copy's) to its value.
func leaks(values map[string]string, creds []credential) []string {
	var out []string
	for _, what := range slices.Sorted(maps.Keys(values)) {
		v := values[what]
		for _, c := range creds {
			hit := len(c.password) >= minCredentialLen && strings.Contains(v, c.password)
			if !hit && len(c.host) >= minCredentialLen {
				hit = v == c.host || strings.Contains(v, "@"+c.host)
			}
			if hit {
				out = append(out, fmt.Sprintf("%s (holds the credentials of %s)", what, c.addon))
				break
			}
		}
	}
	return out
}

// redact replaces every value of at least minCredentialLen bytes in s.
func redact(s string, values []string) string {
	sorted := slices.Clone(values)
	slices.SortFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	for _, v := range sorted {
		if len(v) >= minCredentialLen {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return s
}
