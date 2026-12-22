package compose

import (
	"regexp"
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
			rep.flag(svc.Name, "command %q calls compose service `%s`, which was not imported", text, name)
			continue
		}
		rep.flag(svc.Name, "command %q calls compose service `%s`, which doesn't resolve in kuso — kept as is; set env vars to `${{ %s.HOST }}` and `${{ %s.PORT }}` (or `${{ %s.URL }}`) and write them as `$(NAME)` in the command", text, name, slug, slug, slug)
	}
	for _, name := range addressedNames(text, addons) {
		slug := addons[name].slug
		rep.flag(svc.Name, "command %q calls datastore `%s`, which doesn't resolve in kuso — kept as is; use addon `%s`'s connection variables, written as `$(NAME)` in the command", text, name, slug)
	}
}
