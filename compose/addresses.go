package compose

import (
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

var (
	urlInTextRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://([^\s"'` + "`" + `]*)`)
	hostPortsRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])([A-Za-z0-9][A-Za-z0-9_.-]*):\d{1,5}\b`)
)

// addressedHosts returns the hosts text calls: in URLs, as host:port, and as
// the value of a host option (--db-host db, DB_HOST=db). A bare word is not an
// address: `node api` runs a script.
func addressedHosts(text string) []string {
	var hosts []string
	hostPorts := func(s string) {
		// Matches share their separator, so look for each after the last host.
		for m := hostPortsRE.FindStringSubmatchIndex(s); m != nil; m = hostPortsRE.FindStringSubmatchIndex(s) {
			hosts = append(hosts, s[m[2]:m[3]])
			s = s[m[1]:]
		}
	}
	rest := urlInTextRE.ReplaceAllStringFunc(text, func(u string) string {
		m := urlInTextRE.FindStringSubmatch(u)
		switch strings.ToLower(m[1]) {
		case "dns", "xds", "passthrough": // gRPC targets: the host is the path
			target := m[2][strings.LastIndex(m[2], "/")+1:]
			host, _, _ := strings.Cut(target, ":")
			hosts = append(hosts, host)
		default:
			hosts = append(hosts, urlHosts(u)...)
		}
		return " "
	})
	hostPorts(rest)
	words := strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune(" \t\n\"'`=;", r) })
	for i := 1; i < len(words); i++ {
		option := strings.ReplaceAll(strings.TrimLeft(words[i-1], "-"), "-", "_")
		if role, _ := nameRole("X_" + option); role == roleHost || words[i-1] == "-h" {
			hosts = append(hosts, words[i])
		}
	}
	return hosts
}

// addressedNames returns which of names text calls, sorted.
func addressedNames[T any](text string, names map[string]T) []string {
	hosts := addressedHosts(text)
	var out []string
	for name := range names {
		for _, h := range hosts {
			if strings.EqualFold(h, name) {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// flagCommandAddresses reports the compose services a command calls by name.
// The names don't resolve in kuso, and a ${{ }} reference is only read in env.
func flagCommandAddresses(svc types.ServiceConfig, command []string, addons map[string]addonRef, apps map[string]*appRef, rep *Report) {
	text := strings.Join(command, " ")
	for _, name := range addressedNames(text, apps) {
		slug := apps[name].slug
		if slug == "" {
			rep.flag(svc.Name, "command calls compose service `%s`, which was not imported", name)
			continue
		}
		rep.flag(svc.Name, "command calls compose service `%s`, which doesn't resolve in kuso — kept as is; set env vars to `${{ %s.HOST }}` and `${{ %s.PORT }}` (or `${{ %s.URL }}`) and write them as `$(NAME)` in the command", name, slug, slug, slug)
	}
	byName := addonNames(addons)
	for _, name := range addressedNames(text, byName) {
		slug := byName[name].slug
		rep.flag(svc.Name, "command calls datastore `%s`, which doesn't resolve in kuso — kept as is; use addon `%s`'s connection variables, written as `$(NAME)` in the command", name, slug)
	}
}

// flagFileAddresses does the same for mounted files, which kuso stores as
// they are.
func flagFileAddresses(svc types.ServiceConfig, files []File, addons map[string]addonRef, apps map[string]*appRef, rep *Report) {
	byName := addonNames(addons)
	for _, f := range files {
		for _, name := range addressedNames(f.Content, apps) {
			if slug := apps[name].slug; slug == "" {
				rep.flag(svc.Name, "file %s calls compose service `%s`, which was not imported", f.Path, name)
			} else {
				rep.flag(svc.Name, "file %s calls compose service `%s`, which doesn't resolve in kuso — kept as is; a file can't hold a reference, so write in the address `${{ %s.URL }}` stands for, or have the app read it from an env var", f.Path, name, slug)
			}
		}
		for _, name := range addressedNames(f.Content, byName) {
			rep.flag(svc.Name, "file %s calls datastore `%s`, which doesn't resolve in kuso — kept as is; have the app read addon `%s`'s connection variables instead", f.Path, name, byName[name].slug)
		}
	}
}

// aliasesOf lists the names compose resolves each service by besides its own.
// A name two services share belongs to the first.
func aliasesOf(names []string, services map[string]types.ServiceConfig) map[string][]string {
	out := map[string][]string{}
	taken := map[string]bool{}
	for _, name := range names {
		taken[strings.ToLower(name)] = true
	}
	for _, name := range names {
		svc := services[name]
		candidates := []string{svc.ContainerName, svc.Hostname}
		for _, net := range slices.Sorted(maps.Keys(svc.Networks)) {
			if cfg := svc.Networks[net]; cfg != nil {
				candidates = append(candidates, cfg.Aliases...)
			}
		}
		for _, c := range candidates {
			if key := strings.ToLower(c); c != "" && !taken[key] {
				taken[key] = true
				out[name] = append(out[name], c)
			}
		}
	}
	return out
}

// withLinks adds the names svc's own `links:` give other services. Only svc
// resolves them, so another service's link may give the same name to
// something else.
func withLinks(svc types.ServiceConfig, addons map[string]addonRef, apps map[string]*appRef) (map[string]addonRef, map[string]*appRef) {
	addons, apps = maps.Clone(addons), maps.Clone(apps)
	for _, l := range svc.Links {
		target, alias, ok := strings.Cut(l, ":")
		if !ok || alias == "" || alias == target {
			continue
		}
		for name, a := range addons {
			if name != target && a.named(alias) {
				a.aliases = slices.DeleteFunc(slices.Clone(a.aliases), func(n string) bool { return strings.EqualFold(n, alias) })
				addons[name] = a
			}
		}
		delete(apps, alias)
		if a, isAddon := addons[target]; isAddon {
			a.aliases = append(slices.Clone(a.aliases), alias)
			addons[target] = a
		} else if a := apps[target]; a != nil {
			apps[alias] = a
		}
	}
	return addons, apps
}

// addonNames indexes the datastores by every name they have.
func addonNames(addons map[string]addonRef) map[string]addonRef {
	out := maps.Clone(addons)
	for _, a := range sortedAddons(addons) {
		for _, n := range a.aliases {
			if _, taken := out[n]; !taken {
				out[n] = a
			}
		}
	}
	return out
}
