package kusoCli

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"kuso/pkg/kusoApi"
)

// Rewriting an environment's values so addon hosts point at local tunnels.

// tunnelKey is one endpoint of one addon. Target is the host as the value
// spells it, without the namespace; Port 0 is the addon's default.
type tunnelKey struct {
	Project string
	Addon   string
	Target  string
	Port    int
}

const loopback = "127.0.0.1"

// hostToken is what can be a host inside a value.
var hostToken = regexp.MustCompile(`[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?`)

// addonServiceSuffixes are the Services an addon chart creates next to
// "<addon>" itself.
var addonServiceSuffixes = []string{"-rw", "-ro", "-r", "-pooler", "-sentinel", "-cluster", "-primary"}

// matchAddonHost returns the addon that owns host and the host without its
// namespace.
func matchAddonHost(host string, addons []kusoApi.ResolvedAddon) (*kusoApi.ResolvedAddon, string) {
	host = strings.ToLower(host)
	for i := range addons {
		a := &addons[i]
		if !a.InCluster {
			continue
		}
		h := host
		for _, suffix := range []string{".svc.cluster.local", ".svc"} {
			if s, ok := strings.CutSuffix(h, "."+a.Namespace+suffix); ok {
				h = s
				break
			}
		}
		h = strings.TrimSuffix(h, "."+a.Namespace)
		svc := h
		if pod, rest, ok := strings.Cut(h, "."); ok {
			n, isPod := strings.CutPrefix(pod, a.Host+"-")
			if _, err := strconv.Atoi(n); !isPod || err != nil {
				continue
			}
			svc = rest
		}
		if svc == a.Host || slices.ContainsFunc(addonServiceSuffixes, func(s string) bool { return svc == a.Host+s }) {
			return a, h
		}
	}
	return nil, ""
}

// hostRef is one occurrence of an addon host in a value.
type hostRef struct {
	start, end int // host, plus ":port" when present
	port       int
	addon      *kusoApi.ResolvedAddon
	target     string
	// keyword is set for "host=x port=y" strings: the span of y.
	keyword          bool
	portAt, portUpTo int
}

// findHostRefs finds addon hosts in network positions only: a database or
// user that happens to share an addon's name is left alone.
func findHostRefs(value string, addons []kusoApi.ResolvedAddon) []hostRef {
	var out []hostRef
	for _, m := range hostToken.FindAllStringIndex(value, -1) {
		a, target := matchAddonHost(value[m[0]:m[1]], addons)
		if a == nil {
			continue
		}
		ref := hostRef{start: m[0], end: m[1], addon: a, target: target}
		if pm := portAfter.FindStringSubmatch(value[m[1]:]); pm != nil {
			ref.port, _ = strconv.Atoi(pm[1])
			ref.end += len(pm[0])
		}
		before, after := value[:m[0]], value[ref.end:]
		atHost := strings.HasSuffix(before, "//") || strings.HasSuffix(before, "@") || strings.HasSuffix(before, ",")
		ends := after == "" || strings.ContainsAny(after[:1], "/?,;# \t\n")
		switch {
		case ref.port != 0 && (before == "" || atHost):
			out = append(out, ref)
		case ref.port == 0 && ends && before != "" && atHost:
			out = append(out, ref)
		case keywordHost.MatchString(before):
			ref.keyword = true
			if pm := keywordPort.FindStringSubmatchIndex(value); pm != nil && ref.port == 0 {
				ref.portAt, ref.portUpTo = pm[2], pm[3]
				ref.port, _ = strconv.Atoi(value[pm[2]:pm[3]])
			}
			out = append(out, ref)
		}
	}
	return out
}

var (
	portAfter   = regexp.MustCompile(`^:(\d{1,5})`)
	keywordHost = regexp.MustCompile(`(?i)(?:^|[\s;])(?:host|server)=$`)
	keywordPort = regexp.MustCompile(`(?i)(?:^|[\s;])port=(\d{1,5})`)
)

var hostVar = regexp.MustCompile(`(?i)(?:HOST|HOSTNAME|SERVER|ADDR|ADDRESS)$`)

// addonHostsInValues is the set of addon hosts the values point at.
func addonHostsInValues(env *kusoApi.ResolvedEnv) map[string]bool {
	out := map[string]bool{}
	for _, v := range env.Vars {
		for _, r := range findHostRefs(v.Value, env.Addons) {
			out[r.addon.Host] = true
		}
		if hostVar.MatchString(v.Name) {
			if a, _ := matchAddonHost(v.Value, env.Addons); a != nil {
				out[a.Host] = true
			}
		}
	}
	return out
}

