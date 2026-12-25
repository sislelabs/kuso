package kube

import (
	"slices"
	"strings"
)

// IsEnvScopedConn reports whether secretName is the conn secret of an addon
// clone minted for envScope. Clones follow "<base>-<scope>-conn" for named
// envs (staging, qa) and "<base>-pr-<N>-conn" for previews, whose scope is
// "preview-pr-<N>" — the name and the scope deliberately differ there.
func IsEnvScopedConn(secretName, envScope string) bool {
	if envScope == "" || envScope == "production" || !strings.HasSuffix(secretName, "-conn") {
		return false
	}
	if strings.HasSuffix(secretName, "-"+envScope+"-conn") {
		return true
	}
	if short := strings.TrimPrefix(envScope, "preview-"); short != envScope {
		return strings.HasSuffix(secretName, "-"+short+"-conn")
	}
	return false
}

// CloneConnsLast reorders an env's envFromSecrets so the env's OWN addon
// clones come after everything else, preserving relative order within each
// group.
//
// envFrom is last-source-wins on duplicate keys, and every addon of a kind
// publishes the same keys (DATABASE_URL, DIRECT_URL, POSTGRES_*). An env that
// mounts both its clone (tickero-db-staging-conn) and a project-level addon
// (tickero-psdb-conn) therefore talks to whichever is listed LAST — and the
// list used to be alphabetical, so "psdb" beat "db-staging" by spelling.
// tickero-api-staging ran its migration release hook against production's
// DIRECT_URL that way. The clone was minted for this env; it wins.
//
// A read-only key the env has in place of production's comes after the
// service's Secret, which can hold the write key. The env's own Secret still
// beats it. serviceSecret is the ServiceSecretName: a service called
// web-staging has one that reads like staging's own.
func CloneConnsLast(envFromSecrets []string, envScope, serviceSecret string) []string {
	if len(envFromSecrets) < 2 {
		return envFromSecrets
	}
	rest := make([]string, 0, len(envFromSecrets))
	clones := make([]string, 0, 2)
	for _, s := range envFromSecrets {
		if IsEnvScopedConn(s, envScope) {
			clones = append(clones, s)
		} else {
			rest = append(rest, s)
		}
	}
	return append(readOnlyKeysAfterService(rest, envScope, serviceSecret), clones...)
}

func readOnlyKeysAfterService(list []string, envScope, serviceSecret string) []string {
	if envScope == "" || envScope == "production" {
		return list
	}
	at := -1
	for i, n := range list {
		if strings.HasSuffix(n, "-secrets") && !isEnvScopedSecret(n, envScope, serviceSecret) {
			at = i
		}
	}
	var before, keys []string
	for _, n := range list[:at+1] {
		if strings.HasSuffix(n, "-readonly") {
			keys = append(keys, n)
		} else {
			before = append(before, n)
		}
	}
	return slices.Concat(before, keys, list[at+1:])
}

// isEnvScopedSecret reports whether name is an env's own Secret, see
// EnvScopeSecretName.
func isEnvScopedSecret(name, envScope, serviceSecret string) bool {
	return name != serviceSecret && envScope != "" && envScope != "production" && strings.HasSuffix(name, EnvScopeSecretName("", "", envScope)[1:])
}

// PreserveEnvFromOrder returns desired's set in existing's order: names already
// mounted keep their position, names new to the env are appended in desired's
// order, names no longer desired are dropped. A new mount goes before the
// service's own Secrets when those are last: what someone set for the service
// beats what an addon publishes, whichever came first. A conn that replaces a
// dropped one (an addon switched for its upgraded copy) takes its place, so
// the same one keeps winning.
//
// The pod template hashes envFrom in list order, so writing the same set in a
// different order is a rollout. Writers that rebuild the list from scratch
// (addon refresh) must not disagree with writers that append (subscribe), or
// the next addon event rolls every pod in the project for no change.
func PreserveEnvFromOrder(existing, desired []string) []string {
	if len(desired) == 0 {
		return desired
	}
	want := make(map[string]bool, len(desired))
	for _, d := range desired {
		want[d] = true
	}
	out := make([]string, 0, len(desired))
	seen := make(map[string]bool, len(desired))
	have := make(map[string]bool, len(existing))
	for _, e := range existing {
		have[e] = true
	}
	var added []string
	for _, d := range desired {
		if strings.HasSuffix(d, "-conn") && !have[d] && !slices.Contains(added, d) {
			added = append(added, d)
		}
	}
	for _, e := range existing {
		if !want[e] && strings.HasSuffix(e, "-conn") && len(added) > 0 {
			e, added = added[0], added[1:]
		}
		if want[e] && !seen[e] {
			out = append(out, e)
			seen[e] = true
		}
	}
	at := len(out)
	for at > 0 && strings.HasSuffix(out[at-1], "-secrets") {
		at--
	}
	for _, d := range desired {
		if seen[d] {
			continue
		}
		seen[d] = true
		if strings.HasSuffix(d, "-secrets") {
			out = append(out, d)
			continue
		}
		out = slices.Insert(out, at, d)
		at++
	}
	return out
}

// ServiceSecretWins moves the service's own Secrets after every mount but the
// env's own clones, envOnly (the conns only this env mounts) and its own Secret.
func ServiceSecretWins(envFromSecrets []string, envScope, serviceSecret string, envOnly map[string]bool) []string {
	var rest, own, last, envOwn []string
	for _, n := range envFromSecrets {
		if isEnvScopedSecret(n, envScope, serviceSecret) {
			envOwn = append(envOwn, n)
		} else if strings.HasSuffix(n, "-secrets") {
			own = append(own, n)
		} else if envOnly[n] {
			last = append(last, n)
		} else {
			rest = append(rest, n)
		}
	}
	return CloneConnsLast(slices.Concat(rest, own, last, envOwn), envScope, serviceSecret)
}