// rewriteForLocal returns the values with every addon endpoint replaced by
// the local address open gives it, and notes about what can't work from
// outside the cluster. Notes name variables, never values.
func rewriteForLocal(env *kusoApi.ResolvedEnv, open func(tunnelKey) (port int, err error)) (map[string]string, []string, error) {
	vals := envMap(env)
	var notes []string
	note := func(format string, a ...any) {
		if s := fmt.Sprintf(format, a...); !slices.Contains(notes, s) {
			notes = append(notes, s)
		}
	}
	tunnel := func(a *kusoApi.ResolvedAddon, target string, port int) (int, error) {
		switch {
		case a.Kind == "redpanda":
			note("%s: Kafka clients are sent on to the broker's in-cluster address, so only its HTTP APIs work through a tunnel", a.Name)
		case a.HA && (a.Kind == "redis" || a.Kind == "valkey") && !strings.HasSuffix(target, "-primary"):
			note("%s is a replicated Redis: the tunnel stays on one pod, which may be a read-only replica", a.Name)
		}
		return open(tunnelKey{a.Project, a.Name, target, port})
	}

	refused := func(a *kusoApi.ResolvedAddon, name string) bool {
		if a.Tunnel == nil || *a.Tunnel {
			return false
		}
		note("%s points at addon %s, which your access has no tunnel to; left as it is", name, a.Name)
		return true
	}

	for _, v := range env.Vars {
		refs := findHostRefs(v.Value, env.Addons)
		out := v.Value
		for i := len(refs) - 1; i >= 0; i-- {
			r := refs[i]
			if refused(r.addon, v.Name) {
				continue
			}
			if strings.HasSuffix(r.target, "-sentinel") {
				note("%s points at Redis Sentinel, which answers with in-cluster addresses; left as it is", v.Name)
				continue
			}
			port, err := tunnel(r.addon, r.target, r.port)
			if err != nil {
				return nil, nil, err
			}
			p := strconv.Itoa(port)
			switch {
			case r.keyword && r.portUpTo > r.start:
				out = out[:r.start] + loopback + out[r.end:r.portAt] + p + out[r.portUpTo:]
			case r.keyword && r.portUpTo > 0:
				out = out[:r.portAt] + p + out[r.portUpTo:r.start] + loopback + out[r.end:]
			case r.keyword:
				out = out[:r.start] + loopback + " port=" + p + out[r.end:]
			default:
				out = out[:r.start] + net.JoinHostPort(loopback, p) + out[r.end:]
			}
		}
		vals[v.Name] = out
	}

	// Host and port in separate variables. A port belongs to the host
	// variable with the longest shared prefix: REDIS_SENTINEL_PORT is
	// REDIS_SENTINEL_HOST's, not REDIS_HOST's.
	prefixes := map[string]string{} // prefix -> host variable
	hostOf := map[string]kusoApi.ResolvedEnvVar{}
	for _, v := range env.Vars {
		loc := hostVar.FindStringIndex(v.Name)
		if loc == nil || loc[0] == 0 {
			continue
		}
		hostOf[v.Name] = v
		prefixes[v.Name[:loc[0]]] = v.Name
	}
	ports := map[string][]string{} // host variable -> port variables
	for _, v := range env.Vars {
		if v.Source == "kuso" || !strings.HasSuffix(strings.ToUpper(v.Name), "PORT") {
			continue
		}
		best := ""
		for p := range prefixes {
			if strings.HasPrefix(v.Name, p) && len(p) > len(best) {
				best = p
			}
		}
		if best != "" {
			ports[prefixes[best]] = append(ports[prefixes[best]], v.Name)
		}
	}
	for _, v := range env.Vars {
		if _, ok := hostOf[v.Name]; !ok {
			continue
		}
		a, target := matchAddonHost(v.Value, env.Addons)
		if a == nil || refused(a, v.Name) {
			continue
		}
		if strings.HasSuffix(target, "-sentinel") {
			note("%s points at Redis Sentinel, which answers with in-cluster addresses; left as it is", v.Name)
			continue
		}
		moved := false
		for _, pv := range ports[v.Name] {
			port, err := strconv.Atoi(envMap(env)[pv])
			if err != nil || port < 1 {
				continue
			}
			local, err := tunnel(a, target, port)
			if err != nil {
				return nil, nil, err
			}
			vals[pv], moved = strconv.Itoa(local), true
		}
		if !moved {
			note("%s names addon %s but no matching port variable does, so it was left as it is", v.Name, a.Name)
			continue
		}
		vals[v.Name] = loopback
	}

	for _, v := range env.Vars {
		if inClusterHost.MatchString(vals[v.Name]) {
			note("%s points at a host that only resolves inside the cluster and is not tunnelled", v.Name)
		}
	}
	return vals, notes, nil
}

var inClusterHost = regexp.MustCompile(`[a-z0-9-]+\.svc(?:\.cluster\.local)?(?:[:/?,\s]|$)`)
